// Package stdio is the host side of the out-of-process transport: it
// starts an extension executable and speaks the protocol to it over the
// child's stdin and stdout, one JSON-RPC message per line.
//
// A Client is an ext.Extension, so the Host registers it exactly as it
// registers an in-process one. What this package adds is what only a
// process needs:
//
//   - Start never searches PATH. The profile names the extension and
//     gives the absolute path of its command; nothing is discovered.
//   - The child gets a minimal environment (MinimalEnv) unless the
//     profile passes one: parley's own environment holds tokens and keys
//     the extension did not ask for. An empty environment stays empty; it
//     never falls back to inheriting parley's.
//   - The child's stderr goes to a log writer, capped, never to the
//     user's terminal, where it would land in the middle of a hook's
//     output.
//   - The client owns the pipes and waits on the process by itself, so the
//     child exiting is seen at once even when a grandchild still holds
//     stdout open. The child runs in its own process group, and stopping
//     it kills the group: nothing it spawned outlives it holding a pipe.
//   - Writes go through one goroutine. Requests wait for it under their
//     context; notifications go into a bounded queue and are dropped, and
//     counted, when it is full. A child that stops reading stdin cannot
//     block the core. Close delivers what is queued, for FlushTimeout at
//     most, and counts the rest as abandoned.
//   - A message too large for one frame fails alone (a request gets
//     CodeTooLarge, a notification is dropped); it is never written, so
//     it cannot end the extension.
//   - A malformed frame, an over-long line or the child exiting ends the
//     client for good: every pending call fails with ext.ErrDown and
//     Done closes. There is no restart; the Host falls back to null.
//   - Before hello only hello may be sent; after it, only what the
//     manifest declared. Anything else is refused here, never sent.
package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/internal/wire"
)

// Defaults for Spec.
const (
	DefaultQueueSize    = 256
	DefaultStderrCap    = 1 << 20
	DefaultKillGrace    = 2 * time.Second
	DefaultFlushTimeout = 500 * time.Millisecond
	// drainGrace is how long, after the child exits, the client keeps
	// reading frames it wrote just before exiting, before it closes the
	// pipes a grandchild may still hold.
	drainGrace = 200 * time.Millisecond
)

// Spec says how to start one extension.
type Spec struct {
	Name string   // the name the profile enabled it by; for messages
	Path string   // absolute path of the executable; PATH is never searched
	Args []string // arguments after the executable
	Dir  string   // working directory; the parley process's when empty

	// Env is the child's whole environment. Nil is MinimalEnv(): parley's
	// own variables (tokens, key paths) are not passed unless the profile
	// lists them. An empty, non-nil Env is an empty environment.
	Env []string

	// Stderr receives the child's stderr, up to StderrCap bytes; nil
	// discards it. It must not be the user's terminal.
	Stderr    io.Writer
	StderrCap int64

	MaxFrame     int           // longest line accepted from the child; ext.MaxFrame when 0
	QueueSize    int           // notifications waiting to be written before drops
	KillGrace    time.Duration // how long Close waits for an exit before killing, and after
	FlushTimeout time.Duration // how long Close spends writing queued notifications
}

// minimalEnvKeys are what a program needs to run at all.
var minimalEnvKeys = []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ", "USER", "LOGNAME", "SYSTEMROOT", "TEMP", "TMP"}

// MinimalEnv is the parley process's environment narrowed to what any
// program needs to run: no tokens, no key paths, no STATEFS_* settings.
// It is never nil: os/exec reads a nil Env as "inherit everything".
func MinimalEnv() []string {
	out := []string{}
	for _, k := range minimalEnvKeys {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}

	return out
}

// Client is a running extension process. It implements ext.Extension.
type Client struct {
	spec Spec
	cmd  *exec.Cmd

	stdin  *os.File // our end of the child's stdin
	stdout *os.File // our end of the child's stdout
	stderr *os.File // our end of the child's stderr

	reqs    chan []byte // requests, written in turn; senders wait under their context
	notes   chan []byte // notifications; full drops
	replies chan []byte // answers to the child's own requests; full drops

	mu      sync.Mutex
	pending map[string]chan wire.Message
	nextID  atomic.Int64

	manifest atomic.Pointer[ext.Manifest]
	logFn    atomic.Pointer[ext.Logger]

	exited     chan struct{} // the child process has exited
	readerDone chan struct{}
	stderrDone chan struct{}
	writerDone chan struct{}
	closing    chan struct{}
	closeOnce  sync.Once

	done    chan struct{} // the client is finished; nothing more will arrive
	endOnce sync.Once
	err     error // why it ended; read after done closes

	dropped   atomic.Uint64
	abandoned atomic.Uint64
	noise     atomic.Uint64 // unsolicited messages ignored
}

// Start launches the extension and returns once the process is running.
// The handshake is the Host's: Register calls Hello.
func Start(spec Spec) (*Client, error) {
	if spec.Path == "" {
		return nil, fmt.Errorf("extension %q: no command", spec.Name)
	}
	if !filepath.IsAbs(spec.Path) {
		return nil, fmt.Errorf("extension %q: command %q must be an absolute path: parley never searches PATH for extensions", spec.Name, spec.Path)
	}
	spec = withDefaults(spec)

	c := &Client{
		spec:       spec,
		reqs:       make(chan []byte),
		notes:      make(chan []byte, spec.QueueSize),
		replies:    make(chan []byte, 16),
		pending:    map[string]chan wire.Message{},
		exited:     make(chan struct{}),
		readerDone: make(chan struct{}),
		stderrDone: make(chan struct{}),
		writerDone: make(chan struct{}),
		closing:    make(chan struct{}),
		done:       make(chan struct{}),
	}
	if err := c.spawn(); err != nil {
		return nil, fmt.Errorf("extension %q: %w", spec.Name, err)
	}

	go c.writeLoop()
	go c.readLoop(wire.NewReader(c.stdout, spec.MaxFrame))
	go c.copyStderr()
	go c.waitLoop()

	return c, nil
}

func withDefaults(spec Spec) Spec {
	if spec.Env == nil {
		spec.Env = MinimalEnv()
	}
	if spec.StderrCap <= 0 {
		spec.StderrCap = DefaultStderrCap
	}
	if spec.QueueSize <= 0 {
		spec.QueueSize = DefaultQueueSize
	}
	if spec.KillGrace <= 0 {
		spec.KillGrace = DefaultKillGrace
	}
	if spec.FlushTimeout <= 0 {
		spec.FlushTimeout = DefaultFlushTimeout
	}
	if spec.MaxFrame <= 0 {
		spec.MaxFrame = ext.MaxFrame
	}

	return spec
}

// spawn starts the child on pipes the client owns. Passing *os.File to
// exec means exec starts no copying goroutines, so Wait returns when the
// child exits, whoever else holds the pipes.
func (c *Client) spawn() error {
	inR, inW, err := os.Pipe()
	if err != nil {
		return err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW)
		return err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		closeAll(inR, inW, outR, outW)
		return err
	}

	cmd := exec.Command(c.spec.Path, c.spec.Args...)
	cmd.Env = c.spec.Env
	cmd.Dir = c.spec.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.SysProcAttr = newProcessGroup()

	if err := cmd.Start(); err != nil {
		closeAll(inR, inW, outR, outW, errR, errW)
		return fmt.Errorf("start: %w", err)
	}
	// The child has its copies; ours of its ends would keep the pipes
	// open after it exits.
	closeAll(inR, outW, errW)

	c.cmd, c.stdin, c.stdout, c.stderr = cmd, inW, outR, errR
	return nil
}

func closeAll(fs ...*os.File) {
	for _, f := range fs {
		_ = f.Close()
	}
}

// Done closes when the process has stopped, for whatever reason.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err says why the process stopped; nil while it runs.
func (c *Client) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Dropped counts notifications dropped because the write queue was full
// or the notification was too large for a frame.
func (c *Client) Dropped() uint64 { return c.dropped.Load() }

// Abandoned counts notifications still queued when the client stopped.
func (c *Client) Abandoned() uint64 { return c.abandoned.Load() }

// SetLog takes the Host's logger for the extension's log notifications.
func (c *Client) SetLog(l ext.Logger) { c.logFn.Store(&l) }

// Close stops the extension within a fixed bound: it writes the queued
// notifications (FlushTimeout), closes stdin so the extension can exit on
// its own (KillGrace), then kills its process group and waits KillGrace
// more. It returns by then whatever the child does.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		close(c.closing)
		_ = c.stdin.SetWriteDeadline(time.Now().Add(c.spec.FlushTimeout))
		select {
		case <-c.writerDone:
		case <-time.After(c.spec.FlushTimeout + 100*time.Millisecond):
		}

		select {
		case <-c.done:
			return
		case <-time.After(c.spec.KillGrace):
		}

		c.killGroup()
		select {
		case <-c.done:
		case <-time.After(c.spec.KillGrace):
		}
	})

	return nil
}

func (c *Client) killGroup() {
	killProcessGroup(c.cmd.Process)
}

// ---- the extension interface, forwarded ----

func (c *Client) Hello(ctx context.Context, h ext.Hello) (ext.Manifest, error) {
	var m ext.Manifest
	if err := c.call(ctx, ext.MethodHello, h, &m); err != nil {
		return ext.Manifest{}, err
	}
	c.manifest.Store(&m)

	return m, nil
}

func (c *Client) AuthToken(ctx context.Context, r ext.AuthRequest) (ext.AuthToken, error) {
	var out ext.AuthToken
	return out, c.port(ctx, ext.PortAuthToken, ext.MethodAuthToken, r, &out)
}

func (c *Client) Presence(_ context.Context, p ext.PresenceEvent) {
	if !c.declares(ext.PortPresence) {
		return
	}
	c.notify(ext.MethodPresence, p)
}

func (c *Client) WakeOpinion(ctx context.Context, r ext.WakeRequest) (ext.WakeResult, error) {
	var out ext.WakeResult
	return out, c.port(ctx, ext.PortWake, ext.MethodWake, r, &out)
}

func (c *Client) WorkflowGate(ctx context.Context, r ext.GateRequest) (ext.MoveGate, error) {
	var out ext.MoveGate
	return out, c.port(ctx, ext.PortWorkflow, ext.MethodWorkflowGate, r, &out)
}

func (c *Client) Persona(ctx context.Context, r ext.PersonaRequest) (ext.Persona, error) {
	var out ext.Persona
	return out, c.port(ctx, ext.PortPersona, ext.MethodPersona, r, &out)
}

func (c *Client) SearchPeople(ctx context.Context, q ext.PeopleQuery) (ext.PeopleResult, error) {
	var out ext.PeopleResult
	return out, c.port(ctx, ext.PortPeople, ext.MethodPeople, q, &out)
}

func (c *Client) ValidateKind(ctx context.Context, k ext.KindCheck) (ext.KindResult, error) {
	m := c.manifest.Load()
	if m == nil || !hasKind(m.Kinds, string(k.Row.Kind)) {
		return ext.KindResult{}, ext.Undeclared("kind", string(k.Row.Kind))
	}

	var out ext.KindResult
	return out, c.call(ctx, ext.MethodKindValidate, k, &out)
}

func (c *Client) Fold(ctx context.Context, r ext.FoldRequest) (ext.FoldResult, error) {
	var out ext.FoldResult
	return out, c.port(ctx, ext.PortFold, ext.MethodFold, r, &out)
}

func (c *Client) RunVerb(ctx context.Context, r ext.VerbRequest) (ext.VerbResult, error) {
	m := c.manifest.Load()
	if m == nil || !hasVerb(m.Verbs, r.Verb) {
		return ext.VerbResult{}, ext.Undeclared("verb", r.Verb)
	}

	var out ext.VerbResult
	return out, c.call(ctx, ext.MethodVerbRun, r, &out)
}

func (c *Client) CallTool(ctx context.Context, t ext.ToolCall) (ext.ToolResult, error) {
	m := c.manifest.Load()
	if m == nil || !hasTool(m.Tools, t.Name) {
		return ext.ToolResult{}, ext.Undeclared("tool", t.Name)
	}

	var out ext.ToolResult
	return out, c.call(ctx, ext.MethodToolCall, t, &out)
}

func (c *Client) Hook(ctx context.Context, e ext.HookEvent) (ext.HookResult, error) {
	m := c.manifest.Load()
	if m == nil || !contains(m.Hooks, e.Event) {
		return ext.HookResult{}, ext.Undeclared("hook", e.Event)
	}
	if e.Event == ext.HookWaitRound {
		c.notify(ext.MethodHook, e)
		return ext.HookResult{}, nil
	}

	var out ext.HookResult
	return out, c.call(ctx, ext.MethodHook, e, &out)
}

// ---- calls ----

func (c *Client) declares(port string) bool {
	m := c.manifest.Load()
	return m != nil && contains(m.Ports, port)
}

func (c *Client) port(ctx context.Context, port, method string, params, result any) error {
	if !c.declares(port) {
		return ext.Undeclared("port", port)
	}

	return c.call(ctx, method, params, result)
}

// frame encodes one message, refusing one that would not fit a frame.
// The cap is the protocol's, not this client's MaxFrame: it is what the
// extension is guaranteed to accept.
func frame(m wire.Message) ([]byte, error) {
	b, err := wire.Encode(m)
	if err != nil {
		return nil, &ext.Error{Code: ext.CodeInvalidParams, Message: err.Error()}
	}
	if len(b) > ext.MaxFrame {
		return nil, &ext.Error{Code: ext.CodeTooLarge, Message: fmt.Sprintf(
			"%s of %d bytes exceeds the %d-byte frame cap", messageName(m), len(b), ext.MaxFrame)}
	}

	return b, nil
}

func messageName(m wire.Message) string {
	if m.Method != "" {
		return m.Method
	}

	return "response"
}

// call sends one request and waits for its response, the context, or the
// process ending, whichever comes first. A request abandoned by its
// context is cancelled on the extension's side with $/cancel.
func (c *Client) call(ctx context.Context, method string, params, result any) error {
	if method != ext.MethodHello && c.manifest.Load() == nil {
		return &ext.Error{Code: ext.CodeNoHello, Message: "no handshake yet"}
	}

	raw, err := wire.Params(params)
	if err != nil {
		return &ext.Error{Code: ext.CodeInvalidParams, Message: err.Error()}
	}

	id := strconv.FormatInt(c.nextID.Add(1), 10)
	b, err := frame(wire.Message{ID: json.RawMessage(id), Method: method, Params: raw})
	if err != nil {
		return err
	}

	reply := make(chan wire.Message, 1)
	c.mu.Lock()
	c.pending[id] = reply
	c.mu.Unlock()
	defer c.forget(id)

	select {
	case c.reqs <- b:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return c.downErr()
	}

	select {
	case m := <-reply:
		return decode(m, result)
	case <-ctx.Done():
		c.notify(ext.MethodCancel, ext.CancelParams{ID: json.RawMessage(id)})
		return ctx.Err()
	case <-c.done:
		return c.downErr()
	}
}

func decode(m wire.Message, result any) error {
	if m.Error != nil {
		return m.Error
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(m.Result, result); err != nil {
		return &ext.Error{Code: ext.CodeInvalidParams, Message: "result: " + err.Error()}
	}

	return nil
}

func (c *Client) forget(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) downErr() error {
	return fmt.Errorf("%w: %v", ext.ErrDown, c.err)
}

// notify queues a notification without blocking; a full queue, or a
// notification too large for a frame, drops it.
func (c *Client) notify(method string, params any) {
	raw, err := wire.Params(params)
	if err != nil {
		c.dropped.Add(1)
		return
	}
	b, err := frame(wire.Message{Method: method, Params: raw})
	if err != nil {
		c.dropped.Add(1)
		return
	}

	select {
	case <-c.done:
		return
	case <-c.closing:
		c.abandoned.Add(1)
		return
	default:
	}

	select {
	case c.notes <- b:
	default:
		c.dropped.Add(1)
	}
}

// ---- the process ----

// writeLoop is the only writer of the child's stdin, and closes it when
// it stops: on Close after flushing, or when the client ends.
func (c *Client) writeLoop() {
	defer close(c.writerDone)
	defer func() { _ = c.stdin.Close() }()

	for {
		var b []byte
		note := false
		select {
		case <-c.done:
			c.abandoned.Add(uint64(len(c.notes)))
			return
		case <-c.closing:
			c.flush()
			return
		case b = <-c.reqs:
		case b = <-c.replies:
		case b = <-c.notes:
			note = true
		}

		if _, err := c.stdin.Write(b); err != nil {
			if note {
				c.abandoned.Add(1)
			}
			c.abandoned.Add(uint64(len(c.notes)))
			c.brokenStdin(err)
			return
		}
	}
}

// flush writes the queued notifications until the queue is empty or the
// write deadline Close set has passed.
func (c *Client) flush() {
	for {
		select {
		case b := <-c.notes:
			if _, err := c.stdin.Write(b); err != nil {
				c.abandoned.Add(1 + uint64(len(c.notes)))
				return
			}
		default:
			return
		}
	}
}

// brokenStdin handles a failed write. Close's own deadline is not a fault;
// anything else is a child that is gone or broke its stdin, and the read
// side sees it end.
func (c *Client) brokenStdin(err error) {
	if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, os.ErrClosed) {
		return
	}

	c.killGroup()
}

// readLoop reads the child's stdout until it ends or breaks the protocol.
func (c *Client) readLoop(r *wire.Reader) {
	defer close(c.readerDone)

	err := c.read(r)
	switch {
	case err == nil:
		// stdout closed: normally because the child exited, which
		// waitLoop reports. A child that lives on without stdout can
		// answer nothing more, and is ended.
		select {
		case <-c.exited:
			return
		case <-time.After(c.spec.KillGrace):
		}
		c.end(errors.New("closed its stdout"))
		c.killGroup()
	case errors.Is(err, os.ErrClosed):
		// waitLoop closed it after the drain.
	default:
		c.end(err)
		c.killGroup()
	}
}

// read returns nil at a clean EOF, or what ended it.
func (c *Client) read(r *wire.Reader) error {
	for {
		m, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		kind, _ := m.Classify()
		switch kind {
		case wire.Response:
			c.deliver(m)
		case wire.Request:
			c.refuse(m)
		case wire.Notification:
			c.onNotification(m)
		}
	}
}

// waitLoop sees the child exit independently of its pipes. After a short
// drain for frames written just before the exit, it closes the pipes (a
// grandchild may still hold the other ends), kills what is left of the
// process group, and ends the client with the exit status.
func (c *Client) waitLoop() {
	werr := c.cmd.Wait()
	close(c.exited)

	drain := time.After(drainGrace)
	select {
	case <-c.readerDone:
	case <-drain:
	}
	select {
	case <-c.stderrDone:
	case <-drain:
	}
	_ = c.stdout.Close()
	_ = c.stderr.Close()
	c.killGroup()

	reason := errors.New("exited")
	if werr != nil {
		reason = fmt.Errorf("exited: %w", werr)
	}
	c.end(reason)
}

func (c *Client) copyStderr() {
	defer close(c.stderrDone)
	_, _ = io.Copy(&capped{w: c.spec.Stderr, left: c.spec.StderrCap}, c.stderr)
}

func (c *Client) deliver(m wire.Message) {
	c.mu.Lock()
	reply, ok := c.pending[string(m.ID)]
	c.mu.Unlock()
	if !ok {
		// A response to a request already abandoned: harmless.
		c.noise.Add(1)
		return
	}

	select {
	case reply <- m:
	default:
	}
}

// refuse answers a request from the extension: version 1 gives an
// extension nothing to call on the host. Answers have their own small
// queue, so an extension that floods requests cannot crowd out the host's
// notifications; past it they are dropped.
func (c *Client) refuse(m wire.Message) {
	b, err := frame(wire.Message{ID: m.ID, Error: &ext.Error{
		Code: ext.CodeMethodNotFound, Message: fmt.Sprintf("the host serves no method %q", m.Method)}})
	if err != nil {
		c.noise.Add(1)
		return
	}

	select {
	case c.replies <- b:
	default:
		c.noise.Add(1)
	}
}

func (c *Client) onNotification(m wire.Message) {
	if m.Method != ext.MethodLog {
		c.noise.Add(1)
		return
	}

	var p ext.LogParams
	if json.Unmarshal(m.Params, &p) != nil {
		c.noise.Add(1)
		return
	}
	if l := c.logFn.Load(); l != nil {
		(*l)(p.Level, p.Message)
	}
}

func (c *Client) end(reason error) {
	c.endOnce.Do(func() {
		c.err = reason
		close(c.done)
	})
}

// capped passes through at most left bytes and drops the rest: a chatty
// extension cannot fill the disk with its stderr.
type capped struct {
	w    io.Writer
	left int64
}

func (c *capped) Write(p []byte) (int, error) {
	if c.w == nil || c.left <= 0 {
		return len(p), nil
	}

	n := int64(len(p))
	if n > c.left {
		n = c.left
	}
	c.left -= n
	_, _ = c.w.Write(p[:n])

	return len(p), nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}

	return false
}

func hasKind(ks []ext.KindSpec, kind string) bool {
	for _, k := range ks {
		if k.Kind == kind {
			return true
		}
	}

	return false
}

func hasVerb(vs []ext.VerbSpec, name string) bool {
	for _, v := range vs {
		if v.Name == name {
			return true
		}
	}

	return false
}

func hasTool(ts []ext.ToolSpec, name string) bool {
	for _, t := range ts {
		if t.Name == name {
			return true
		}
	}

	return false
}
