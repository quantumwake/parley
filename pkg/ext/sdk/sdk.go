// Package sdk is the extension author's side of the stdio transport. It
// serves any ext.Extension over stdin/stdout, so the Go type a bundled
// build registers in process is, unchanged, a standalone extension:
//
//	func main() {
//		if err := sdk.Serve(myext.New()); err != nil {
//			os.Exit(1)
//		}
//	}
//
// What it does for the author:
//
//   - Answers hello, refusing a host that speaks another protocol version
//     with CodeProtocol before the extension's own Hello runs. The
//     manifest's protocol field is the extension's to set.
//   - Replaces a result too large for one frame (ext.MaxFrame) with a
//     CodeTooLarge error: that call fails, the extension stays up.
//   - Refuses every request before hello (CodeNoHello), and every method
//     the extension does not implement (CodeMethodNotFound, through
//     ext.Unimplemented).
//   - Runs each request on its own goroutine, with a context that the
//     host's $/cancel cancels, so concurrent calls do not queue behind a
//     slow one.
//   - Delivers notifications (presence, the wait_round hook) in order on
//     the read loop. Keep them fast: a slow one stops this side reading
//     stdin, and the host then drops notifications rather than wait.
//   - Gives handlers an ext.Log that sends log notifications: the host
//     writes them to its log. Writing to stdout yourself corrupts the
//     stream; stderr goes to the host's log file too.
//   - Returns when stdin closes (the host's shutdown), after cancelling
//     and waiting for in-flight requests and calling Close.
//
// A handler that panics is not recovered: the process dies, and the host
// treats it as a crash (null fallback), the same as a panic in process.
package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/internal/wire"
)

// Serve serves e over os.Stdin and os.Stdout until stdin closes.
func Serve(e ext.Extension) error {
	return ServeConn(context.Background(), os.Stdin, os.Stdout, e)
}

// ServeConn serves e over r and w until r ends or ctx is done. A
// malformed frame from the host is returned as an error.
func ServeConn(ctx context.Context, r io.Reader, w io.Writer, e ext.Extension) error {
	ctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()

	s := &server{
		e:        e,
		w:        wire.NewWriter(w),
		inflight: map[string]context.CancelFunc{},
	}
	ctx = ext.WithLogger(ctx, s.log)

	err := s.loop(ctx, wire.NewReader(r, 0))

	cancelAll()
	s.wg.Wait()
	if cerr := e.Close(); err == nil {
		err = cerr
	}

	return err
}

type server struct {
	e     ext.Extension
	w     *wire.Writer
	hello atomic.Bool

	mu       sync.Mutex
	inflight map[string]context.CancelFunc
	wg       sync.WaitGroup
}

func (s *server) loop(ctx context.Context, r *wire.Reader) error {
	for {
		m, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}

		kind, _ := m.Classify()
		switch kind {
		case wire.Request:
			s.request(ctx, m)
		case wire.Notification:
			s.notification(ctx, m)
		case wire.Response:
			// The host never sends a request in version 1, so there is
			// nothing a response could answer.
		}
	}
}

// request answers hello in line, so nothing overtakes the handshake, and
// everything else on its own goroutine.
func (s *server) request(ctx context.Context, m wire.Message) {
	if m.Method == ext.MethodHello {
		res, err := s.handshake(ctx, m.Params)
		s.reply(m.ID, res, err)
		return
	}
	if !s.hello.Load() {
		s.reply(m.ID, nil, &ext.Error{Code: ext.CodeNoHello, Message: "hello first"})
		return
	}

	id := string(m.ID)
	rctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.inflight[id] = cancel
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.done(id)

		res, err := dispatch(rctx, s.e, m.Method, m.Params)
		s.reply(m.ID, res, err)
	}()
}

func (s *server) done(id string) {
	s.mu.Lock()
	cancel := s.inflight[id]
	delete(s.inflight, id)
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *server) handshake(ctx context.Context, raw json.RawMessage) (any, error) {
	var h ext.Hello
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, &ext.Error{Code: ext.CodeInvalidParams, Message: "hello: " + err.Error()}
	}
	if h.Protocol != ext.ProtocolVersion {
		data, _ := json.Marshal(map[string][]int{"supported": {ext.ProtocolVersion}})
		return nil, &ext.Error{Code: ext.CodeProtocol, Data: data, Message: fmt.Sprintf(
			"this extension speaks parley extension protocol %d; the host asked for %d", ext.ProtocolVersion, h.Protocol)}
	}

	// The manifest's protocol is the extension's to state, as it is in
	// process: the sdk does not fill it in, so a manifest without one is
	// refused the same way on both transports.
	m, err := s.e.Hello(ctx, h)
	if err != nil {
		return nil, err
	}
	s.hello.Store(true)

	return m, nil
}

// notification handles the host's fire-and-forget messages in order.
func (s *server) notification(ctx context.Context, m wire.Message) {
	switch m.Method {
	case ext.MethodCancel:
		var p ext.CancelParams
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		s.cancel(string(p.ID))
	case ext.MethodPresence:
		var p ext.PresenceEvent
		if !s.hello.Load() || json.Unmarshal(m.Params, &p) != nil {
			return
		}
		s.e.Presence(ctx, p)
	case ext.MethodHook:
		var h ext.HookEvent
		if !s.hello.Load() || json.Unmarshal(m.Params, &h) != nil {
			return
		}
		_, _ = s.e.Hook(ctx, h)
	}
}

func (s *server) cancel(id string) {
	s.mu.Lock()
	cancel := s.inflight[id]
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// reply answers one request. A result too large for a frame is replaced
// by a CodeTooLarge error, so a big answer fails that call and never
// writes a line the host would have to treat as malformed.
func (s *server) reply(id json.RawMessage, res any, err error) {
	if err != nil {
		s.write(wire.Message{ID: id, Error: ext.AsError(err)})
		return
	}

	raw, merr := wire.Params(res)
	if merr != nil {
		s.write(wire.Message{ID: id, Error: &ext.Error{Code: ext.CodeInternal, Message: "result: " + merr.Error()}})
		return
	}

	b, err := wire.Encode(wire.Message{ID: id, Result: raw})
	if err == nil && len(b) <= ext.MaxFrame {
		_ = s.w.WriteFrame(b)
		return
	}
	s.write(wire.Message{ID: id, Error: &ext.Error{Code: ext.CodeTooLarge, Message: fmt.Sprintf(
		"result of %d bytes exceeds the %d-byte frame cap", len(b), ext.MaxFrame)}})
}

func (s *server) write(m wire.Message) {
	_ = s.w.Write(m)
}

// log sends one log line; the host caps lines too, this keeps a huge
// message from becoming a frame the host refuses.
func (s *server) log(level, msg string) {
	if len(msg) > ext.MaxLogLine {
		msg = msg[:ext.MaxLogLine]
	}
	raw, err := wire.Params(ext.LogParams{Level: level, Message: msg})
	if err != nil {
		return
	}
	s.write(wire.Message{Method: ext.MethodLog, Params: raw})
}

// dispatch maps a request to the extension's method.
func dispatch(ctx context.Context, e ext.Extension, method string, params json.RawMessage) (any, error) {
	switch method {
	case ext.MethodAuthToken:
		return handle(ctx, params, e.AuthToken)
	case ext.MethodWake:
		return handle(ctx, params, e.WakeOpinion)
	case ext.MethodWorkflowGate:
		return handle(ctx, params, e.WorkflowGate)
	case ext.MethodPersona:
		return handle(ctx, params, e.Persona)
	case ext.MethodPeople:
		return handle(ctx, params, e.SearchPeople)
	case ext.MethodKindValidate:
		return handle(ctx, params, e.ValidateKind)
	case ext.MethodFold:
		return handle(ctx, params, e.Fold)
	case ext.MethodVerbRun:
		return handle(ctx, params, e.RunVerb)
	case ext.MethodToolCall:
		return handle(ctx, params, e.CallTool)
	case ext.MethodHook:
		return handle(ctx, params, e.Hook)
	default:
		return nil, &ext.Error{Code: ext.CodeMethodNotFound, Message: fmt.Sprintf("method %q not found", method)}
	}
}

func handle[P, R any](ctx context.Context, raw json.RawMessage, fn func(context.Context, P) (R, error)) (any, error) {
	var p P
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &ext.Error{Code: ext.CodeInvalidParams, Message: err.Error()}
		}
	}

	r, err := fn(ctx, p)
	if err != nil {
		return nil, err
	}

	return r, nil
}
