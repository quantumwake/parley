package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// inProject is agentWorld in a directory of its own, with a machine default
// that must not change.
func inProject(t *testing.T) (plugin.Env, *agentDirectory, string) {
	t.Helper()
	env, d := agentWorld(t)
	t.Setenv("PARLEY_PROFILE", "")
	terminal := plugin.ThisTerminal
	plugin.ThisTerminal = func() (string, bool) { return "", false }
	t.Cleanup(func() { plugin.ThisTerminal = terminal })
	plugin.SetProfileFlag("sso")
	if err := profile.UseDefault("sso"); err != nil {
		t.Fatal(err)
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)
	t.Cleanup(func() {
		if b, _ := os.ReadFile(profile.DefaultPinPath()); strings.TrimSpace(string(b)) != "sso" {
			t.Errorf("the machine default is %q now", b)
		}
	})
	return env, d, dir
}

func create(t *testing.T, env plugin.Env, args ...string) (said string, err error) {
	t.Helper()
	plugin.SetProfileFlag("sso")
	var out bytes.Buffer
	said = captureStdout(t, func() { err = agentCreate(context.Background(), env, args, nil, &out) })
	return said + out.String(), err
}

// chosen is the profile that a session in dir acts with.
func chosenIn(t *testing.T, session, dir string) string {
	t.Helper()
	s, err := profile.Select(profile.Inputs{Session: session, Terminal: []string{session}, CWD: dir})
	if err != nil {
		t.Fatal(err)
	}

	return s.Name
}

func TestAgentForOneProject(t *testing.T) {
	env, d, dir := inProject(t)
	said, err := create(t, env, "bot", "--project")
	if err != nil {
		t.Fatal(err)
	}

	if chosenIn(t, "any", dir) != "bot" || chosenIn(t, "any", t.TempDir()) != "sso" {
		t.Error("the agent is not used in the project only")
	}

	if _, ends := d.minted[0]["ephemeral_seconds"]; ends || !strings.Contains(said, "The machine default is as it was") {
		t.Errorf("asked for %v\n%s", d.minted[0], said)
	}

	// The project has the agent now, and the person makes another one there.
	plugin.SetProfileFlag("")
	_, err = createWith(t, plugin.EnvFromProcess(), "second")
	if err == nil || !strings.Contains(err.Error(), "parley --profile sso agent create") {
		t.Errorf("as the agent: %v", err)
	}
}

func createWith(t *testing.T, env plugin.Env, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := agentCreate(context.Background(), env, args, nil, &out)
	return out.String(), err
}

// Two sessions in one project act as two agents, and a third one as before.
func TestAgentForOneSession(t *testing.T) {
	env, d, dir := inProject(t)
	if _, err := create(t, env, "red", "--session", "--session-id", "s-1"); err != nil {
		t.Fatal(err)
	}

	said, err := create(t, env, "blue", "--session-id=s-2")
	if err != nil {
		t.Fatal(err)
	}

	if a, b, c := chosenIn(t, "s-1", dir), chosenIn(t, "s-2", dir), chosenIn(t, "s-3", dir); a != "red" || b != "blue" || c != "sso" {
		t.Errorf("the sessions act as %s, %s and %s", a, b, c)
	}

	if d.minted[0]["ephemeral_seconds"] != 604800.0 || !strings.Contains(said, "for 7 days") {
		t.Errorf("asked for %v\n%s", d.minted[0], said)
	}
}

func TestAgentPlaceIsCheckedFirst(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"default and project":  {[]string{"bot", "--use", "--project"}, "give one of"},
		"default and session":  {[]string{"bot", "--use", "--session-id", "s"}, "give one of"},
		"project and session":  {[]string{"bot", "--project", "--session"}, "give one of"},
		"no session":           {[]string{"bot", "--session"}, "Say which agent session"},
		"a path for a session": {[]string{"bot", "--session-id", "../x"}, "not a session id"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d, _ := inProject(t)
			for what, run := range map[string]func() error{
				"create": func() error { _, err := createWith(t, env, c.args...); return err },
				"attach": func() error { _, err := attach(t, env, nil, c.args...); return err },
			} {
				if err := run(); err == nil || !strings.Contains(err.Error(), "agent "+what+": ") || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s: got %v, want %q", what, err, c.want)
				}
			}

			if len(d.minted) != 0 || len(d.keyFor) != 0 {
				t.Error("it asked the directory")
			}
		})
	}
}

// An agent session is refused, and the refusal holds the whole command for
// the person's own terminal.
func TestAnAgentSessionGetsTheCommandForThePerson(t *testing.T) {
	env, d, dir := inProject(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-9")
	for args, want := range map[string]string{
		"bot --session":                  "cd " + plugin.ShellQuote(dir) + " && parley --profile sso agent create bot --session s-9",
		"bot --project":                  "agent create bot --project",
		"bot --session s-8":              "agent create bot '--session=s-8'",
		"bot --session --session-id=s-8": "agent create bot --session '--session-id=s-8'",
	} {
		_, err := createWith(t, env, strings.Fields(args)...)
		if !errors.Is(err, plugin.ErrActAsRefused) || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v", args, err)
		}
	}

	if len(d.minted) != 0 {
		t.Error("an agent session made an agent")
	}
}

// Whatever step fails, no seat, no profile and no pin stays.
func TestAgentPlaceStoppedAtEachStep(t *testing.T) {
	realEnroll := enrollAgent
	for name, c := range map[string]struct {
		args []string
		harm func(t *testing.T, d *agentDirectory, dir string, stop func())
	}{
		"the profile cannot be made": {[]string{"bot", "--project"}, func(t *testing.T, _ *agentDirectory, _ string, _ func()) {
			readOnly(t, filepath.Join(profile.Home(), "profiles"))
		}},
		"the invitation is dead": {[]string{"bot", "--project"}, func(_ *testing.T, d *agentDirectory, _ string, _ func()) { d.dead = true }},
		"the answer is lost":     {[]string{"bot", "--project"}, func(_ *testing.T, d *agentDirectory, _ string, _ func()) { d.lost = true }},
		"the key does not work":  {[]string{"bot", "--session-id", "s-1"}, func(_ *testing.T, d *agentDirectory, _ string, _ func()) { d.revokedKeys = true }},
		"stopped after the key": {[]string{"bot", "--project"}, func(t *testing.T, _ *agentDirectory, _ string, stop func()) {
			enrollAgent = func(ctx context.Context, prof string, caps []string, token string) (string, error) {
				defer stop()
				return realEnroll(ctx, prof, caps, token)
			}
		}},
		"the project cannot be written": {[]string{"bot", "--project"}, func(t *testing.T, _ *agentDirectory, dir string, _ func()) { readOnly(t, dir) }},
		"the session cannot be written": {[]string{"bot", "--session-id", "s-1"}, func(t *testing.T, _ *agentDirectory, _ string, _ func()) {
			if err := os.WriteFile(filepath.Join(profile.Home(), "sessions"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { enrollAgent = realEnroll })
			env, d, dir := inProject(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			c.harm(t, d, dir, stop)
			var err error
			captureStdout(t, func() { err = agentCreate(ctx, env, c.args, nil, io.Discard) })
			if err == nil {
				t.Fatal("it did not fail")
			}

			for _, s := range d.seats {
				if !slices.Contains(d.ended, "members/"+s["username"].(string)) {
					t.Errorf("the seat %v stays: %v", s["username"], err)
				}
			}

			if !slices.Contains(d.ended, "invitations/inv-1") || !slices.Equal(profile.List(), []string{"sso"}) || chosenIn(t, "", dir) != "sso" {
				t.Errorf("ended %v, profiles %v, the project acts as %s", d.ended, profile.List(), chosenIn(t, "", dir))
			}

			if _, serr := os.Stat(profile.SessionPinPath("s-1")); serr == nil {
				t.Error("the session is pinned")
			}
		})
	}
}

func readOnly(t *testing.T, dir string) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
}

// The sign-in comes first when there is none that works, and never when the
// command is refused for another reason.
func TestAgentCommandsSignInFirst(t *testing.T) {
	old := signIn
	t.Cleanup(func() { signIn = old })
	for name, run := range map[string]func(env plugin.Env) error{
		"create": func(env plugin.Env) error { _, err := create(t, env, "bot", "--project"); return err },
		"attach": func(env plugin.Env) error { _, err := attach(t, env, nil, "bot-1", "--project"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			env, d, dir := inProject(t)
			d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9")}
			d.keys = []map[string]any{key("key-1", "read")}
			store := filepath.Join(profile.PathsFor("sso").Root, "tokens", "oidc.json")
			tokens, err := os.ReadFile(store)
			if err != nil {
				t.Fatal(err)
			}

			if err := os.Remove(store); err != nil {
				t.Fatal(err)
			}

			asked := 0
			signIn = func(context.Context, plugin.Env, *prompt, io.Writer) error {
				asked++
				return errors.New("closed the browser")
			}
			if err := run(env); err == nil || !strings.Contains(err.Error(), "closed the browser") || len(d.minted)+len(d.keyFor) != 0 {
				t.Errorf("a sign-in that fails: %v", err)
			}

			signIn = func(context.Context, plugin.Env, *prompt, io.Writer) error {
				asked++
				return os.WriteFile(store, tokens, 0o600)
			}
			if err := run(env); err != nil || asked != 2 {
				t.Errorf("%v, %d sign-ins", err, asked)
			}

			if got := chosenIn(t, "", dir); !strings.HasPrefix(got, "bot") {
				t.Errorf("the project acts as %s", got)
			}

			t.Setenv("CLAUDECODE", "1")
			if err := os.Remove(store); err != nil {
				t.Fatal(err)
			}

			if err := run(env); err == nil || asked != 2 {
				t.Errorf("an agent session: %v, %d sign-ins", err, asked)
			}
		})
	}
}

// Attach takes back only the key that it made.
func TestAgentAttachUndoesItsOwnKey(t *testing.T) {
	env, d, dir := inProject(t)
	d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9")}
	d.keys = []map[string]any{key("key-1", "read"), key("key-2", "read")}
	readOnly(t, dir)
	_, err := attach(t, env, nil, "bot-1", "--project")
	if err == nil || !strings.Contains(err.Error(), "The new key is ended") || !slices.Equal(d.ended, []string{"authenticators/new-3?username=bot-1"}) {
		t.Errorf("%v; ended %v", err, d.ended)
	}

	if !slices.Equal(profile.List(), []string{"sso"}) || chosenIn(t, "", dir) != "sso" {
		t.Errorf("profiles %v", profile.List())
	}
}
