package ext_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/ext"
)

// fake is an in-process extension built per test.
type fake struct {
	ext.Unimplemented
	m          ext.Manifest
	auth       func(ctx context.Context) (ext.AuthToken, error)
	wake       func(r ext.WakeRequest) ext.WakeResult
	hook       string
	presence   func()
	hello      func(ctx context.Context)
	close      func()
	noProtocol bool
}

func (f *fake) Hello(ctx context.Context, _ ext.Hello) (ext.Manifest, error) {
	if f.hello != nil {
		f.hello(ctx)
	}
	if f.m.Protocol == 0 && !f.noProtocol {
		f.m.Protocol = ext.ProtocolVersion
	}
	return f.m, nil
}

func (f *fake) Close() error {
	if f.close != nil {
		f.close()
	}
	return nil
}

func (f *fake) AuthToken(ctx context.Context, _ ext.AuthRequest) (ext.AuthToken, error) {
	return f.auth(ctx)
}

func (f *fake) WakeOpinion(_ context.Context, r ext.WakeRequest) (ext.WakeResult, error) {
	return f.wake(r), nil
}

func (f *fake) Hook(context.Context, ext.HookEvent) (ext.HookResult, error) {
	return ext.HookResult{Context: f.hook}, nil
}

func (f *fake) Presence(context.Context, ext.PresenceEvent) {
	if f.presence != nil {
		f.presence()
	}
}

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

func TestAnEmptyHostAnswersEveryPortWithItsNull(t *testing.T) {
	ctx := context.Background()
	h := ext.NewHost(ext.Options{LocalPeople: func(context.Context, ext.PeopleQuery) []ext.Person {
		return []ext.Person{{Username: "local"}}
	}})

	if _, ok := h.AuthToken(ctx, ext.AuthRequest{}); ok {
		t.Error("auth.token: want no credential")
	}
	h.Presence(ext.PresenceEvent{Actor: ext.Actor{Session: "s"}})

	got := h.Wake(ctx, ext.WakeRequest{Posts: []ext.WakePost{{Addressed: true}, {Addressed: false}}})
	if !got[0].Hold || got[1].Hold {
		t.Errorf("wake: a post addressed to you wakes you, others do not: %+v", got)
	}
	if g := h.WorkflowGate(ctx, ext.GateRequest{Stage: "review"}); g.Gate != "" || g.Approvers != nil {
		t.Errorf("workflow: want no gate, got %+v", g)
	}
	if p := h.Persona(ctx, ext.PersonaRequest{}); p.Name != "" {
		t.Errorf("persona: want none, got %+v", p)
	}
	if p := h.SearchPeople(ctx, ext.PeopleQuery{Query: "x"}); len(p) != 1 || p[0].Username != "local" {
		t.Errorf("people: want the local identities, got %+v", p)
	}
	if ok, _, err := h.ValidateKind(ctx, "c", event.Event{Kind: "echo.note"}); ok || err != nil {
		t.Errorf("kinds: an unregistered kind is unknown, got %v %v", ok, err)
	}
	if s := h.Fold(ctx, ext.FoldRequest{Rows: []ext.FoldRow{{Position: 1}}}); len(s) != 0 {
		t.Errorf("fold: want no state, got %v", s)
	}
	if _, err := h.RunVerb(ctx, ext.VerbRequest{Verb: "work"}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("verbs: want ErrUndeclared, got %v", err)
	}
	if _, err := h.CallTool(ctx, ext.ToolCall{Name: "list_work"}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("tools: want ErrUndeclared, got %v", err)
	}
	if r := h.Hook(ctx, ext.HookEvent{Event: ext.HookSessionStart}); r != (ext.HookResult{}) {
		t.Errorf("hooks: want nothing, got %+v", r)
	}
}

func TestTheDefaultWakeRuleIsTheCoresToSet(t *testing.T) {
	h := ext.NewHost(ext.Options{DefaultWake: func(p ext.WakePost) ext.WakeDecision {
		return ext.WakeDecision{Hold: p.Row.Kind == event.KindPostQuestion, Mark: "core"}
	}})

	got := h.Wake(context.Background(), ext.WakeRequest{Posts: []ext.WakePost{
		{Row: event.Event{Kind: event.KindPostQuestion}}, {Row: event.Event{Kind: event.KindPostComment}, Addressed: true},
	}})
	if !got[0].Hold || got[1].Hold || got[0].Mark != "core" {
		t.Fatalf("got %+v", got)
	}
}

func TestRegisterRefuses(t *testing.T) {
	ctx := context.Background()
	verb := func(name, v string) *fake {
		return &fake{m: ext.Manifest{Name: name, Verbs: []ext.VerbSpec{{Name: v}}}}
	}

	cases := []struct {
		name string
		as   string
		e    *fake
		want string
	}{
		{"a core verb", "a", verb("a", "post"), "belongs to parley's core"},
		{"a verb another extension serves", "b", verb("b", "work"), `already served by extension "first"`},
		{"a name that is not the enabled one", "c", verb("other", "x"), `enabled as "c" calls itself "other"`},
		{"a second registration", "first", verb("first", "y"), "already registered"},
		{"another protocol", "d", &fake{m: ext.Manifest{Name: "d", Protocol: 9}}, "speaks parley extension protocol 9, and this parley speaks 1"},
		{"a verb declared twice", "e", &fake{m: ext.Manifest{Name: "e", Verbs: []ext.VerbSpec{{Name: "z"}, {Name: "z"}}}}, `verb "z" declared twice`},
	}

	h := ext.NewHost(ext.Options{Reserved: ext.Reserved{Verbs: []string{"post", "read"}}})
	if err := h.Register(ctx, "first", verb("first", "work")); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		err := h.Register(ctx, c.as, c.e)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", c.name, c.want, err)
		}
	}
	if n := len(h.Extensions()); n != 1 {
		t.Fatalf("refused extensions were registered: %d", n)
	}
}

func TestAProtocolMismatchIsErrProtocol(t *testing.T) {
	h := ext.NewHost(ext.Options{})
	err := h.Register(context.Background(), "d", &fake{m: ext.Manifest{Name: "d", Protocol: 2}})
	if !errors.Is(err, ext.ErrProtocol) {
		t.Fatalf("want ErrProtocol, got %v", err)
	}
}

func TestAnInProcessExtensionThatIgnoresItsContextStillMissesOnlyItsDeadline(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := ext.NewHost(ext.Options{CallTimeout: 100 * time.Millisecond})
	err := h.Register(context.Background(), "slow", &fake{
		m:    ext.Manifest{Name: "slow", Ports: []string{ext.PortAuthToken}},
		auth: func(context.Context) (ext.AuthToken, error) { <-block; return ext.AuthToken{Token: "late"}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	if _, ok := h.AuthToken(context.Background(), ext.AuthRequest{}); ok {
		t.Fatal("a call past its deadline must fall back to null")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("the core waited %s", d)
	}
	if s := h.Stats()[0]; s.Timeouts != 1 || s.Down {
		t.Fatalf("a timeout is counted and is not a crash: %+v", s)
	}
}

func TestInProcessNotificationsDropRatherThanBlock(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := ext.NewHost(ext.Options{QueueSize: 4})
	err := h.Register(context.Background(), "stuck", &fake{
		m:        ext.Manifest{Name: "stuck", Ports: []string{ext.PortPresence}},
		presence: func() { <-block },
	})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	for i := 0; i < 100; i++ {
		h.Presence(ext.PresenceEvent{Actor: ext.Actor{Session: "s"}})
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("presence blocked for %s", d)
	}
	if s := h.Stats()[0]; s.Dropped < 90 {
		t.Fatalf("want most of 100 dropped behind a stuck handler, got %d", s.Dropped)
	}
}

func TestAPanicInProcessIsACrash(t *testing.T) {
	log := &syncBuf{}
	h := ext.NewHost(ext.Options{Log: log})
	err := h.Register(context.Background(), "p", &fake{
		m:    ext.Manifest{Name: "p", Ports: []string{ext.PortAuthToken}},
		auth: func(context.Context) (ext.AuthToken, error) { panic("boom") },
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		if _, ok := h.AuthToken(context.Background(), ext.AuthRequest{}); ok {
			t.Fatal("want null after a panic")
		}
	}
	if s := h.Stats()[0]; !s.Down || !strings.Contains(s.Reason, "boom") {
		t.Fatalf("stats %+v", s)
	}
	if n := strings.Count(log.String(), "stopped"); n != 1 {
		t.Fatalf("want one warning, got %d:\n%s", n, log)
	}
}

func TestWakeOpinionsMergeInRegistrationOrder(t *testing.T) {
	ctx := context.Background()
	h := ext.NewHost(ext.Options{})
	no, yes := false, true

	first := &fake{m: ext.Manifest{Name: "first", Ports: []string{ext.PortWake}}, wake: func(r ext.WakeRequest) ext.WakeResult {
		return ext.WakeResult{Opinions: []ext.WakeOpinion{{Hold: &no, Mark: "a"}, {}}}
	}}
	second := &fake{m: ext.Manifest{Name: "second", Ports: []string{ext.PortWake}}, wake: func(r ext.WakeRequest) ext.WakeResult {
		return ext.WakeResult{Opinions: []ext.WakeOpinion{{Hold: &yes, Mark: "b"}, {Hold: &yes}}}
	}}
	short := &fake{m: ext.Manifest{Name: "short", Ports: []string{ext.PortWake}}, wake: func(r ext.WakeRequest) ext.WakeResult {
		return ext.WakeResult{Opinions: []ext.WakeOpinion{{Hold: &yes, Mark: "ignored"}}}
	}}
	for _, f := range []*fake{first, second, short} {
		if err := h.Register(ctx, f.m.Name, f); err != nil {
			t.Fatal(err)
		}
	}

	got := h.Wake(ctx, ext.WakeRequest{Posts: []ext.WakePost{{Addressed: true}, {}}})
	want := []ext.WakeDecision{{Hold: false, Mark: "a b"}, {Hold: true}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestHookContextsJoinInRegistrationOrder(t *testing.T) {
	ctx := context.Background()
	h := ext.NewHost(ext.Options{})
	for _, n := range []string{"one", "two"} {
		f := &fake{m: ext.Manifest{Name: n, Hooks: []string{ext.HookSessionStart}}, hook: n + " says hi"}
		if err := h.Register(ctx, n, f); err != nil {
			t.Fatal(err)
		}
	}

	if r := h.Hook(ctx, ext.HookEvent{Event: ext.HookSessionStart}); r.Context != "one says hi\ntwo says hi" {
		t.Fatalf("got %q", r.Context)
	}
}

func TestMoveGateKeepsNullApproversApartFromEmpty(t *testing.T) {
	for _, g := range []ext.MoveGate{{}, {Approvers: []string{}}} {
		b, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		var back ext.MoveGate
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if (g.Approvers == nil) != (back.Approvers == nil) {
			t.Fatalf("%s lost the difference between null and []", b)
		}
	}
}

func TestAManifestWithoutAProtocolIsRefused(t *testing.T) {
	h := ext.NewHost(ext.Options{})
	err := h.Register(context.Background(), "z", &fake{m: ext.Manifest{Name: "z"}, noProtocol: true})
	if !errors.Is(err, ext.ErrProtocol) || !strings.Contains(err.Error(), "did not say which protocol it speaks") {
		t.Fatalf("got %v", err)
	}
}

func TestACancelledHelloSaysCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := ext.NewHost(ext.Options{})
	f := &fake{m: ext.Manifest{Name: "c"}, hello: func(ctx context.Context) { cancel(); <-ctx.Done() }}

	err := h.Register(ctx, "c", f)
	if err == nil || !strings.Contains(err.Error(), "hello cancelled") {
		t.Fatalf("got %v", err)
	}
}

func TestTimeoutsInARowTakeAnExtensionDown(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	downs := make(chan ext.Stat, 4)
	h := ext.NewHost(ext.Options{CallTimeout: 50 * time.Millisecond, MaxTimeouts: 3, MaxStuck: 100,
		OnDown: func(s ext.Stat) { downs <- s }})
	err := h.Register(context.Background(), "slow", &fake{
		m:    ext.Manifest{Name: "slow", Ports: []string{ext.PortAuthToken}},
		auth: func(ctx context.Context) (ext.AuthToken, error) { <-ctx.Done(); return ext.AuthToken{}, ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 5; i++ {
		h.AuthToken(context.Background(), ext.AuthRequest{})
	}
	s := h.Stats()[0]
	if !s.Down || s.Timeouts != 3 || !strings.Contains(s.Reason, "3 calls in a row") {
		t.Fatalf("want down after exactly 3 timeouts: %+v", s)
	}
	select {
	case d := <-downs:
		if d.Name != "slow" || !d.Down {
			t.Fatalf("OnDown got %+v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnDown was not called")
	}
}

func TestStuckCallsAreBounded(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	var mu sync.Mutex
	calls := 0
	h := ext.NewHost(ext.Options{CallTimeout: 30 * time.Millisecond, MaxTimeouts: 100, MaxStuck: 2})
	err := h.Register(context.Background(), "deaf", &fake{
		m: ext.Manifest{Name: "deaf", Ports: []string{ext.PortAuthToken}},
		auth: func(context.Context) (ext.AuthToken, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			<-block // ignores its context
			return ext.AuthToken{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		h.AuthToken(context.Background(), ext.AuthRequest{})
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 2 {
		t.Fatalf("want 2 goroutines leaked at most, got %d calls", n)
	}
	if s := h.Stats()[0]; !s.Down || !strings.Contains(s.Reason, "still running") {
		t.Fatalf("stats %+v", s)
	}
}

func TestCloseDeliversQueuedNotifications(t *testing.T) {
	var mu sync.Mutex
	got := 0
	h := ext.NewHost(ext.Options{QueueSize: 64})
	err := h.Register(context.Background(), "p", &fake{
		m: ext.Manifest{Name: "p", Ports: []string{ext.PortPresence}},
		presence: func() {
			time.Sleep(time.Millisecond)
			mu.Lock()
			got++
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 50; i++ {
		h.Presence(ext.PresenceEvent{State: "working"})
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if got != 50 {
		t.Fatalf("delivered %d of 50 before close", got)
	}
	if s := h.Stats()[0]; s.Abandoned != 0 || s.Dropped != 0 {
		t.Fatalf("stats %+v", s)
	}
}

func TestCloseIsBoundedAndCountsWhatItAbandons(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	h := ext.NewHost(ext.Options{QueueSize: 16, FlushTimeout: 100 * time.Millisecond})
	err := h.Register(context.Background(), "stuck", &fake{
		m:        ext.Manifest{Name: "stuck", Ports: []string{ext.PortPresence}},
		presence: func() { <-block },
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 10; i++ {
		h.Presence(ext.PresenceEvent{})
	}
	start := time.Now()
	_ = h.Close()
	if d := time.Since(start); d > time.Second {
		t.Fatalf("close took %s", d)
	}
	if s := h.Stats()[0]; s.Abandoned == 0 {
		t.Fatalf("want abandoned notifications counted: %+v", s)
	}
}

func TestCloseRunsInParallel(t *testing.T) {
	h := ext.NewHost(ext.Options{})
	for _, n := range []string{"a", "b", "c"} {
		f := &fake{m: ext.Manifest{Name: n}, close: func() { time.Sleep(300 * time.Millisecond) }}
		if err := h.Register(context.Background(), n, f); err != nil {
			t.Fatal(err)
		}
	}

	start := time.Now()
	_ = h.Close()
	if d := time.Since(start); d > 700*time.Millisecond {
		t.Fatalf("three 300ms closes took %s: they ran in series", d)
	}
}

func TestExtensionLogLinesAreEscapedAndRateLimited(t *testing.T) {
	log := &syncBuf{}
	h := ext.NewHost(ext.Options{Log: log, LogPerSecond: 5})
	f := &fake{m: ext.Manifest{Name: "talky"}, hello: func(ctx context.Context) {
		ext.Log(ctx, "info", "one\nparley: extension \"x\" stopped: forged")
		for i := 0; i < 20; i++ {
			ext.Log(ctx, "info", "more")
		}
	}}
	if err := h.Register(context.Background(), "talky", f); err != nil {
		t.Fatal(err)
	}

	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 5 {
		t.Fatalf("want 5 lines, got %d:\n%s", len(lines), log)
	}
	if strings.HasPrefix(lines[1], "parley:") || !strings.Contains(lines[0], `one\nparley`) {
		t.Fatalf("a newline forged a line:\n%s", log)
	}
	if s := h.Stats()[0]; s.LogDropped != 16 {
		t.Fatalf("want 16 dropped, got %+v", s)
	}
}
