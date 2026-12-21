package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
)

// guideWorld is a machine with no parley on it, and actions that write down
// what they were asked to do. Create makes the real profile file for a key
// and only notes a login's (a login asks the directory for its provider).
func guideWorld(t *testing.T) (do setupActions, did *[]string) {
	t.Helper()
	isolatedProfiles(t)
	t.Cleanup(func() { plugin.SetProfileFlag("") })
	old := hasTerminal
	hasTerminal = func() bool { return true }
	t.Cleanup(func() { hasTerminal = old })
	did = &[]string{}
	note := func(s string) { *did = append(*did, s) }
	return setupActions{
		Hosts: func(context.Context) error {
			note("hosts, parley " + scope.Machine().Word())
			return nil
		},
		Create: func(args []string) error { note("create " + strings.Join(args, " ")); return nil },
		Login:  func(context.Context, *prompt) error { note("login"); return nil },
		Enroll: func(_ context.Context, url string) error { note("enroll " + url); return nil },
		Seat: func(ctx context.Context, _ *prompt, name string, first *setupFirst) error {
			note("seat " + name + ": " + strings.Join(first.lines, "; "))
			return first.do(ctx)
		},
	}, did
}

func runGuide(t *testing.T, do setupActions, typed string) (out, asked string, err error) {
	t.Helper()
	p := answers(typed)
	var w bytes.Buffer
	err = guidedSetup(context.Background(), p, do, &w)
	return w.String(), p.out.(*bytes.Buffer).String(), err
}

func TestGuidedSetup(t *testing.T) {
	const mine, hooks = "https://directory.example.com", "add its hooks and skill to each agent CLI it finds"
	for _, c := range []struct {
		name, typed string
		did         []string
		on          bool
		next        string
	}{
		{"every default: statefs.io, a login, all sessions", "\n\n\n",
			[]string{"create statefs-io --directory " + defaultDirectory + " --auth oidc", "login", "seat statefs-io: be on for all sessions on this machine; " + hooks, "hosts, parley on"}, true, "parley whoami"},
		{"statefs.ai cannot be chosen, and is asked again", "3\n2\n" + mine + "\n1\n1\n",
			[]string{"create directory-example-com --directory " + mine + " --auth oidc", "login", "seat directory-example-com: be on for all sessions on this machine; " + hooks, "hosts, parley on"}, true, "parley whoami"},
		{"a key at my own statefs, projects only", "2\nnot a url\n" + mine + "\n2\n" + mine + "/enroll#en_abc\n2\n",
			[]string{"seat directory-example-com-key: be off, except in projects you turn on; " + hooks + "; enroll a key at " + mine, "hosts, parley off", "create directory-example-com-key --directory " + mine + " --auth keypair", "enroll " + mine + "/enroll#en_abc"}, false, "parley enable --project"},
		{"no sign-in now, sessions only", "1\n3\n3\n1\n",
			[]string{"hosts, parley off"}, false, "parley scope on --session"},
		{"the last answer is no", "1\n3\n2\n2\n", nil, true, "nothing changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			do, did := guideWorld(t)
			out, asked, err := runGuide(t, do, c.typed)
			if err != nil {
				t.Fatalf("%v\n%s", err, asked)
			}

			if got, want := strings.Join(*did, "\n"), strings.Join(c.did, "\n"); got != want {
				t.Errorf("did:\n%s\nwant:\n%s", got, want)
			}

			if scope.Machine().On != c.on {
				t.Errorf("parley is %s for the machine", scope.Machine().Word())
			}

			if !strings.Contains(out, c.next) {
				t.Errorf("the end does not say %q:\n%s", c.next, out)
			}

			if !strings.Contains(asked, "statefs.ai (not available yet)") {
				t.Errorf("statefs.ai is not shown as not available:\n%s", asked)
			}
		})
	}
}

// Nothing changes when the person goes away, or never gives a usable
// answer. A closed input is not "the default".
func TestGuidedSetupWithoutAnAnswerChangesNothing(t *testing.T) {
	for name, typed := range map[string]string{
		"no answer at all":             "",
		"gone before the yes":          "1\n3\n2\n",
		"three wrong answers":          "9\nx\n0\n",
		"three times statefs.ai":       "3\n3\n3\n",
		"a link for another directory": "1\n2\n" + strings.Repeat("https://other.example.com/enroll#en_secret\n", 3),
	} {
		t.Run(name, func(t *testing.T) {
			do, did := guideWorld(t)
			_, asked, err := runGuide(t, do, typed)
			if !errors.Is(err, errNoAnswer) {
				t.Fatalf("err = %v", err)
			}

			if len(*did) != 0 || !scope.Machine().On {
				t.Errorf("it changed something: %v, parley %s", *did, scope.Machine().Word())
			}

			if strings.Contains(asked, "en_secret") {
				t.Errorf("the enrollment token was printed:\n%s", asked)
			}
		})
	}
}

// The URL of statefs.ai is refused with the words of the list. A host that
// only looks like it is somebody else's.
func TestCheckDirectoryRefusesStatefsAI(t *testing.T) {
	for _, s := range []string{"https://statefs.ai", "https://app.statefs.ai/", "http://directory.STATEFS.ai:8443/x", "https://statefs.ai."} {
		if err := checkDirectory(s); err == nil || err.Error() != "statefs.ai is not available yet." {
			t.Errorf("%s: %v", s, err)
		}
	}

	for _, s := range []string{defaultDirectory, "https://notstatefs.ai", "https://statefs.ai.example.com"} {
		if err := checkDirectory(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}

	do, did := guideWorld(t)
	_, asked, err := runGuide(t, do, "2\n"+strings.Repeat("https://app.statefs.ai\n", 3))
	if !errors.Is(err, errNoAnswer) || len(*did) != 0 || !strings.Contains(asked, "statefs.ai is not available yet.") {
		t.Fatalf("err = %v, did %v, asked:\n%s", err, *did, asked)
	}
}

func TestGuidedSetupNeedsATerminal(t *testing.T) {
	do, did := guideWorld(t)
	err := guidedSetup(context.Background(), nil, do, &bytes.Buffer{})
	if !errors.Is(err, errSetupNeedsTerminal) || len(*did) != 0 {
		t.Fatalf("err = %v, did %v", err, *did)
	}

	// An agent that has one must not answer for the person.
	t.Setenv("CLAUDECODE", "1")
	_, asked, err := runGuide(t, do, "\n\n\n\n\n")
	if !errors.Is(err, plugin.ErrActAsRefused) || len(*did) != 0 || asked != "" || !scope.Machine().On {
		t.Fatalf("in an agent session: %v, did %v, asked %q", err, *did, asked)
	}
}

// A machine that is set up already is asked first, and keeping its profile
// signs in nowhere.
func TestGuidedSetupKeepsTheProfileInUse(t *testing.T) {
	do, did := guideWorld(t)
	if err := profileCreate([]string{"work", "--directory", "http://127.0.0.1:1", "--auth", "keypair", "--use"}); err != nil {
		t.Fatal(err)
	}

	_, asked, err := runGuide(t, do, "1\n2\n1\n")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(asked, "already uses the profile work") || strings.Contains(asked, "Which statefs") {
		t.Errorf("asked:\n%s", asked)
	}

	if len(*did) != 1 || (*did)[0] != "hosts, parley off" {
		t.Errorf("did %v", *did)
	}
}

// A sign-in that fails says so, and nothing is set up.
func TestGuidedSetupSaysWhenTheSignInFails(t *testing.T) {
	do, did := guideWorld(t)
	failed := errors.New("the code expired")
	do.Login = func(context.Context, *prompt) error { return failed }
	out, _, err := runGuide(t, do, "\n\n\n")
	if !errors.Is(err, failed) || !strings.Contains(err.Error(), "not signed in") || out != "" || slices.ContainsFunc(*did, func(s string) bool { return strings.HasPrefix(s, "hosts") }) {
		t.Fatalf("err = %v, out = %q, did %v", err, out, *did)
	}
}

// The name is free, or this machine's profile for the same directory and
// the same way to sign in. Another profile is never taken over.
func TestProfileFor(t *testing.T) {
	isolatedProfiles(t)
	const dir = "http://directory.example.com"
	if name, exists := profileFor(dir, profile.AuthKeypair); name != "directory-example-com-key" || exists {
		t.Fatalf("a new machine: %s, %v", name, exists)
	}

	if err := profileCreate([]string{"directory-example-com-key", "--directory", "http://other.example.com", "--auth", "keypair"}); err != nil {
		t.Fatal(err)
	}

	if name, exists := profileFor(dir, profile.AuthKeypair); name != "directory-example-com-key-2" || exists {
		t.Fatalf("the name is another directory's: %s, %v", name, exists)
	}

	if err := profileCreate([]string{"directory-example-com-key-2", "--directory", dir + "/", "--auth", "keypair"}); err != nil {
		t.Fatal(err)
	}

	if name, exists := profileFor(dir, profile.AuthKeypair); name != "directory-example-com-key-2" || !exists {
		t.Fatalf("this machine has it already: %s, %v", name, exists)
	}

	broken := profile.PathsFor("directory-example-com").Config
	if err := os.MkdirAll(filepath.Dir(broken), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(broken, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	if name, exists := profileFor(dir, profile.AuthOIDC); name != "directory-example-com-2" || exists {
		t.Fatalf("a profile that cannot be read is left alone: %s, %v", name, exists)
	}
}

// `parley scope on --session` in an agent session, from a machine that is off.
func TestScopeSessionCommand(t *testing.T) {
	scopeWorld(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-1")
	if _, err := scope.SetMachine(false); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		return stdoutOf(t, func() error { return cmdScope(args, os.Stdout) })
	}
	if out := run("on", "--session"); !strings.Contains(out, "parley is on for this session from now on") || !strings.Contains(out, "session rule") {
		t.Fatalf("on --session:\n%s", out)
	}

	if out := run(); !strings.Contains(out, "parley: on") || !strings.Contains(out, "machine default: off") {
		t.Fatalf("scope in the session:\n%s", out)
	}

	if out := run("on", "--session"); !strings.Contains(out, "no change") {
		t.Fatalf("on twice:\n%s", out)
	}

	// The status line obeys the session's rule too: something, then nothing.
	plugin.ScopeAt = scope.For
	t.Cleanup(func() { plugin.ScopeAt = alwaysOn })
	line := func() string { return stdoutOf(t, func() error { return cmdStatusLine(nil) }) }
	if line() == "" {
		t.Fatal("no status line where the session turned parley on")
	}

	if out := run("clear", "--session"); !strings.Contains(out, "parley is off for this session") {
		t.Fatalf("clear --session:\n%s", out)
	}

	if got := line(); got != "" {
		t.Fatalf("a status line where parley is off: %q", got)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if err := cmdScope([]string{"on", "--session"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no agent session") {
		t.Fatalf("outside an agent session: %v", err)
	}

	for _, bad := range [][]string{{"--session"}, {"on", "--session", "--project"}} {
		if _, _, err := scopeArgs(bad); err == nil {
			t.Errorf("scope %v: no error", bad)
		}
	}
}

// With no directory to compare with, the URL says where the secret goes.
func TestCheckEnrollURL(t *testing.T) {
	const d = "https://directory.example.com"
	for _, c := range []struct {
		url, directory string
		ok             bool
	}{
		{d + "/enroll#en_x", d, true},
		{"en_x", d, true},
		{"https://other.example.com/enroll#en_x", d, false},
		{d + "/enroll#en_x", "", true},
		{"http://127.0.0.1:30080/enroll#en_x", "", true},
		{"http://localhost:30080/enroll#en_x", "", true},
		{"https://statefs.ai/enroll#en_x", "", false},
		{"http://198.51.100.7:8080/enroll#en_x", "", false},
		{"http://localhost.example.com/enroll#en_x", "", false},
		{"en_x", "", false},
	} {
		err := checkEnrollURL(c.url, c.directory)
		if (err == nil) != c.ok {
			t.Errorf("%s for %q: %v", c.url, c.directory, err)
		}

		if err != nil && strings.Contains(err.Error(), "en_x") {
			t.Errorf("the answer repeats the secret: %v", err)
		}
	}
}

// ctrl+c ends a question at once.
func TestCtrlCEndsAQuestion(t *testing.T) {
	self, err := os.FindProcess(os.Getpid())
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("no signal to send")
	}

	keep := make(chan os.Signal, 1) // so the test process itself lives
	signal.Notify(keep, os.Interrupt)
	defer signal.Stop(keep)
	for name, question := range map[string]func(p *prompt) error{
		"ask":    func(p *prompt) error { _, err := p.ask("? ", func(string) error { return nil }); return err },
		"choose": func(p *prompt) error { _, err := p.choose("?", []choice{{Label: "a"}, {Label: "b"}}); return err },
	} {
		r, w := io.Pipe()
		defer w.Close()
		p := &prompt{in: bufio.NewReader(r), out: &bytes.Buffer{}, terminal: true}
		done := make(chan error, 1)
		go func() { done <- question(p) }()
		time.Sleep(200 * time.Millisecond)
		if err := self.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}

		select {
		case err := <-done:
			if !errors.Is(err, errInterrupted) {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the question stayed", name)
		}
	}
}

// parley setup has one summary and one yes, for the machine and for the agent.
func TestGuidedSetupHasOneYes(t *testing.T) {
	for name, c := range map[string]struct {
		typed, chosen string
		did           int
	}{
		"yes": {"1\nbot\n1\n1\n", "bot", 1},
		"no":  {"1\nbot\n1\n2\n", "sso", 0},
	} {
		t.Run(name, func(t *testing.T) {
			env, d, shop := inShop(t)
			did := 0
			said, err := guide(t, seatGuide{env: env, setup: &setupFirst{lines: []string{"be on"}, do: func(context.Context) error {
				did++
				if len(d.seats) != 0 {
					t.Error("the agent came first")
				}

				return nil
			}}}, c.typed)
			if (c.did == 0) != errors.Is(err, errSaidNo) || (c.did == 1 && err != nil) || did != c.did || chosenIn(t, "", shop) != c.chosen {
				t.Errorf("%v, did %d, acts as %s\n%s", err, did, chosenIn(t, "", shop), said)
			}

			has(t, said, "parley will:\n  - be on\n  - make the agent bot")
			if strings.Count(said, "Go ahead?") != 1 || strings.Contains(said, "Restart") {
				t.Errorf("it says:\n%s", said)
			}
		})
	}

	// A place that has its agent keeps it, and the machine is still set up.
	env, _, _ := inShop(t)
	if _, err := create(t, env, "red", "--project"); err != nil {
		t.Fatal(err)
	}

	did := false
	said, err := guide(t, seatGuide{env: env, setup: &setupFirst{lines: []string{"be on"}, do: func(context.Context) error { did = true; return nil }}}, "1\n")
	if err != nil || !did || strings.Contains(said, "Who acts") {
		t.Errorf("%v, did %v\n%s", err, did, said)
	}
}
