package stdio_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/examples/parley-ext-echo/echo"
	"github.com/quantumwake/parley/pkg/ext"
	"github.com/quantumwake/parley/pkg/ext/stdio"
)

// Process-only behaviour: what a child process can do that an in-process
// value cannot, and what the transport promises about it.

func TestAnotherProtocolIsRefusedWithAClearMessage(t *testing.T) {
	c, err := stdio.Start(stdio.Spec{Name: "echo", Path: echoBin, Env: append(stdio.MinimalEnv(), "PARLEY_EXT_ECHO_PROTOCOL=2")})
	if err != nil {
		t.Fatal(err)
	}

	err = ext.NewHost(ext.Options{}).Register(context.Background(), "echo", c)
	if !errors.Is(err, ext.ErrProtocol) {
		t.Fatalf("want ErrProtocol, got %v", err)
	}
	if !strings.Contains(err.Error(), `extension "echo" speaks parley extension protocol 2, and this parley speaks 1`) {
		t.Fatalf("message: %v", err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a refused extension must be stopped")
	}
}

func TestAHelloWithNoAnswerTimesOut(t *testing.T) {
	c, err := stdio.Start(stdio.Spec{Name: "echo", Path: echoBin, Env: append(stdio.MinimalEnv(), "PARLEY_EXT_ECHO_MUTE=1")})
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = ext.NewHost(ext.Options{HelloTimeout: 200 * time.Millisecond}).Register(context.Background(), "echo", c)
	if err == nil || !strings.Contains(err.Error(), "no answer to hello") {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestPathIsNeverSearched(t *testing.T) {
	_, err := stdio.Start(stdio.Spec{Name: "echo", Path: "parley-ext-echo"})
	if err == nil || !strings.Contains(err.Error(), "never searches PATH") {
		t.Fatalf("got %v", err)
	}
}

func TestAMalformedFrameEndsTheExtensionNotTheHost(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})

	if _, err := r.h.RunVerb(context.Background(), ext.VerbRequest{Verb: "garbage"}); !errors.Is(err, ext.ErrDown) {
		t.Fatalf("want ErrDown, got %v", err)
	}
	s := r.h.Stats()[0]
	if !s.Down || !strings.Contains(s.Reason, "malformed frame") {
		t.Fatalf("stats %+v", s)
	}
	if got := r.h.Wake(context.Background(), ext.WakeRequest{Posts: []ext.WakePost{{Addressed: true}}}); !got[0].Hold {
		t.Fatal("the host must keep answering with defaults")
	}
}

func TestNotificationsDropWhenTheExtensionStopsReading(t *testing.T) {
	r := startStdio(t, ext.Options{QueueSize: 8}, stdio.Spec{QueueSize: 8})

	// The sdk handles notifications on its read loop, so a stalled
	// presence handler stops it reading stdin; the pipe fills behind it.
	r.h.Presence(ext.PresenceEvent{State: "stall:1500"})

	start := time.Now()
	for i := 0; i < 20000; i++ {
		r.h.Presence(ext.PresenceEvent{State: "working", Conversations: []string{"a-conversation-id-to-pad-the-frame"}})
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("presence blocked the caller for %s", d)
	}
	if s := r.h.Stats()[0]; s.Dropped == 0 {
		t.Fatal("a stalled extension must cost dropped notifications, counted")
	}

	eventually(t, "the extension answers again after its stall", func() bool {
		_, ok := r.h.AuthToken(context.Background(), ext.AuthRequest{})
		return ok
	})
}

func TestAChattyExtensionDoesNotHoldTheCore(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if _, err := r.h.RunVerb(context.Background(), ext.VerbRequest{Verb: "noise", Args: []string{"20000"}}); err != nil {
			t.Errorf("noise: %v", err)
		}
	}()

	for i := 0; i < 20; i++ {
		start := time.Now()
		if _, ok := r.h.AuthToken(context.Background(), ext.AuthRequest{}); !ok {
			t.Fatalf("call %d failed under noise", i)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("call %d took %s under noise", i, d)
		}
	}
	wg.Wait()
}

func TestStderrGoesToTheLogWriter(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})

	verb(t, r.h, "stderr", "hello from stderr")
	eventually(t, "stderr reaches the log writer", func() bool {
		return strings.Contains(r.stderr.String(), "hello from stderr")
	})
}

func TestTheChildGetsNoSecretsByDefault(t *testing.T) {
	t.Setenv("STATEFS_TOKEN", "sekrit")
	r := startStdio(t, ext.Options{}, stdio.Spec{})

	if out := verb(t, r.h, "env", "STATEFS_TOKEN"); out != "\n" {
		t.Fatalf("the child saw %q", out)
	}
	if out := verb(t, r.h, "env", "PATH"); out == "\n" {
		t.Fatal("the child should still get PATH")
	}
}

// Under `env -i` none of the minimal keys is set. An empty minimal
// environment must stay empty: os/exec reads a nil Env as "inherit".
func TestAnEmptyEnvironmentIsNotInherited(t *testing.T) {
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "TZ", "USER", "LOGNAME", "SYSTEMROOT", "TEMP", "TMP"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
	t.Setenv("STATEFS_TOKEN", "sekrit")

	if env := stdio.MinimalEnv(); env == nil || len(env) != 0 {
		t.Fatalf("MinimalEnv under env -i: %#v", env)
	}
	r := startStdio(t, ext.Options{}, stdio.Spec{})
	if out := verb(t, r.h, "env", "STATEFS_TOKEN"); out != "\n" {
		t.Fatalf("the child inherited the environment: STATEFS_TOKEN=%q", out)
	}
}

func TestAManifestWithoutAProtocolIsRefusedOverStdio(t *testing.T) {
	c, err := stdio.Start(stdio.Spec{Name: "echo", Path: echoBin, Env: append(stdio.MinimalEnv(), "PARLEY_EXT_ECHO_PROTOCOL=0")})
	if err != nil {
		t.Fatal(err)
	}

	err = ext.NewHost(ext.Options{}).Register(context.Background(), "echo", c)
	if !errors.Is(err, ext.ErrProtocol) || !strings.Contains(err.Error(), "did not say which protocol it speaks") {
		t.Fatalf("got %v", err)
	}
}

func TestMessagesTooLargeForAFrameFailAloneBothWays(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})
	ctx := context.Background()
	huge := strings.Repeat("x", ext.MaxFrame+512<<10)

	// Host to extension: a 4.5 MB fold batch is refused before writing.
	if res, ok := r.h.Fold(ctx, ext.FoldRequest{Conversation: "c", To: 1, Rows: []ext.FoldRow{{Position: 1, Row: note(echo.KindNote, huge)}}})["echo"]; ok {
		t.Fatalf("an oversized fold must get the null answer, got %+v", res)
	}
	r.h.Presence(ext.PresenceEvent{State: huge})
	eventually(t, "the oversized notification is counted as dropped", func() bool { return r.h.Stats()[0].Dropped == 1 })

	// Extension to host: an answer over the cap fails that call.
	_, err := r.h.RunVerb(ctx, ext.VerbRequest{Verb: "big", Args: []string{strconv.Itoa(ext.MaxFrame + 1)}})
	if !errors.Is(err, ext.ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v", err)
	}

	if s := r.h.Stats()[0]; s.Down {
		t.Fatalf("oversized messages must not end the extension: %+v", s)
	}
	if _, ok := r.h.AuthToken(ctx, ext.AuthRequest{}); !ok {
		t.Fatal("the extension must keep serving")
	}
}

func TestALazyExtensionStartsOnFirstUseAndRefreshesOnARebuild(t *testing.T) {
	cache := &stdio.ManifestCache{Dir: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "parley-ext-echo")
	data, err := os.ReadFile(echoBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	register := func() (*ext.Host, *stdio.Lazy) {
		l := stdio.NewLazy(stdio.Spec{Name: "echo", Path: bin}, cache)
		h := ext.NewHost(ext.Options{Profile: "work"})
		if err := h.Register(context.Background(), "echo", l); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h, l
	}

	_, cold := register()
	if !cold.Started() {
		t.Fatal("a cold cache starts the process at hello")
	}

	h, warm := register()
	if warm.Started() {
		t.Fatal("a warm cache must not start the process")
	}
	if len(h.Verbs()) == 0 {
		t.Fatal("the cached manifest routes verbs")
	}
	if _, ok := h.AuthToken(context.Background(), ext.AuthRequest{}); !ok || !warm.Started() {
		t.Fatal("the first call starts the process and is answered")
	}

	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(bin, later, later); err != nil {
		t.Fatal(err)
	}
	if _, rebuilt := register(); !rebuilt.Started() {
		t.Fatal("a rebuilt binary misses the cache")
	}
}

func TestALazyExtensionThatFailsToStartIsDown(t *testing.T) {
	cache := &stdio.ManifestCache{Dir: t.TempDir()}
	bin := filepath.Join(t.TempDir(), "parley-ext-echo")
	data, err := os.ReadFile(echoBin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := stdio.Spec{Name: "echo", Path: bin}
	warm := ext.NewHost(ext.Options{})
	if err := warm.Register(context.Background(), "echo", stdio.NewLazy(spec, cache)); err != nil {
		t.Fatal(err)
	}
	_ = warm.Close()

	// The cache still names the binary (same path, size and time), but it
	// can no longer run.
	fi, _ := os.Stat(bin)
	if err := os.Chmod(bin, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(bin, fi.ModTime(), fi.ModTime())

	h := ext.NewHost(ext.Options{})
	if err := h.Register(context.Background(), "echo", stdio.NewLazy(spec, cache)); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.AuthToken(context.Background(), ext.AuthRequest{}); ok {
		t.Fatal("want the null answer")
	}
	eventually(t, "the extension is down", func() bool { return h.Stats()[0].Down })
}

func TestTheClientRefusesUndeclaredMethodsWithoutSending(t *testing.T) {
	r := startStdio(t, ext.Options{}, stdio.Spec{})
	ctx := context.Background()

	if _, err := r.client.SearchPeople(ctx, ext.PeopleQuery{Query: "a"}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("people: want ErrUndeclared, got %v", err)
	}
	if _, err := r.client.RunVerb(ctx, ext.VerbRequest{Verb: "nope"}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("verb: want ErrUndeclared, got %v", err)
	}
	if _, err := r.client.CallTool(ctx, ext.ToolCall{Name: "nope"}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("tool: want ErrUndeclared, got %v", err)
	}
	if _, err := r.client.ValidateKind(ctx, ext.KindCheck{Row: note("post.nope", "x")}); !errors.Is(err, ext.ErrUndeclared) {
		t.Errorf("kind: want ErrUndeclared, got %v", err)
	}

	m := verb(t, r.h, "methods")
	for _, never := range []string{ext.MethodPeople, ext.MethodToolCall, ext.MethodKindValidate} {
		if strings.Contains(m, never) {
			t.Errorf("%s reached the extension:\n%s", never, m)
		}
	}
}

func TestCloseLetsTheExtensionExitCleanly(t *testing.T) {
	c, err := stdio.Start(stdio.Spec{Name: "echo", Path: echoBin})
	if err != nil {
		t.Fatal(err)
	}
	h := ext.NewHost(ext.Options{})
	if err := h.Register(context.Background(), "echo", c); err != nil {
		t.Fatal(err)
	}

	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped")
	}
	if c.Err() == nil || c.Err().Error() != "exited" {
		t.Fatalf("want a clean exit, got %v", c.Err())
	}
	if s := h.Stats()[0]; s.Down {
		t.Fatalf("a closed extension is not a crash: %+v", s)
	}
}
