package stdio_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/examples/parley-ext-echo/echo"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/stdio"
)

// echoBin is the sample extension, built once for the package.
var echoBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "parley-ext-echo-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	echoBin = filepath.Join(dir, "parley-ext-echo")
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(goBin); err != nil {
		goBin = "go"
	}
	build := exec.Command(goBin, "build", "-o", echoBin, "github.com/quantumwake/parley/examples/parley-ext-echo")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build parley-ext-echo:", err)
		os.Exit(2)
	}

	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// syncBuf is a log both sides may write concurrently.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuf) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

// rig is one host with echo registered, and the logs a test may read.
type rig struct {
	h      *ext.Host
	log    *syncBuf // the host's log
	stderr *syncBuf // the process's stderr (stdio only)
	client *stdio.Client
	closed func(t *testing.T) int // closes the host; the presence count echo closed with
}

var closingAfter = regexp.MustCompile(`echo: closing after (\d+) presence events`)

// stderrCount reads the count echo writes to stderr as it closes.
func stderrCount(stderr *syncBuf) func(t *testing.T) int {
	return func(t *testing.T) int {
		t.Helper()
		m := closingAfter.FindStringSubmatch(stderr.String())
		if m == nil {
			t.Fatalf("echo did not report its close:\n%s", stderr)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
}

type transport struct {
	name  string
	start func(t *testing.T, o ext.Options) *rig
}

var transports = []transport{
	{"in-process", inProcess},
	{"stdio", overStdio},
	{"stdio-lazy", overLazyStdio},
}

// alice is the actor the conformance calls are made for.
var alice = ext.Actor{Session: "s1", Identity: "alice", Participant: "reviewer"}

func options(o ext.Options) (ext.Options, *syncBuf) {
	log := &syncBuf{}
	o.Profile = "work"
	o.Directory = "https://directory.example"
	o.Log = log
	o.LocalPeople = func(context.Context, ext.PeopleQuery) []ext.Person {
		return []ext.Person{{Username: "local"}}
	}

	return o, log
}

func inProcess(t *testing.T, o ext.Options) *rig {
	t.Helper()
	o, log := options(o)
	h := ext.NewHost(o)
	e := echo.New()
	closedWith := make(chan int, 1)
	e.OnClose = func(n int) { closedWith <- n }
	if err := h.Register(context.Background(), "echo", e); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	return &rig{h: h, log: log, closed: func(t *testing.T) int {
		_ = h.Close()
		select {
		case n := <-closedWith:
			return n
		case <-time.After(5 * time.Second):
			t.Fatal("echo was not closed")
			return 0
		}
	}}
}

func overStdio(t *testing.T, o ext.Options) *rig {
	t.Helper()
	return startStdio(t, o, stdio.Spec{})
}

func startStdio(t *testing.T, o ext.Options, spec stdio.Spec) *rig {
	t.Helper()
	o, log := options(o)
	stderr := &syncBuf{}
	spec.Name, spec.Path, spec.Stderr = "echo", echoBin, stderr

	c, err := stdio.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	h := ext.NewHost(o)
	if err := h.Register(context.Background(), "echo", c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })

	count := stderrCount(stderr)
	return &rig{h: h, log: log, stderr: stderr, client: c, closed: func(t *testing.T) int {
		_ = h.Close()
		return count(t)
	}}
}

// overLazyStdio registers echo through a warm manifest cache: hello is
// answered from the cache, and the process starts on the first call.
func overLazyStdio(t *testing.T, o ext.Options) *rig {
	t.Helper()
	o, log := options(o)
	cache := &stdio.ManifestCache{Dir: t.TempDir()}
	stderr := &syncBuf{}
	spec := stdio.Spec{Name: "echo", Path: echoBin, Stderr: stderr}

	warm := ext.NewHost(o)
	if err := warm.Register(context.Background(), "echo", stdio.NewLazy(spec, cache)); err != nil {
		t.Fatal(err)
	}
	_ = warm.Close()
	stderr.Reset()

	l := stdio.NewLazy(spec, cache)
	h := ext.NewHost(o)
	if err := h.Register(context.Background(), "echo", l); err != nil {
		t.Fatal(err)
	}
	if l.Started() {
		t.Fatal("a warm cache must not start the process at hello")
	}
	t.Cleanup(func() { _ = h.Close() })

	count := stderrCount(stderr)
	return &rig{h: h, log: log, stderr: stderr, closed: func(t *testing.T) int {
		_ = h.Close()
		return count(t)
	}}
}

func note(kind event.Kind, text string) event.Event {
	b, _ := json.Marshal(map[string]string{"text": text})
	return event.Event{ID: "01J" + text, Kind: kind, Content: b}
}

func verb(t *testing.T, h *ext.Host, name string, args ...string) string {
	t.Helper()
	r, err := h.RunVerb(context.Background(), ext.VerbRequest{Actor: alice, Verb: name, Args: args})
	if err != nil {
		t.Fatalf("verb %s: %v", name, err)
	}

	return r.Stdout
}

// eventually polls f until it is true or 10 seconds pass.
func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// conformance is the table both transports must pass alike.
var conformance = []struct {
	name string
	opts ext.Options
	run  func(t *testing.T, r *rig)
}{
	{"the manifest arrives whole", ext.Options{}, func(t *testing.T, r *rig) {
		got := r.h.Extensions()
		if len(got) != 1 || !reflect.DeepEqual(got[0], echo.New().Manifest()) {
			t.Fatalf("manifest:\n got %+v\nwant %+v", got, echo.New().Manifest())
		}
	}},

	{"auth.token flows from the extension", ext.Options{}, func(t *testing.T, r *rig) {
		tok, ok := r.h.AuthToken(context.Background(), ext.AuthRequest{Actor: alice})
		if !ok || tok.Token != "echo:work:alice" || tok.Type != "bearer" {
			t.Fatalf("got %+v %v", tok, ok)
		}
	}},

	{"wake opinions and the default rule", ext.Options{}, func(t *testing.T, r *rig) {
		got := r.h.Wake(context.Background(), ext.WakeRequest{Conversation: "c", Posts: []ext.WakePost{
			{Position: 1, Row: note(event.KindPostComment, "#hold this")},
			{Position: 2, Row: note(event.KindPostQuestion, "#rest now"), Addressed: true},
			{Position: 3, Row: note(event.KindPostQuestion, "plain"), Addressed: true},
			{Position: 4, Row: note(event.KindPostQuestion, "plain")},
		}})
		want := []ext.WakeDecision{{Hold: true, Mark: "echo:hold"}, {Hold: false, Mark: "echo:rest"}, {Hold: true}, {Hold: false}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}},

	{"workflow gates keep null apart from empty", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if g := r.h.WorkflowGate(ctx, ext.GateRequest{Stage: "review"}); g.Gate != "approval" || !reflect.DeepEqual(g.Approvers, []string{"owner"}) {
			t.Errorf("review: %+v", g)
		}
		if g := r.h.WorkflowGate(ctx, ext.GateRequest{Stage: "nobody"}); g.Approvers == nil || len(g.Approvers) != 0 {
			t.Errorf("nobody: want an empty, non-null list, got %#v", g.Approvers)
		}
		if g := r.h.WorkflowGate(ctx, ext.GateRequest{Stage: "build"}); g.Gate != "" || g.Approvers != nil {
			t.Errorf("build: want no gate, got %#v", g)
		}
	}},

	{"persona", ext.Options{}, func(t *testing.T, r *rig) {
		if p := r.h.Persona(context.Background(), ext.PersonaRequest{Actor: alice}); p.Name != "echo" || p.Text != "You repeat what reviewer hears." {
			t.Fatalf("got %+v", p)
		}
	}},

	{"the actor reaches the extension", ext.Options{}, func(t *testing.T, r *rig) {
		if who := verb(t, r.h, "whoami"); who != "alice/reviewer#s1\n" {
			t.Fatalf("whoami %q", who)
		}
	}},

	{"an undeclared port falls back to null and is never called", ext.Options{}, func(t *testing.T, r *rig) {
		if p := r.h.SearchPeople(context.Background(), ext.PeopleQuery{Query: "a"}); len(p) != 1 || p[0].Username != "local" {
			t.Fatalf("people: want the local identities, got %+v", p)
		}
		if m := verb(t, r.h, "methods"); strings.Contains(m, ext.MethodPeople) {
			t.Fatalf("people.search reached the extension:\n%s", m)
		}
	}},

	{"kinds: registered, refused, unknown", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if k := r.h.Kinds(); len(k) != 1 || k[0].Kind != echo.KindNote {
			t.Fatalf("kinds %+v", k)
		}
		row := note(echo.KindNote, "  hi  ")
		row.Identity = "alice"
		ok, content, err := r.h.ValidateKind(ctx, "c1", row)
		if !ok || err != nil || string(content) != `{"by":"alice","conversation":"c1","text":"hi"}` {
			t.Errorf("valid note, shaped from the whole row: %v %s %v", ok, content, err)
		}
		ok, _, err = r.h.ValidateKind(ctx, "c1", note(echo.KindNote, " "))
		if !ok || !errors.Is(err, ext.ErrRefused) || ext.AsError(err).Message != "echo.note needs content.text" {
			t.Errorf("empty note: want refused with echo's reason, got %v %v", ok, err)
		}
		if ok, _, err := r.h.ValidateKind(ctx, "c1", note("post.someday", "x")); ok || err != nil {
			t.Errorf("unknown kind: %v %v", ok, err)
		}
	}},

	{"fold gets only the kinds it asked for", ext.Options{}, func(t *testing.T, r *rig) {
		res := r.h.Fold(context.Background(), ext.FoldRequest{Actor: alice, Conversation: "c1", From: 0, To: 3, Rows: []ext.FoldRow{
			{Position: 1, Row: note(echo.KindNote, "a")},
			{Position: 2, Row: note(event.KindPostAnswer, "b")},
			{Position: 3, Row: note(event.KindPostQuestion, "c")},
		}})["echo"]
		if string(res.State) != `{"rows":2}` || res.Through != 3 || res.Gap {
			t.Fatalf("result %+v %s", res, res.State)
		}
		if n := verb(t, r.h, "count", "c1"); n != "2\n" {
			t.Fatalf("count %q", n)
		}
	}},

	{"fold cursors: a filtered-out batch still advances, a gap is reported", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		r.h.Fold(ctx, ext.FoldRequest{Conversation: "c1", From: 0, To: 1, Rows: []ext.FoldRow{{Position: 1, Row: note(echo.KindNote, "a")}}})
		res := r.h.Fold(ctx, ext.FoldRequest{Conversation: "c1", From: 1, To: 2, Rows: []ext.FoldRow{{Position: 2, Row: note(event.KindPostAnswer, "b")}}})["echo"]
		if res.Through != 2 || res.Gap {
			t.Fatalf("an emptied batch must still reach the extension: %+v", res)
		}
		res = r.h.Fold(ctx, ext.FoldRequest{Conversation: "c1", From: 5, To: 6, Rows: []ext.FoldRow{{Position: 6, Row: note(echo.KindNote, "f")}}})["echo"]
		if !res.Gap || res.Through != 2 {
			t.Fatalf("want a gap from 2: %+v", res)
		}
		res = r.h.Fold(ctx, ext.FoldRequest{Conversation: "c1", From: 1, To: 3, Rows: []ext.FoldRow{
			{Position: 2, Row: note(echo.KindNote, "again")}, {Position: 3, Row: note(echo.KindNote, "c")},
		}})["echo"]
		if string(res.State) != `{"rows":2}` || res.Through != 3 {
			t.Fatalf("re-delivered rows fold once: %+v %s", res, res.State)
		}
	}},

	{"verbs: output, exit codes, undeclared", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if out := verb(t, r.h, "echo", "a", "b"); out != "a b\n" {
			t.Errorf("echo %q", out)
		}
		res, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "fail"})
		if err != nil || res.Exit != 3 || res.Stderr != "echo: failed\n" {
			t.Errorf("fail: %+v %v", res, err)
		}
		if _, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "nope"}); !errors.Is(err, ext.ErrUndeclared) {
			t.Errorf("nope: want ErrUndeclared, got %v", err)
		}
		if n := len(r.h.Verbs()); n != len(echo.New().Manifest().Verbs) {
			t.Errorf("verbs listed: %d", n)
		}
	}},

	{"tools: result, error result, undeclared", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if res, err := r.h.CallTool(ctx, ext.ToolCall{Name: "echo", Arguments: json.RawMessage(`{"text":"hi"}`)}); err != nil || res.Text != "hi" || res.IsError {
			t.Errorf("echo: %+v %v", res, err)
		}
		if res, err := r.h.CallTool(ctx, ext.ToolCall{Name: "echo", Arguments: json.RawMessage(`{}`)}); err != nil || !res.IsError {
			t.Errorf("echo without text: %+v %v", res, err)
		}
		if _, err := r.h.CallTool(ctx, ext.ToolCall{Name: "list_work"}); !errors.Is(err, ext.ErrUndeclared) {
			t.Errorf("list_work: want ErrUndeclared, got %v", err)
		}
	}},

	{"hooks: calls answer, wait_round is a notification", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if res := r.h.Hook(ctx, ext.HookEvent{Event: ext.HookSessionStart, Actor: alice}); res.Context != "echo: session s1 starts" {
			t.Errorf("session_start: %+v", res)
		}
		if res := r.h.Hook(ctx, ext.HookEvent{Event: ext.HookPromptSubmit, Actor: alice, Prompt: "hi"}); res.Context != "echo: heard hi" {
			t.Errorf("prompt_submit: %+v", res)
		}
		if res := r.h.Hook(ctx, ext.HookEvent{Event: ext.HookStop, Actor: alice}); res.Hold {
			t.Errorf("stop: %+v", res)
		}
		for i := 0; i < 3; i++ {
			if res := r.h.Hook(ctx, ext.HookEvent{Event: ext.HookWaitRound, Actor: alice}); res != (ext.HookResult{}) {
				t.Errorf("wait_round returned %+v", res)
			}
		}
		eventually(t, "three wait rounds arrive", func() bool { return verb(t, r.h, "rounds") == "3\n" })
	}},

	{"presence arrives, fire and forget", ext.Options{}, func(t *testing.T, r *rig) {
		for i := 0; i < 3; i++ {
			r.h.Presence(ext.PresenceEvent{Actor: alice, State: "working"})
		}
		eventually(t, "three presence events arrive", func() bool { return verb(t, r.h, "seen") == "3\n" })
	}},

	{"presence sent just before close is delivered", ext.Options{}, func(t *testing.T, r *rig) {
		verb(t, r.h, "echo", "started") // a lazy extension starts here, not at close
		for i := 0; i < 50; i++ {
			r.h.Presence(ext.PresenceEvent{Actor: alice, State: "working"})
		}
		if n := r.closed(t); n != 50 {
			t.Fatalf("echo saw %d of 50 presence events sent just before close", n)
		}
		if s := r.h.Stats()[0]; s.Abandoned != 0 || s.Dropped != 0 {
			t.Fatalf("stats %+v", s)
		}
	}},

	{"timeouts in a row take the extension down", ext.Options{CallTimeout: 100 * time.Millisecond, MaxTimeouts: 2}, func(t *testing.T, r *rig) {
		verb(t, r.h, "echo", "started")
		slow := ext.WakeRequest{Posts: []ext.WakePost{{Row: note(event.KindPostComment, "#sleep:3000")}}}
		r.h.Wake(context.Background(), slow)
		if r.h.Stats()[0].Down {
			t.Fatal("one timeout is not enough")
		}
		r.h.Wake(context.Background(), slow)
		if s := r.h.Stats()[0]; !s.Down || !strings.Contains(s.Reason, "2 calls in a row") {
			t.Fatalf("stats %+v", s)
		}
	}},

	{"extension log lines reach the host's log", ext.Options{}, func(t *testing.T, r *rig) {
		verb(t, r.h, "noise", "3")
		eventually(t, "the log has the noise", func() bool {
			return strings.Contains(r.log.String(), `extension "echo": info: noise 2`)
		})
	}},

	{"a call past its deadline gets the null answer", ext.Options{CallTimeout: 150 * time.Millisecond}, func(t *testing.T, r *rig) {
		start := time.Now()
		got := r.h.Wake(context.Background(), ext.WakeRequest{Posts: []ext.WakePost{{Row: note(event.KindPostComment, "#sleep:3000 #hold")}}})
		if d := time.Since(start); d > 1500*time.Millisecond {
			t.Fatalf("the core waited %s", d)
		}
		if got[0].Hold {
			t.Fatalf("want the default (not addressed: rest), got %+v", got)
		}
		if s := r.h.Stats()[0]; s.Timeouts != 1 || s.Down {
			t.Fatalf("stats %+v", s)
		}
		if _, ok := r.h.AuthToken(context.Background(), ext.AuthRequest{}); !ok {
			t.Fatal("a timeout must not take the extension down")
		}
	}},

	{"a cancelled call is cancelled in the extension", ext.Options{}, func(t *testing.T, r *rig) {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		if _, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "sleep", Args: []string{"5000"}}); !errors.Is(err, ext.ErrTimeout) {
			t.Fatalf("want ErrTimeout, got %v", err)
		}
		eventually(t, "the extension saw the cancel", func() bool { return verb(t, r.h, "cancelled") == "1\n" })
	}},

	{"concurrent calls do not queue behind each other", ext.Options{}, func(t *testing.T, r *rig) {
		const n = 20
		var wg sync.WaitGroup
		errs := make(chan error, n)
		start := time.Now()
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				res, err := r.h.RunVerb(context.Background(), ext.VerbRequest{Verb: "sleep", Args: []string{"200"}})
				if err != nil || res.Stdout != "slept\n" {
					errs <- fmt.Errorf("sleep %d: %+v %v", i, res, err)
				}
				want := fmt.Sprintf("n%d\n", i)
				if out, err := r.h.RunVerb(context.Background(), ext.VerbRequest{Verb: "echo", Args: []string{fmt.Sprintf("n%d", i)}}); err != nil || out.Stdout != want {
					errs <- fmt.Errorf("echo %d: %q %v", i, out.Stdout, err)
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("%d calls of 200ms took %s: they ran in series", n, d)
		}
	}},

	{"a crash falls back to null with one warning", ext.Options{}, func(t *testing.T, r *rig) {
		ctx := context.Background()
		if _, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "crash"}); !errors.Is(err, ext.ErrDown) {
			t.Fatalf("crash: want ErrDown, got %v", err)
		}
		eventually(t, "the extension is down", func() bool { return r.h.Stats()[0].Down })

		if _, ok := r.h.AuthToken(ctx, ext.AuthRequest{}); ok {
			t.Error("auth.token after a crash")
		}
		if got := r.h.Wake(ctx, ext.WakeRequest{Posts: []ext.WakePost{{Row: note(event.KindPostComment, "#hold")}}}); got[0].Hold {
			t.Error("wake after a crash: want the default")
		}
		if p := r.h.Persona(ctx, ext.PersonaRequest{}); p.Name != "" {
			t.Error("persona after a crash")
		}
		if ok, _, _ := r.h.ValidateKind(ctx, "c1", note(echo.KindNote, "x")); ok {
			t.Error("a crashed extension's kind is unknown")
		}
		if k := r.h.Kinds(); len(k) != 0 {
			t.Errorf("kinds after a crash: %+v", k)
		}
		if _, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "echo"}); !errors.Is(err, ext.ErrDown) {
			t.Errorf("verb after a crash: want ErrDown, got %v", err)
		}
		r.h.Presence(ext.PresenceEvent{Actor: alice})
		r.h.Hook(ctx, ext.HookEvent{Event: ext.HookWaitRound})

		if n := strings.Count(r.log.String(), "stopped"); n != 1 {
			t.Fatalf("want exactly one warning, got %d:\n%s", n, r.log)
		}
	}},
}

func TestConformance(t *testing.T) {
	for _, tr := range transports {
		for _, c := range conformance {
			t.Run(tr.name+"/"+c.name, func(t *testing.T) {
				c.run(t, tr.start(t, c.opts))
			})
		}
	}
}
