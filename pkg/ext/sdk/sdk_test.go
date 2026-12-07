package sdk

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/internal/wire"
)

// tiny is the smallest extension: a manifest and one verb that waits.
type tiny struct {
	ext.Unimplemented
	cancelled chan struct{}
}

func (tiny) Hello(context.Context, ext.Hello) (ext.Manifest, error) {
	return ext.Manifest{Protocol: ext.ProtocolVersion, Name: "tiny", Verbs: []ext.VerbSpec{{Name: "wait"}, {Name: "big"}}}, nil
}

func (t tiny) RunVerb(ctx context.Context, r ext.VerbRequest) (ext.VerbResult, error) {
	if r.Verb == "big" {
		return ext.VerbResult{Stdout: strings.Repeat("x", ext.MaxFrame)}, nil
	}
	<-ctx.Done()
	close(t.cancelled)
	return ext.VerbResult{}, ctx.Err()
}

// peer is the host end of a pipe to ServeConn.
type peer struct {
	t   *testing.T
	w   *wire.Writer
	r   *wire.Reader
	in  io.Closer
	end chan error
}

func serve(t *testing.T, e ext.Extension) *peer {
	t.Helper()
	hostR, extW := io.Pipe()
	extR, hostW := io.Pipe()

	p := &peer{t: t, w: wire.NewWriter(hostW), r: wire.NewReader(hostR, 0), in: hostW, end: make(chan error, 1)}
	go func() { p.end <- ServeConn(context.Background(), extR, extW, e) }()
	t.Cleanup(func() {
		_ = hostW.Close()
		select {
		case <-p.end:
		case <-time.After(5 * time.Second):
			t.Error("ServeConn did not return after stdin closed")
		}
	})

	return p
}

func (p *peer) send(id, method string, params any) {
	p.t.Helper()
	raw, err := wire.Params(params)
	if err != nil {
		p.t.Fatal(err)
	}
	m := wire.Message{Method: method, Params: raw}
	if id != "" {
		m.ID = json.RawMessage(id)
	}
	if err := p.w.Write(m); err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) next() wire.Message {
	p.t.Helper()
	got := make(chan wire.Message, 1)
	go func() {
		m, err := p.r.Next()
		if err != nil {
			p.t.Error(err)
		}
		got <- m
	}()

	select {
	case m := <-got:
		return m
	case <-time.After(5 * time.Second):
		p.t.Fatal("no message from the extension")
		return wire.Message{}
	}
}

func TestRequestsBeforeHelloAreRefused(t *testing.T) {
	p := serve(t, tiny{cancelled: make(chan struct{})})

	p.send("1", ext.MethodVerbRun, ext.VerbRequest{Verb: "wait"})
	m := p.next()
	if m.Error == nil || m.Error.Code != ext.CodeNoHello {
		t.Fatalf("want CodeNoHello, got %+v", m)
	}
}

func TestAHostOfAnotherProtocolIsRefused(t *testing.T) {
	p := serve(t, tiny{cancelled: make(chan struct{})})

	p.send("1", ext.MethodHello, ext.Hello{Protocol: ext.ProtocolVersion + 1})
	m := p.next()
	if m.Error == nil || m.Error.Code != ext.CodeProtocol {
		t.Fatalf("want CodeProtocol, got %+v", m)
	}

	var data struct{ Supported []int }
	if err := json.Unmarshal(m.Error.Data, &data); err != nil || len(data.Supported) != 1 || data.Supported[0] != ext.ProtocolVersion {
		t.Fatalf("data %s", m.Error.Data)
	}
}

func TestHelloAndUnknownMethodsAreNotFound(t *testing.T) {
	p := serve(t, tiny{cancelled: make(chan struct{})})

	p.send("1", ext.MethodHello, ext.Hello{Protocol: ext.ProtocolVersion})
	var man ext.Manifest
	if m := p.next(); m.Error != nil || json.Unmarshal(m.Result, &man) != nil {
		t.Fatalf("hello: %+v", m)
	}
	if man.Protocol != ext.ProtocolVersion || man.Name != "tiny" {
		t.Fatalf("manifest %+v", man)
	}

	p.send("2", "secret.method", nil)
	if m := p.next(); m.Error == nil || m.Error.Code != ext.CodeMethodNotFound {
		t.Fatalf("want CodeMethodNotFound, got %+v", m)
	}

	p.send("3", ext.MethodAuthToken, ext.AuthRequest{})
	if m := p.next(); m.Error == nil || m.Error.Code != ext.CodeMethodNotFound {
		t.Fatalf("unimplemented port: want CodeMethodNotFound, got %+v", m)
	}
}

func TestCancelStopsARequest(t *testing.T) {
	x := tiny{cancelled: make(chan struct{})}
	p := serve(t, x)

	p.send("1", ext.MethodHello, ext.Hello{Protocol: ext.ProtocolVersion})
	p.next()

	p.send("7", ext.MethodVerbRun, ext.VerbRequest{Verb: "wait"})
	p.send("", ext.MethodCancel, ext.CancelParams{ID: json.RawMessage("7")})

	select {
	case <-x.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler's context was not cancelled")
	}
	if m := p.next(); m.Error == nil || m.Error.Code != ext.CodeCancelled || string(m.ID) != "7" {
		t.Fatalf("want a cancelled response to 7, got %+v", m)
	}
}

func TestAResultTooLargeForAFrameFailsOnlyThatCall(t *testing.T) {
	p := serve(t, tiny{cancelled: make(chan struct{})})

	p.send("1", ext.MethodHello, ext.Hello{Protocol: ext.ProtocolVersion})
	p.next()

	p.send("2", ext.MethodVerbRun, ext.VerbRequest{Verb: "big"})
	if m := p.next(); m.Error == nil || m.Error.Code != ext.CodeTooLarge || string(m.ID) != "2" {
		t.Fatalf("want CodeTooLarge for 2, got %+v", m.Error)
	}

	p.send("3", ext.MethodAuthToken, ext.AuthRequest{})
	if m := p.next(); string(m.ID) != "3" {
		t.Fatalf("the extension must keep serving, got %+v", m)
	}
}
