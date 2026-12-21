package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// The list holds the sessions of every profile whose agent still runs.
func TestRunningSessions(t *testing.T) {
	alive, other, gone := os.Getpid(), os.Getppid(), 1<<30
	fakeProcs(t, map[int]fakeProc{alive: {ppid: 1, start: "s", comm: "/usr/local/bin/claude"}, other: {ppid: 1, start: "s", comm: "grok"}})
	one, two := t.TempDir(), t.TempDir()
	old := carrySources
	carrySources = func(Env) []carrySource { return []carrySource{{Data: one}, {Data: two}} }
	t.Cleanup(func() { carrySources = old })
	prev := hookOwnerPID
	t.Cleanup(func() { hookOwnerPID = prev })
	at := time.Now().Truncate(time.Millisecond)
	see := func(data, session, dir string, pid int, ago time.Duration) {
		hookOwnerPID = func() int { return pid }
		hookPresence(Env{DataDir: data, Session: session}, "idle", dir, at.Add(-ago))
	}
	see(one, "s-old", "/work/a", other, time.Hour)
	see(one, "s-cleared", "/work/b", alive, time.Hour)
	see(one, "s-new", "/work/b", alive, 0)
	see(one, "s-gone", "/work/c", gone, 0)
	see(two, "s-old", "/work/d", other, time.Minute) // it moved to another profile
	see(one, "s-new", "", alive, 0)                  // a hook with no directory keeps it

	got := RunningSessions()
	if len(got) != 2 || got[0].ID != "s-new" || got[1].ID != "s-old" || got[0].Dir != "/work/b" || got[1].Dir != "/work/d" ||
		got[0].Program != "Claude Code" || got[1].Program != "Grok" || !got[0].At.Equal(at) {
		t.Errorf("got %+v", got)
	}

	// The process number belongs to a program that is no agent now.
	fakeProcs(t, map[int]fakeProc{alive: {ppid: 1, start: "s", comm: "/usr/sbin/cron"}})
	if got := RunningSessions(); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestProgramOf(t *testing.T) {
	for comm, want := range map[string]string{"claude": "Claude Code", "/x/cursor-agent": "Cursor", "-codex": "Codex", "grok": "Grok", "other": "other"} {
		if got := programOf(comm); got != want {
			t.Errorf("%s: %s", comm, got)
		}
	}
}

// A session whose seat has ended hears that, and not the key's error. Another
// profile, and a directory that is only away, say what they always said.
func TestSessionSeatEnded(t *testing.T) {
	status := http.StatusUnauthorized
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, `{"error":"invalid credentials"}`, status) }))
	t.Cleanup(dir.Close)
	t.Setenv("PARLEY_HOME", t.TempDir())
	if err := profile.Create(profile.File{Version: profile.Version, Name: "bot", Directory: dir.URL, Network: profile.Network{Scope: "loopback"}, Auth: profile.Auth{Kind: profile.AuthKeypair}}); err != nil {
		t.Fatal(err)
	}

	SetProfileFlag("bot")
	t.Cleanup(func() { SetProfileFlag("") })
	env := EnvFromProcess()
	f, _ := identityfile.Generate("bot-1")
	f.Directory = dir.URL
	if err := os.MkdirAll(filepath.Dir(env.IdentityPath), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := identityfile.Write(env.IdentityPath, f); err != nil {
		t.Fatal(err)
	}

	refused := errors.New(`token exchange: HTTP 401: {"error":"invalid credentials"}`)
	if SessionSeatEnded(env, refused) || sessionSeatNotice(context.Background(), env) != "" {
		t.Error("a profile that is not for one session")
	}

	if err := MarkSessionSeat("bot"); err != nil {
		t.Fatal(err)
	}

	if !SessionSeatEnded(env, refused) || SessionSeatEnded(env, nil) || SessionSeatEnded(env, errors.New("connection refused")) {
		t.Error("a marked profile")
	}

	if got := sessionStart(context.Background(), env, true); !strings.Contains(got, "the agent of this session has ended") || !strings.Contains(got, "`parley login`") || strings.Contains(got, "invalid credentials") {
		t.Errorf("the session's start says %q", got)
	}

	status = http.StatusBadGateway
	if got := sessionSeatNotice(context.Background(), env); got != "" {
		t.Errorf("a directory that is away: %q", got)
	}
}

// An agent that names its session, started in a terminal with a choice.
func TestTheTerminalsProfileCounts(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	t.Setenv("PARLEY_PROFILE", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-1")
	t.Chdir(t.TempDir())
	old := startedIn
	startedIn = func() []string { return []string{"shell", "tab-1"} }
	t.Cleanup(func() { startedIn = old })
	SetProfileFlag("")
	for _, name := range []string{"bot", "mine"} {
		if err := profile.Create(profile.File{Version: profile.Version, Name: name, Directory: "http://127.0.0.1:1", Network: profile.Network{Scope: "loopback"}, Auth: profile.Auth{Kind: profile.AuthKeypair}}); err != nil {
			t.Fatal(err)
		}
	}

	if err := errors.Join(profile.UseDefault("mine"), profile.PinTerminal("tab-1", "bot")); err != nil {
		t.Fatal(err)
	}

	here, err := ProfileHere()
	if p := CurrentProfile(); p.Name != "bot" || p.Source != profile.SourceTerminal || here.Name != "bot" || err != nil {
		t.Errorf("it acts as %s (%s); here %s, %v", p.Name, p.Source, here.Name, err)
	}

	startedIn = func() []string { return []string{"shell", "tab-2"} }
	if p := CurrentProfile(); p.Name != "mine" {
		t.Errorf("another tab acts as %s", p.Name)
	}
}
