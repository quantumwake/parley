package ext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

// Defaults for Options. A call in the core's hot paths (wake, kinds,
// presence) gets CallTimeout; a verb or tool the person or agent asked for
// by name gets the longer VerbTimeout.
const (
	DefaultHelloTimeout = 5 * time.Second
	DefaultCallTimeout  = 2 * time.Second
	DefaultVerbTimeout  = 60 * time.Second
	DefaultQueueSize    = 64
	DefaultFlushTimeout = 500 * time.Millisecond
	DefaultMaxTimeouts  = 3
	DefaultMaxStuck     = 4
	DefaultLogPerSecond = 50
	MaxLogLine          = 2 << 10
)

// Options configure a Host. The zero value works: no log, default
// deadlines, the default wake rule, no local people.
type Options struct {
	Profile     string // sent in hello, and the default AuthRequest.Profile
	Directory   string // sent in hello
	HostName    string // sent in hello; "parley" when empty
	HostVersion string

	// Log receives warnings and extension log lines. It is a file, never
	// the user's terminal: a hook's stdout and stderr belong to the host
	// agent. Nil discards.
	Log io.Writer

	HelloTimeout time.Duration
	CallTimeout  time.Duration
	VerbTimeout  time.Duration
	QueueSize    int           // notifications waiting per extension before drops
	FlushTimeout time.Duration // how long Close spends delivering queued notifications

	// MaxTimeouts is how many calls in a row may miss their deadline
	// before the extension is marked down. MaxStuck is how many timed-out
	// in-process calls may still be running (their goroutines are leaked
	// until they return) before it is marked down; that bounds the leak.
	MaxTimeouts int
	MaxStuck    int

	// LogPerSecond caps the lines each extension may put in Log; the rest
	// are dropped and counted.
	LogPerSecond int

	// OnDown is told once when an extension goes down, so a long-lived
	// host (parley wait) can show it. It runs on its own goroutine.
	OnDown func(Stat)

	// Reserved names belong to the core; an extension declaring one is
	// refused at registration.
	Reserved Reserved

	// DefaultWake is the wake rule when no extension holds an opinion on
	// a post. Nil is "a post addressed to you wakes you".
	DefaultWake func(WakePost) WakeDecision
	// LocalPeople answers a people search when no extension fills the
	// people port (the identities on this machine). Nil finds nobody.
	LocalPeople func(context.Context, PeopleQuery) []Person
}

// Reserved are names the core owns.
type Reserved struct {
	Kinds, Verbs, Tools []string
}

// WakeDecision is the resolved wake answer for one post.
type WakeDecision struct {
	Hold bool
	Mark string
}

// Stat is one extension's health: what the core shows when it is asked
// for status. There is no restart (owner decision for version 1), so a
// Down extension stays down until parley starts again.
type Stat struct {
	Name       string
	Version    string
	Down       bool
	Reason     string
	Dropped    uint64 // notifications dropped, in the host queue and in the transport
	Abandoned  uint64 // notifications still queued when Close ran out of time
	Timeouts   uint64
	LogDropped uint64 // log lines over LogPerSecond
}

// Host is the core's side of the protocol: the registry of enabled
// extensions and the router from ports to them. It is safe for concurrent
// use.
type Host struct {
	o Options

	mu      sync.RWMutex
	members []*member
	byName  map[string]*member
	kinds   map[string]*member
	verbs   map[string]*member
	tools   map[string]*member

	logMu sync.Mutex
}

// member is one registered extension and its routing.
type member struct {
	ext       Extension
	m         Manifest
	log       Logger
	ports     map[string]bool
	hooks     map[string]bool
	foldKinds map[string]bool

	queue   chan func(context.Context)
	quit    chan struct{}
	drained chan struct{}
	closed  atomic.Bool

	down     atomic.Bool
	reason   atomic.Value // string
	downOnce sync.Once

	inARow     atomic.Int32 // consecutive timeouts
	stuck      atomic.Int32 // timed-out in-process calls still running
	dropped    atomic.Uint64
	abandoned  atomic.Uint64
	timeouts   atomic.Uint64
	logDropped *atomic.Uint64
}

// Optional behaviours a transport may add to an Extension.
type (
	// stopper is an extension that can stop on its own (a process): the
	// host watches Done to mark it down without waiting for a call.
	stopper interface {
		Done() <-chan struct{}
		Err() error
	}
	// dropCounter counts notifications the transport itself dropped.
	dropCounter interface{ Dropped() uint64 }
	// abandonCounter counts notifications the transport could not flush.
	abandonCounter interface{ Abandoned() uint64 }
	// logSetter takes the host's logger for lines the extension sends.
	logSetter interface{ SetLog(Logger) }
)

// NewHost returns an empty Host: every port answers its null default.
func NewHost(o Options) *Host {
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.HostName == "" {
		o.HostName = "parley"
	}
	o.HelloTimeout = orDuration(o.HelloTimeout, DefaultHelloTimeout)
	o.CallTimeout = orDuration(o.CallTimeout, DefaultCallTimeout)
	o.VerbTimeout = orDuration(o.VerbTimeout, DefaultVerbTimeout)
	o.FlushTimeout = orDuration(o.FlushTimeout, DefaultFlushTimeout)
	o.QueueSize = orInt(o.QueueSize, DefaultQueueSize)
	o.MaxTimeouts = orInt(o.MaxTimeouts, DefaultMaxTimeouts)
	o.MaxStuck = orInt(o.MaxStuck, DefaultMaxStuck)
	o.LogPerSecond = orInt(o.LogPerSecond, DefaultLogPerSecond)

	return &Host{
		o:      o,
		byName: map[string]*member{},
		kinds:  map[string]*member{},
		verbs:  map[string]*member{},
		tools:  map[string]*member{},
	}
}

// Register handshakes with e and, when its manifest is acceptable, routes
// what it declared to it. name is the name the profile enabled it by; the
// manifest must say the same. A refused extension is closed, and nothing
// of it is registered.
func (h *Host) Register(ctx context.Context, name string, e Extension) error {
	if err := h.register(ctx, name, e); err != nil {
		_ = safeClose(e)
		return err
	}

	return nil
}

func (h *Host) register(ctx context.Context, name string, e Extension) error {
	if name == "" {
		return errors.New("extension: empty name")
	}

	h.mu.RLock()
	_, taken := h.byName[name]
	h.mu.RUnlock()
	if taken {
		return fmt.Errorf("extension %q: already registered", name)
	}

	logDropped := &atomic.Uint64{}
	log := h.newLogger(name, logDropped)
	if ls, ok := e.(logSetter); ok {
		ls.SetLog(log)
	}

	m, err := h.hello(ctx, name, e, log)
	if err != nil {
		return err
	}

	mem, err := h.newMember(name, e, m)
	if err != nil {
		return err
	}
	mem.log, mem.logDropped = log, logDropped

	if err := h.add(mem); err != nil {
		return err
	}

	go h.drain(mem)
	if s, ok := e.(stopper); ok {
		go h.watch(mem, s)
	}

	return nil
}

// hello runs the handshake under HelloTimeout and checks the version.
func (h *Host) hello(parent context.Context, name string, e Extension, log Logger) (Manifest, error) {
	ctx, cancel := context.WithTimeout(parent, h.o.HelloTimeout)
	defer cancel()

	req := Hello{Protocol: ProtocolVersion, Profile: h.o.Profile, Directory: h.o.Directory,
		Host: HostInfo{Name: h.o.HostName, Version: h.o.HostVersion}}

	type answer struct {
		m   Manifest
		err error
	}
	done := make(chan answer, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- answer{err: fmt.Errorf("panicked in hello: %v", r)}
			}
		}()
		m, err := e.Hello(WithLogger(ctx, log), req)
		done <- answer{m, err}
	}()

	var a answer
	select {
	case a = <-done:
	case <-ctx.Done():
		if parent.Err() != nil {
			return Manifest{}, fmt.Errorf("extension %q: hello cancelled: %w", name, parent.Err())
		}
		return Manifest{}, fmt.Errorf("extension %q: no answer to hello within %s", name, h.o.HelloTimeout)
	}

	return checkManifest(name, a.m, a.err)
}

func checkManifest(name string, m Manifest, err error) (Manifest, error) {
	if errors.Is(err, ErrProtocol) {
		return Manifest{}, fmt.Errorf("extension %q refused parley extension protocol %d: %s: %w",
			name, ProtocolVersion, AsError(err).Message, ErrProtocol)
	}
	if err != nil {
		return Manifest{}, fmt.Errorf("extension %q: hello: %w", name, err)
	}
	if m.Protocol == 0 {
		return Manifest{}, fmt.Errorf("extension %q did not say which protocol it speaks: its manifest must set protocol %d: %w",
			name, ProtocolVersion, ErrProtocol)
	}
	if m.Protocol != ProtocolVersion {
		return Manifest{}, fmt.Errorf("extension %q speaks parley extension protocol %d, and this parley speaks %d: "+
			"install a build of %q for protocol %d, or a parley that speaks %d: %w",
			name, m.Protocol, ProtocolVersion, name, ProtocolVersion, m.Protocol, ErrProtocol)
	}
	if m.Name != name {
		return Manifest{}, fmt.Errorf("extension enabled as %q calls itself %q: check the profile's command", name, m.Name)
	}

	return m, nil
}

// newMember builds the routing for one manifest, refusing a manifest that
// names the same thing twice.
func (h *Host) newMember(name string, e Extension, m Manifest) (*member, error) {
	mem := &member{
		ext: e, m: m,
		ports: map[string]bool{}, hooks: map[string]bool{}, foldKinds: map[string]bool{},
		queue:   make(chan func(context.Context), h.o.QueueSize),
		quit:    make(chan struct{}),
		drained: make(chan struct{}),
	}

	for _, p := range m.Ports {
		if !knownPorts[p] {
			h.logf("extension %q: port %q is not one this parley knows; ignored", name, p)
			continue
		}
		mem.ports[p] = true
	}
	for _, k := range m.Hooks {
		if !knownHooks[k] {
			h.logf("extension %q: hook %q is not one this parley knows; ignored", name, k)
			continue
		}
		mem.hooks[k] = true
	}
	for _, k := range m.FoldKinds {
		mem.foldKinds[k] = true
	}

	if err := unique("kind", kindNames(m.Kinds)); err != nil {
		return nil, fmt.Errorf("extension %q: %w", name, err)
	}
	if err := unique("verb", verbNames(m.Verbs)); err != nil {
		return nil, fmt.Errorf("extension %q: %w", name, err)
	}
	if err := unique("tool", toolNames(m.Tools)); err != nil {
		return nil, fmt.Errorf("extension %q: %w", name, err)
	}

	return mem, nil
}

// add routes mem's names, refusing any already owned by the core or by
// another extension. Nothing is added unless everything is.
func (h *Host) add(mem *member) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	name := mem.m.Name
	if _, taken := h.byName[name]; taken {
		return fmt.Errorf("extension %q: already registered", name)
	}

	checks := []struct {
		what     string
		names    []string
		reserved []string
		table    map[string]*member
	}{
		{"kind", kindNames(mem.m.Kinds), h.o.Reserved.Kinds, h.kinds},
		{"verb", verbNames(mem.m.Verbs), h.o.Reserved.Verbs, h.verbs},
		{"tool", toolNames(mem.m.Tools), h.o.Reserved.Tools, h.tools},
	}
	for _, c := range checks {
		for _, n := range c.names {
			if contains(c.reserved, n) {
				return fmt.Errorf("extension %q: %s %q belongs to parley's core", name, c.what, n)
			}
			if other, ok := c.table[n]; ok {
				return fmt.Errorf("extension %q: %s %q is already served by extension %q", name, c.what, n, other.m.Name)
			}
		}
	}
	for _, c := range checks {
		for _, n := range c.names {
			c.table[n] = mem
		}
	}

	h.byName[name] = mem
	h.members = append(h.members, mem)
	return nil
}

// Extensions lists every registered manifest, in registration order.
func (h *Host) Extensions() []Manifest {
	var out []Manifest
	for _, m := range h.snapshot() {
		out = append(out, m.m)
	}

	return out
}

// Stats reports each extension's health; it is the status the core shows.
func (h *Host) Stats() []Stat {
	var out []Stat
	for _, m := range h.snapshot() {
		out = append(out, m.stat())
	}

	return out
}

func (m *member) stat() Stat {
	s := Stat{Name: m.m.Name, Version: m.m.Version, Down: m.down.Load(),
		Dropped: m.dropped.Load(), Abandoned: m.abandoned.Load(), Timeouts: m.timeouts.Load()}
	if m.logDropped != nil {
		s.LogDropped = m.logDropped.Load()
	}
	if r, ok := m.reason.Load().(string); ok {
		s.Reason = r
	}
	if dc, ok := m.ext.(dropCounter); ok {
		s.Dropped += dc.Dropped()
	}
	if ac, ok := m.ext.(abandonCounter); ok {
		s.Abandoned += ac.Abandoned()
	}

	return s
}

// Close stops every extension, all at once. Each first gets FlushTimeout
// to deliver the notifications already queued for it (a hook's one
// presence event is sent just before parley exits), and what is left is
// counted as abandoned. Ports answer null afterwards.
func (h *Host) Close() error {
	members := h.snapshot()
	errs := make([]error, len(members))

	var wg sync.WaitGroup
	for i, m := range members {
		if m.closed.Swap(true) {
			continue
		}
		wg.Add(1)
		go func(i int, m *member) {
			defer wg.Done()
			errs[i] = h.closeMember(m)
		}(i, m)
	}
	wg.Wait()

	return errors.Join(errs...)
}

func (h *Host) closeMember(m *member) error {
	close(m.quit)
	select {
	case <-m.drained:
	case <-time.After(h.o.FlushTimeout + 50*time.Millisecond):
		m.abandoned.Add(uint64(len(m.queue)))
	}

	if err := safeClose(m.ext); err != nil {
		return fmt.Errorf("extension %q: close: %w", m.m.Name, err)
	}

	return nil
}

// ---- ports ----

// AuthToken asks the extensions filling auth.token, in order, for a
// credential. The null answer is ok=false: the core signs in its own way.
func (h *Host) AuthToken(ctx context.Context, r AuthRequest) (AuthToken, bool) {
	if r.Profile == "" {
		r.Profile = h.o.Profile
	}

	for _, m := range h.withPort(PortAuthToken) {
		var tok AuthToken
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodAuthToken, func(ctx context.Context) error {
			var err error
			tok, err = m.ext.AuthToken(ctx, r)
			return err
		})
		if err != nil || tok.Token == "" {
			continue
		}

		return tok, true
	}

	return AuthToken{}, false
}

// Presence tells every extension filling presence that a session's state
// changed. It never blocks: a full queue drops the event and counts it.
func (h *Host) Presence(p PresenceEvent) {
	for _, m := range h.withPort(PortPresence) {
		h.notify(m, func(ctx context.Context) { m.ext.Presence(ctx, p) })
	}
}

// Wake decides, for each post in r, whether it holds the reader's turn and
// what mark its wake line carries. Extensions filling wake are asked in
// registration order: the first opinion with a hold decides it, and every
// mark is kept. A post nobody has an opinion on gets DefaultWake.
//
// The core folds a round's rows (Fold) before it asks Wake about them, so
// an opinion is formed on state that already includes the posts it is
// about: Fold returns only after every extension answered.
func (h *Host) Wake(ctx context.Context, r WakeRequest) []WakeDecision {
	n := len(r.Posts)
	holds := make([]*bool, n)
	marks := make([][]string, n)

	for _, m := range h.withPort(PortWake) {
		var res WakeResult
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodWake, func(ctx context.Context) error {
			var err error
			res, err = m.ext.WakeOpinion(ctx, r)
			return err
		})
		if err != nil {
			continue
		}
		if len(res.Opinions) != n {
			h.logf("extension %q: wake.opinion answered %d opinions for %d posts; ignored", m.m.Name, len(res.Opinions), n)
			continue
		}
		for i, op := range res.Opinions {
			if holds[i] == nil && op.Hold != nil {
				hold := *op.Hold
				holds[i] = &hold
			}
			if op.Mark != "" {
				marks[i] = append(marks[i], op.Mark)
			}
		}
	}

	out := make([]WakeDecision, n)
	for i, p := range r.Posts {
		d := h.defaultWake(p)
		if holds[i] != nil {
			d.Hold = *holds[i]
		}
		if len(marks[i]) > 0 {
			d.Mark = strings.Join(append(nonEmpty(d.Mark), marks[i]...), " ")
		}
		out[i] = d
	}

	return out
}

func (h *Host) defaultWake(p WakePost) WakeDecision {
	if h.o.DefaultWake != nil {
		return h.o.DefaultWake(p)
	}

	return WakeDecision{Hold: p.Addressed}
}

// WorkflowGate is what a move out of r.Stage must satisfy. The null answer
// is the zero MoveGate: no gate.
func (h *Host) WorkflowGate(ctx context.Context, r GateRequest) MoveGate {
	for _, m := range h.withPort(PortWorkflow) {
		var g MoveGate
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodWorkflowGate, func(ctx context.Context) error {
			var err error
			g, err = m.ext.WorkflowGate(ctx, r)
			return err
		})
		if err != nil {
			continue
		}

		return g
	}

	return MoveGate{}
}

// Persona is the actor's persona. The null answer is none.
func (h *Host) Persona(ctx context.Context, r PersonaRequest) Persona {
	for _, m := range h.withPort(PortPersona) {
		var p Persona
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodPersona, func(ctx context.Context) error {
			var err error
			p, err = m.ext.Persona(ctx, r)
			return err
		})
		if err != nil || p.Name == "" {
			continue
		}

		return p
	}

	return Persona{}
}

// SearchPeople finds people to grant access to. The null answer is
// LocalPeople: the identities on this machine.
func (h *Host) SearchPeople(ctx context.Context, q PeopleQuery) []Person {
	for _, m := range h.withPort(PortPeople) {
		var res PeopleResult
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodPeople, func(ctx context.Context) error {
			var err error
			res, err = m.ext.SearchPeople(ctx, q)
			return err
		})
		if err != nil {
			continue
		}

		return res.People
	}

	if h.o.LocalPeople == nil {
		return nil
	}

	return h.o.LocalPeople(ctx, q)
}

// Kinds lists the post kinds live extensions registered.
func (h *Host) Kinds() []KindSpec {
	var out []KindSpec
	for _, m := range h.live() {
		out = append(out, m.m.Kinds...)
	}

	return out
}

// ValidateKind checks, and lets the owning extension shape, a new post of
// a registered kind. registered is false when no live extension
// registered row.Kind (the null answer: the core treats it as unknown).
// content is what to write: the extension's replacement, or row.Content.
// err is non-nil only for a deliberate refusal (ErrRefused), whose
// message is the extension's reason.
func (h *Host) ValidateKind(ctx context.Context, conversation string, row event.Event) (registered bool, content json.RawMessage, err error) {
	m := h.route(h.kinds, string(row.Kind))
	if m == nil || m.down.Load() {
		return false, nil, nil
	}

	var res KindResult
	err = h.invoke(ctx, m, h.o.CallTimeout, MethodKindValidate, func(ctx context.Context) error {
		var err error
		res, err = m.ext.ValidateKind(ctx, KindCheck{Conversation: conversation, Row: row})
		return err
	})
	if errors.Is(err, ErrRefused) {
		return true, nil, err
	}
	if err != nil {
		return false, nil, nil
	}
	if len(res.Content) == 0 {
		return true, row.Content, nil
	}

	return true, res.Content, nil
}

// Fold hands each extension filling fold the rows of (r.From, r.To] it
// asked for, and returns each one's result by extension name. A batch the
// kind filter emptied is still sent, so each extension's cursor reaches
// r.To. A failed fold is simply absent from the map; a result with Gap set
// asks the caller to resend from its Through.
func (h *Host) Fold(ctx context.Context, r FoldRequest) map[string]FoldResult {
	out := map[string]FoldResult{}
	for _, m := range h.withPort(PortFold) {
		req := r
		req.Rows = m.filter(r.Rows)

		var res FoldResult
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodFold, func(ctx context.Context) error {
			var err error
			res, err = m.ext.Fold(ctx, req)
			return err
		})
		if err != nil {
			continue
		}

		out[m.m.Name] = res
	}

	return out
}

func (m *member) filter(rows []FoldRow) []FoldRow {
	if len(m.foldKinds) == 0 {
		return rows
	}

	out := []FoldRow{}
	for _, r := range rows {
		if m.foldKinds[string(r.Row.Kind)] {
			out = append(out, r)
		}
	}

	return out
}

// Verbs lists the CLI verbs live extensions serve.
func (h *Host) Verbs() []VerbSpec {
	var out []VerbSpec
	for _, m := range h.live() {
		out = append(out, m.m.Verbs...)
	}

	return out
}

// RunVerb runs a verb. A verb nobody declared is ErrUndeclared; one whose
// extension stopped is ErrDown. Verbs are asked for by name, so failures
// are returned rather than hidden behind a null answer.
func (h *Host) RunVerb(ctx context.Context, r VerbRequest) (VerbResult, error) {
	m := h.route(h.verbs, r.Verb)
	if m == nil {
		return VerbResult{}, Undeclared("verb", r.Verb)
	}

	var res VerbResult
	err := h.invoke(ctx, m, h.o.VerbTimeout, MethodVerbRun, func(ctx context.Context) error {
		var err error
		res, err = m.ext.RunVerb(ctx, r)
		return err
	})
	if err != nil {
		return VerbResult{}, err
	}

	return res, nil
}

// Tools lists the MCP tools live extensions serve.
func (h *Host) Tools() []ToolSpec {
	var out []ToolSpec
	for _, m := range h.live() {
		out = append(out, m.m.Tools...)
	}

	return out
}

// CallTool calls an MCP tool, with RunVerb's error rules.
func (h *Host) CallTool(ctx context.Context, c ToolCall) (ToolResult, error) {
	m := h.route(h.tools, c.Name)
	if m == nil {
		return ToolResult{}, Undeclared("tool", c.Name)
	}

	var res ToolResult
	err := h.invoke(ctx, m, h.o.VerbTimeout, MethodToolCall, func(ctx context.Context) error {
		var err error
		res, err = m.ext.CallTool(ctx, c)
		return err
	})
	if err != nil {
		return ToolResult{}, err
	}

	return res, nil
}

// Hook runs a host hook through every extension that declared it and
// merges what they add: contexts joined in registration order, the turn
// held if any holds it. wait_round is sent as a notification and returns
// the zero result at once, so the wait loop never waits on it.
func (h *Host) Hook(ctx context.Context, e HookEvent) HookResult {
	if !knownHooks[e.Event] {
		return HookResult{}
	}

	members := h.withHook(e.Event)
	if e.Event == HookWaitRound {
		for _, m := range members {
			h.notify(m, func(ctx context.Context) { _, _ = m.ext.Hook(ctx, e) })
		}
		return HookResult{}
	}

	var out HookResult
	var contexts []string
	for _, m := range members {
		var res HookResult
		err := h.invoke(ctx, m, h.o.CallTimeout, MethodHook, func(ctx context.Context) error {
			var err error
			res, err = m.ext.Hook(ctx, e)
			return err
		})
		if err != nil {
			continue
		}
		if res.Context != "" {
			contexts = append(contexts, res.Context)
		}
		if res.Hold && !out.Hold {
			out.Hold, out.Reason = true, res.Reason
		}
	}
	out.Context = strings.Join(contexts, "\n")

	return out
}

// ---- calls, notifications, failure ----

// running is one call on its own goroutine, so a call that outlives its
// deadline can be counted as stuck until it returns.
type running struct {
	mu        sync.Mutex
	finished  bool
	abandoned bool
}

// abandon marks the call stuck when it is still running; true if so.
func (r *running) abandon() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return false
	}
	r.abandoned = true

	return true
}

// finish ends the call; a call counted as stuck stops counting.
func (r *running) finish(m *member) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.finished = true
	if r.abandoned {
		m.stuck.Add(-1)
	}
}

// invoke runs one call on m under a deadline. The call runs on its own
// goroutine so an in-process extension that ignores its context still
// cannot hold the core past the deadline; a panic there marks the
// extension down, as a crash does over stdio. Such goroutines are bounded:
// after MaxStuck of them, or MaxTimeouts misses in a row, the extension is
// marked down and gets no more calls.
func (h *Host) invoke(ctx context.Context, m *member, timeout time.Duration, method string, fn func(context.Context) error) error {
	if m.down.Load() || m.closed.Load() {
		return fmt.Errorf("extension %q: %w", m.m.Name, ErrDown)
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ctx = WithLogger(ctx, m.log)

	call := &running{}
	done := make(chan error, 1)
	go func() {
		defer call.finish(m)
		defer func() {
			if r := recover(); r != nil {
				done <- h.markDown(m, fmt.Sprintf("panicked in %s: %v", method, r))
			}
		}()
		done <- fn(ctx)
	}()

	select {
	case err := <-done:
		return h.settle(ctx, m, call, method, err)
	case <-ctx.Done():
		return h.expired(ctx, m, call, method)
	}
}

// settle normalises a call's error so both transports report it alike.
func (h *Host) settle(ctx context.Context, m *member, call *running, method string, err error) error {
	if err == nil {
		m.inARow.Store(0)
		return nil
	}
	if errors.Is(err, ErrDown) {
		return h.markDown(m, h.stopReason(m, err))
	}
	if ctx.Err() != nil && isContextErr(err) {
		return h.expired(ctx, m, call, method)
	}

	m.inARow.Store(0)
	pe := AsError(err)
	if pe.Code != CodeRefused && pe.Code != CodeUndeclared {
		h.logf("extension %q: %s: %s", m.m.Name, method, pe.Message)
	}

	return pe
}

func (h *Host) expired(ctx context.Context, m *member, call *running, method string) error {
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ctx.Err()
	}

	m.timeouts.Add(1)
	if call.abandon() {
		m.stuck.Add(1)
	}
	h.logf("extension %q: %s: no answer within its deadline", m.m.Name, method)

	if n := m.inARow.Add(1); int(n) >= h.o.MaxTimeouts {
		_ = h.markDown(m, fmt.Sprintf("%d calls in a row missed their deadline", n))
	}
	if n := m.stuck.Load(); int(n) >= h.o.MaxStuck {
		_ = h.markDown(m, fmt.Sprintf("%d calls are still running past their deadline", n))
	}

	return fmt.Errorf("extension %q: %s: %w", m.m.Name, method, ErrTimeout)
}

func (h *Host) stopReason(m *member, err error) string {
	if s, ok := m.ext.(stopper); ok && s.Err() != nil {
		return s.Err().Error()
	}

	return err.Error()
}

// markDown takes m out of routing for good and warns once.
func (h *Host) markDown(m *member, reason string) error {
	m.downOnce.Do(func() {
		m.reason.Store(reason)
		m.down.Store(true)
		if m.closed.Load() {
			return
		}
		h.logf("parley: extension %q stopped: %s; its ports fall back to defaults", m.m.Name, reason)
		if h.o.OnDown != nil {
			go h.o.OnDown(m.stat())
		}
	})

	return fmt.Errorf("extension %q: %w", m.m.Name, ErrDown)
}

// watch marks a process extension down the moment it stops.
func (h *Host) watch(m *member, s stopper) {
	select {
	case <-s.Done():
	case <-m.quit:
		return
	}
	if m.closed.Load() {
		return
	}

	reason := "stopped"
	if err := s.Err(); err != nil {
		reason = err.Error()
	}
	_ = h.markDown(m, reason)
}

// notify queues fn for m without ever blocking.
func (h *Host) notify(m *member, fn func(context.Context)) {
	if m.down.Load() || m.closed.Load() {
		return
	}

	select {
	case m.queue <- fn:
	default:
		m.dropped.Add(1)
	}
}

// drain delivers m's notifications one at a time, in order. When Close
// asks it to stop it delivers what is queued, for FlushTimeout at most.
func (h *Host) drain(m *member) {
	defer close(m.drained)
	for {
		select {
		case <-m.quit:
			h.flush(m)
			return
		case fn := <-m.queue:
			h.deliver(m, fn)
		}
	}
}

func (h *Host) flush(m *member) {
	deadline := time.Now().Add(h.o.FlushTimeout)
	for time.Now().Before(deadline) {
		select {
		case fn := <-m.queue:
			h.deliver(m, fn)
		default:
			return
		}
	}
	m.abandoned.Add(uint64(len(m.queue)))
}

func (h *Host) deliver(m *member, fn func(context.Context)) {
	if m.down.Load() {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), h.o.CallTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			_ = h.markDown(m, fmt.Sprintf("panicked in a notification: %v", r))
		}
	}()
	fn(WithLogger(ctx, m.log))
}

// ---- routing helpers ----

func (h *Host) snapshot() []*member {
	h.mu.RLock()
	defer h.mu.RUnlock()

	return append([]*member(nil), h.members...)
}

func (h *Host) live() []*member {
	var out []*member
	for _, m := range h.snapshot() {
		if m.down.Load() || m.closed.Load() {
			continue
		}
		out = append(out, m)
	}

	return out
}

func (h *Host) withPort(port string) []*member {
	var out []*member
	for _, m := range h.live() {
		if m.ports[port] {
			out = append(out, m)
		}
	}

	return out
}

func (h *Host) withHook(hook string) []*member {
	var out []*member
	for _, m := range h.live() {
		if m.hooks[hook] {
			out = append(out, m)
		}
	}

	return out
}

func (h *Host) route(table map[string]*member, name string) *member {
	h.mu.RLock()
	defer h.mu.RUnlock()

	return table[name]
}

// newLogger is one extension's way into the host's log: one line per
// call, newlines escaped so an extension cannot forge lines, each line
// capped at MaxLogLine, and at most LogPerSecond lines a second.
func (h *Host) newLogger(name string, dropped *atomic.Uint64) Logger {
	var mu sync.Mutex
	var window time.Time
	var n int

	return func(level, msg string) {
		mu.Lock()
		now := time.Now()
		if now.Sub(window) >= time.Second {
			window, n = now, 0
		}
		n++
		over := n > h.o.LogPerSecond
		mu.Unlock()
		if over {
			dropped.Add(1)
			return
		}

		if level == "" {
			level = "info"
		}
		h.logf("extension %q: %s: %s", name, oneLine(level, 16), oneLine(msg, MaxLogLine))
	}
}

// oneLine is s with line breaks escaped, cut to max bytes.
func oneLine(s string, max int) string {
	s = strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(s)
	if len(s) <= max {
		return s
	}

	return s[:max] + "…"
}

func (h *Host) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	h.logMu.Lock()
	defer h.logMu.Unlock()
	_, _ = io.WriteString(h.o.Log, strings.TrimRight(line, "\n")+"\n")
}

func safeClose(e Extension) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panicked in close: %v", r)
		}
	}()

	return e.Close()
}

func unique(what string, names []string) error {
	seen := map[string]bool{}
	for _, n := range names {
		if n == "" {
			return fmt.Errorf("a %s with no name", what)
		}
		if seen[n] {
			return fmt.Errorf("%s %q declared twice", what, n)
		}
		seen[n] = true
	}

	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}

	return false
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}

	return []string{s}
}

func orDuration(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}

	return d
}

func orInt(n, def int) int {
	if n <= 0 {
		return def
	}

	return n
}

func kindNames(ks []KindSpec) []string {
	out := make([]string, 0, len(ks))
	for _, k := range ks {
		out = append(out, k.Kind)
	}

	return out
}

func verbNames(vs []VerbSpec) []string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		out = append(out, v.Name)
	}

	return out
}

func toolNames(ts []ToolSpec) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.Name)
	}

	return out
}
