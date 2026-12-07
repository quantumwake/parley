package stdio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/ext"
)

// Most parley commands are short (post, read, a hook) and reach no
// extension port at all. Starting every enabled extension for each of
// them would add a process start and a handshake to every command. So an
// extension's manifest is cached, keyed by what would change it, and a
// Lazy extension answers hello from the cache and starts its process only
// when a call or notification reaches it.

// ManifestCache stores manifests as one JSON file per key under Dir. The
// key covers the executable (path, size, modification time), its
// arguments and environment, and the hello it was asked: a rebuilt
// binary, a changed profile or another protocol version misses.
type ManifestCache struct {
	Dir string
}

func (mc *ManifestCache) key(spec Spec, h ext.Hello) (string, error) {
	fi, err := os.Stat(spec.Path)
	if err != nil {
		return "", err
	}

	sum := sha256.New()
	fmt.Fprintf(sum, "%s\x00%d\x00%d\x00%d\x00%s\x00%s\x00%s\x00%s\x00%s",
		spec.Path, fi.Size(), fi.ModTime().UnixNano(), h.Protocol, h.Profile, h.Directory,
		h.Host.Version, strings.Join(spec.Args, "\x01"), strings.Join(spec.Env, "\x01"))

	return hex.EncodeToString(sum.Sum(nil)), nil
}

func (mc *ManifestCache) load(key string) (ext.Manifest, bool) {
	b, err := os.ReadFile(filepath.Join(mc.Dir, key+".json"))
	if err != nil {
		return ext.Manifest{}, false
	}

	var m ext.Manifest
	if json.Unmarshal(b, &m) != nil {
		return ext.Manifest{}, false
	}

	return m, true
}

// store writes atomically: a concurrent parley reads the old file or the
// new one, never half of one.
func (mc *ManifestCache) store(key string, m ext.Manifest) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(mc.Dir, 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(mc.Dir, key+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("write manifest cache: %v %v", werr, cerr)
	}

	return os.Rename(tmp.Name(), filepath.Join(mc.Dir, key+".json"))
}

// Lazy is an extension whose process starts on first use. It implements
// ext.Extension. Hello answers from the cache when it can; on a miss it
// starts the process, handshakes, and caches the answer.
type Lazy struct {
	spec         Spec
	cache        *ManifestCache
	helloTimeout time.Duration

	mu     sync.Mutex
	hello  ext.Hello
	key    string
	cached *ext.Manifest
	c      *Client
	cur    atomic.Pointer[Client] // c, readable without waiting out a start
	closed bool

	logFn atomic.Pointer[ext.Logger]

	done    chan struct{}
	endOnce sync.Once
	err     error
}

// NewLazy returns an extension that starts spec only when needed. A nil
// cache never hits: the process starts at Hello.
func NewLazy(spec Spec, cache *ManifestCache) *Lazy {
	return &Lazy{spec: spec, cache: cache, helloTimeout: ext.DefaultHelloTimeout, done: make(chan struct{})}
}

// Started says whether the process has been started.
func (l *Lazy) Started() bool {
	return l.cur.Load() != nil
}

// Done closes when the started process stops, or when starting it failed.
func (l *Lazy) Done() <-chan struct{} { return l.done }

// Err says why it stopped; nil while it runs or has not started.
func (l *Lazy) Err() error {
	select {
	case <-l.done:
		return l.err
	default:
		return nil
	}
}

func (l *Lazy) Dropped() uint64 {
	if c := l.client0(); c != nil {
		return c.Dropped()
	}
	return 0
}

func (l *Lazy) Abandoned() uint64 {
	if c := l.client0(); c != nil {
		return c.Abandoned()
	}
	return 0
}

func (l *Lazy) SetLog(lg ext.Logger) {
	l.logFn.Store(&lg)
	if c := l.client0(); c != nil {
		c.SetLog(lg)
	}
}

func (l *Lazy) client0() *Client {
	return l.cur.Load()
}

// Hello answers from the cache, or starts the process and asks it.
func (l *Lazy) Hello(ctx context.Context, h ext.Hello) (ext.Manifest, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.hello = h
	if l.cache != nil {
		if key, err := l.cache.key(l.spec, h); err == nil {
			l.key = key
		}
	}
	if m, ok := l.lookup(); ok {
		l.cached = &m
		return m, nil
	}

	c, m, err := l.startLocked(ctx)
	if err != nil {
		return ext.Manifest{}, err
	}
	l.c = c
	l.cur.Store(c)
	l.remember(m)
	go l.follow(c)

	return m, nil
}

func (l *Lazy) lookup() (ext.Manifest, bool) {
	if l.cache == nil || l.key == "" {
		return ext.Manifest{}, false
	}

	return l.cache.load(l.key)
}

func (l *Lazy) remember(m ext.Manifest) {
	if l.cache == nil || l.key == "" {
		return
	}
	_ = l.cache.store(l.key, m)
}

// startLocked starts the process and handshakes, under ctx and the hello
// deadline.
func (l *Lazy) startLocked(ctx context.Context) (*Client, ext.Manifest, error) {
	c, err := Start(l.spec)
	if err != nil {
		return nil, ext.Manifest{}, err
	}
	if lg := l.logFn.Load(); lg != nil {
		c.SetLog(*lg)
	}

	hctx, cancel := context.WithTimeout(ctx, l.helloTimeout)
	defer cancel()
	m, err := c.Hello(hctx, l.hello)
	if err != nil {
		_ = c.Close()
		return nil, ext.Manifest{}, err
	}

	return c, m, nil
}

// client is the running process, started on first use. Starting is not
// bounded by the caller's context, which may be a short port deadline:
// the start finishes under its own hello deadline, and later calls use it.
func (l *Lazy) client() (*Client, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.c != nil {
		return l.c, nil
	}
	if l.closed {
		return nil, fmt.Errorf("%w: closed", ext.ErrDown)
	}
	select {
	case <-l.done:
		return nil, fmt.Errorf("%w: %v", ext.ErrDown, l.err)
	default:
	}

	c, m, err := l.startLocked(context.Background())
	if err != nil {
		l.end(fmt.Errorf("start: %w", err))
		return nil, fmt.Errorf("%w: start: %v", ext.ErrDown, err)
	}
	if l.cached != nil && !reflect.DeepEqual(m, *l.cached) {
		// The routing was built from the cached manifest. Calls it no
		// longer declares are refused by the client; the next parley
		// routes the new one.
		l.remember(m)
		if lg := l.logFn.Load(); lg != nil {
			(*lg)("warn", "manifest changed since it was cached; the new one applies from the next parley")
		}
	}
	l.c = c
	l.cur.Store(c)
	go l.follow(c)

	return c, nil
}

func (l *Lazy) follow(c *Client) {
	<-c.Done()
	l.end(c.Err())
}

func (l *Lazy) end(err error) {
	l.endOnce.Do(func() {
		l.err = err
		close(l.done)
	})
}

// Close stops the process if it was started.
func (l *Lazy) Close() error {
	l.mu.Lock()
	l.closed = true
	c := l.c
	l.mu.Unlock()

	if c == nil {
		return nil
	}

	return c.Close()
}

// ---- forwarded, starting on first use ----

func (l *Lazy) AuthToken(ctx context.Context, r ext.AuthRequest) (ext.AuthToken, error) {
	c, err := l.client()
	if err != nil {
		return ext.AuthToken{}, err
	}
	return c.AuthToken(ctx, r)
}

func (l *Lazy) Presence(ctx context.Context, p ext.PresenceEvent) {
	c, err := l.client()
	if err != nil {
		return
	}
	c.Presence(ctx, p)
}

func (l *Lazy) WakeOpinion(ctx context.Context, r ext.WakeRequest) (ext.WakeResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.WakeResult{}, err
	}
	return c.WakeOpinion(ctx, r)
}

func (l *Lazy) WorkflowGate(ctx context.Context, r ext.GateRequest) (ext.MoveGate, error) {
	c, err := l.client()
	if err != nil {
		return ext.MoveGate{}, err
	}
	return c.WorkflowGate(ctx, r)
}

func (l *Lazy) Persona(ctx context.Context, r ext.PersonaRequest) (ext.Persona, error) {
	c, err := l.client()
	if err != nil {
		return ext.Persona{}, err
	}
	return c.Persona(ctx, r)
}

func (l *Lazy) SearchPeople(ctx context.Context, q ext.PeopleQuery) (ext.PeopleResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.PeopleResult{}, err
	}
	return c.SearchPeople(ctx, q)
}

func (l *Lazy) ValidateKind(ctx context.Context, k ext.KindCheck) (ext.KindResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.KindResult{}, err
	}
	return c.ValidateKind(ctx, k)
}

func (l *Lazy) Fold(ctx context.Context, r ext.FoldRequest) (ext.FoldResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.FoldResult{}, err
	}
	return c.Fold(ctx, r)
}

func (l *Lazy) RunVerb(ctx context.Context, r ext.VerbRequest) (ext.VerbResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.VerbResult{}, err
	}
	return c.RunVerb(ctx, r)
}

func (l *Lazy) CallTool(ctx context.Context, t ext.ToolCall) (ext.ToolResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.ToolResult{}, err
	}
	return c.CallTool(ctx, t)
}

func (l *Lazy) Hook(ctx context.Context, e ext.HookEvent) (ext.HookResult, error) {
	c, err := l.client()
	if err != nil {
		return ext.HookResult{}, err
	}
	return c.Hook(ctx, e)
}
