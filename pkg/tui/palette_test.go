package tui

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

func paletteModel(t *testing.T, calls *[]call, failing map[string]string) model {
	t.Helper()
	env := identitiesWorld(t)
	m := model{env: env, setup: fakeSetup(), help1: fakeSetup().Help, width: 110, height: 40, run: fakeRun(calls, failing)}
	m.rows = []plugin.SharedRow{{Name: "platform", Description: "the platform team"}, {Name: "parley development"}}
	return press(t, m, ":")
}

func TestTheCommandSearch(t *testing.T) {
	for _, c := range []struct {
		name  string
		keys  []string
		calls []string
		says  string
	}{
		{"part of a name, enter runs it", []string{"who", "enter"}, []string{"whoami"}, "said by whoami"},
		{"what it does, in words", []string{"who you are", "enter"}, []string{"whoami"}, "said by whoami"},
		{"tab completes the command and the channel", []string{"rea", "tab", "pl", "tab", "enter"}, []string{"read platform"}, "said by read platform"},
		{"a name with a space stays one word", []string{"read", " ", "parley", "tab", "enter"}, []string{"read parley development"}, "said by"},
		{"flags complete from the help", []string{"profile create demo --dir", "tab"}, nil, "profile create demo --directory"},
		{"it says what is missing", []string{"join", " ", "enter"}, nil, "it needs <channel>"},
		{"a careful one asks", []string{"logout", "enter"}, nil, "Run parley logout ?"},
		{"and runs on y", []string{"logout", "enter", "y"}, []string{"logout"}, "said by logout"},
		{"and not on another key", []string{"logout", "enter", "n"}, nil, "nothing was run"},
		{"one for a terminal", []string{"wait", " ", "enter"}, nil, "run this one in a terminal"},
		{"no such command", []string{"zzz", "enter"}, nil, "there is no such command"},
		{"a quote not closed", []string{"read 'x", "enter"}, nil, "a quote is not closed"},
		{"the word parley in front", []string{"parley status", "enter"}, []string{"status"}, "said by status"},
		{"down takes the next one", []string{"profile", "down", "enter"}, []string{"profile show"}, "said by profile show"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var calls []call
			m := press(t, paletteModel(t, &calls, nil), c.keys...)
			if got := lines(calls); !slices.Equal(got, c.calls) || !strings.Contains(visible(m.View()), c.says) {
				t.Errorf("ran %q, want %q and %q:\n%s", got, c.calls, c.says, visible(m.View()))
			}
		})
	}
}

func TestAFailedCommandSaysSo(t *testing.T) {
	var calls []call
	m := press(t, paletteModel(t, &calls, map[string]string{"whoami": "not signed in"}), "whoami", "enter")
	if view := visible(m.View()); !strings.Contains(view, "not signed in") || !strings.Contains(view, "it did not work") {
		t.Fatal(view)
	}

	if m = press(t, m, "esc", "esc"); m.pal != nil {
		t.Error("esc did not close the search")
	}
}

// An empty search leaves the rare commands out; Galactic mode has them, with
// the help of the one under the cursor. Typing finds them in both.
func TestTheSearchInGalacticMode(t *testing.T) {
	m := paletteModel(t, &[]call{}, nil)
	has := func(m model, name string) bool {
		return slices.ContainsFunc(m.suggest(m.pal.input.Value()), func(s suggestion) bool { return s.fill == name })
	}

	if has(m, "delegate allow") || !has(press(t, m, "deleg"), "delegate allow") {
		t.Error("plain: the rare ones show only when searched")
	}

	if m = press(t, m, "ctrl+g"); !has(m, "delegate allow") || !strings.Contains(visible(m.View()), "help of it") {
		t.Errorf("Galactic:\n%s", visible(m.View()))
	}
}

// A child does not see the --profile this TUI was started with.
func TestCommandsKeepTheProfileOfAFlag(t *testing.T) {
	m := model{env: identitiesWorld(t)}
	if got := m.asProfile([]string{"whoami"}); !slices.Equal(got, []string{"whoami"}) {
		t.Errorf("chosen by the environment: %q", got)
	}

	m.env.Profile.Source = "--profile"
	if got := m.asProfile([]string{"whoami"}); !slices.Equal(got, []string{"--profile", "kind", "whoami"}) {
		t.Errorf("chosen by a flag: %q", got)
	}
}

// The real runner: what a command says comes back with no escape codes, and
// a command with the terminal waits for enter.
func TestTheRealRunner(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	got := runCaptured(sh, "x", []string{"-c", `printf '\033[31mred\033[0m\007 %s' "$V"; exit 3`}, []string{"V=val"})().(ranMsg)
	if got.out != "red val" || got.err == nil || got.id != "x" {
		t.Errorf("%+v", got)
	}

	var said strings.Builder
	h := held{Cmd: exec.Command(sh, "-c", "echo hello")}
	h.SetStdin(strings.NewReader("ab\nleft"))
	h.SetStdout(&said)
	h.SetStderr(os.Stderr)
	h.Cmd.Stdin = nil
	h.SetStdin(strings.NewReader("\n"))
	if err := h.Run(); err != nil || !strings.Contains(said.String(), "hello\n") || !strings.Contains(said.String(), "Press enter") {
		t.Errorf("%v %q", err, said.String())
	}
}

// Every screen fits: no line is wider than the terminal.
func TestNoLineIsTooWide(t *testing.T) {
	for _, width := range []int{60, 80, 120} {
		env := identitiesWorld(t)
		m := model{env: env, setup: fakeSetup(), help1: fakeSetup().Help, width: width, height: 24, galactic: true, ids: identityRows(env, env)}
		open := press(t, m, ":")
		for name, v := range map[string]string{"search": open.View(), "questions": m.newProfile(true).View()} {
			for _, l := range strings.Split(visible(v), "\n") {
				if n := len([]rune(l)); n > width {
					t.Errorf("%s at %d: %d columns: %q", name, width, n, l)
				}
			}
		}
	}
}
