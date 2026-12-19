package tui

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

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
		{"enter completes part of a name, and runs nothing", []string{"who", "enter"}, nil, "enter again runs it"},
		{"enter again runs it", []string{"who", "enter", "enter"}, []string{"whoami"}, "said by whoami"},
		{"what it does, in words", []string{"who you are", "enter", "enter"}, []string{"whoami"}, "said by whoami"},
		{"tab completes the command and the channel", []string{"rea", "tab", "pl", "tab", "enter"}, []string{"read platform"}, "said by read platform"},
		{"a name with a space stays one word", []string{"read", " ", "parley", "tab", "enter"}, []string{"read parley development"}, "said by"},
		{"enter on an empty search runs nothing", []string{"enter"}, nil, "enter again runs it"},
		{"off is not scope off", []string{"off", "enter"}, nil, "enter again runs it"},
		{"a change of the machine asks", []string{"scope off", "enter"}, nil, "Run parley scope off ?"},
		{"and so does setup auto", []string{"setup auto", "enter"}, nil, "Run parley setup auto ?"},
		{"an open quote still completes", []string{"read \"parley", "tab", "enter"}, []string{"read parley development"}, "said by"},
		{"flags complete from the help", []string{"profile create demo --dir", "tab"}, nil, "profile create demo --directory"},
		{"it says what is missing", []string{"join", " ", "enter"}, nil, "it needs <channel>"},
		{"a careful one asks", []string{"logout", "enter"}, nil, "Run parley logout ?"},
		{"and runs on y", []string{"logout", "enter", "y"}, []string{"logout"}, "said by logout"},
		{"and not on another key", []string{"logout", "enter", "n"}, nil, "nothing was run"},
		{"one for a terminal", []string{"wait", " ", "enter"}, nil, "run this one in a terminal"},
		{"no such command", []string{"zzz", "enter"}, nil, "there is no such command"},
		{"a quote not closed", []string{"read 'x", "enter"}, nil, "a quote is not closed"},
		{"the word parley in front", []string{"parley status", "enter"}, []string{"status"}, "said by status"},
		{"down takes the next one", []string{"profile", "down", "enter", "enter"}, []string{"profile show"}, "said by profile show"},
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

	if has(m, "delegate list") || !has(press(t, m, "deleg"), "delegate list") {
		t.Error("plain: the rare ones show only when searched")
	}

	if m = press(t, m, "ctrl+g"); !has(m, "delegate list") || !strings.Contains(visible(m.View()), "help of it") {
		t.Errorf("Galactic:\n%s", visible(m.View()))
	}
}

// A channel's name comes from another person. Completed, it is one word,
// whatever is in it: never a flag, never a second channel.
func TestACompletedNameIsOneWord(t *testing.T) {
	for _, name := range []string{`general" --yes "`, `x" --text "approved`, `dev's`, `a\" --yes \"b`, `back\`, `two  spaces`, `"`, "plain"} {
		words, err := splitLine("read " + quoted(name) + " ")
		if err != nil || !slices.Equal(words, []string{"read", name}) {
			t.Errorf("%q came back as %q, %v", name, words, err)
		}

		var calls []call
		m := paletteModel(t, &calls, nil)
		m.rows = []plugin.SharedRow{{Name: name}}
		m = press(t, m, "read ", "tab", "enter")
		if len(calls) != 1 || !slices.Equal(calls[0].args, []string{"--profile", "kind", "read", name}) {
			t.Errorf("%q ran %+v", name, calls)
		}
	}

	m := paletteModel(t, &[]call{}, nil)
	m.rows = []plugin.SharedRow{{Name: "-rf"}}
	if got := m.suggest("read "); slices.ContainsFunc(got, func(s suggestion) bool { return strings.Contains(s.fill, "-rf") }) {
		t.Errorf("a name that reads as a flag is offered: %+v", got)
	}
}

func TestATypedPathKeepsItsBackslashes(t *testing.T) {
	for _, line := range []string{`x C:\dir\file`, `x "C:\dir\file"`} {
		if got, err := splitLine(line); err != nil || !slices.Equal(got, []string{"x", `C:\dir\file`}) {
			t.Errorf("%s: %q %v", line, got, err)
		}
	}
}

// Every command acts as the profile on the screen, however it was chosen.
func TestCommandsKeepTheProfile(t *testing.T) {
	var calls []call
	m := press(t, paletteModel(t, &calls, nil), "whoami", "enter")
	if len(calls) != 1 || !slices.Equal(calls[0].args, []string{"--profile", "kind", "whoami"}) {
		t.Fatalf("ran %+v", calls)
	}

	m.env = emptyWorld(t)
	if got := m.asProfile([]string{"whoami"}); !slices.Equal(got, []string{"whoami"}) {
		t.Errorf("with no profile: %q", got)
	}
}

// The enrollment URL is never on the search line's command.
func TestEnrollAsksWhereItDoesNotShow(t *testing.T) {
	var calls []call
	m := press(t, paletteModel(t, &calls, nil), "enroll "+enrollURL, "enter")
	if len(calls) != 0 || m.wiz == nil || m.wiz.step != stepURL || strings.Contains(visible(m.View()), "en_secret") {
		t.Fatalf("ran %v:\n%s", lines(calls), visible(m.View()))
	}

	m = press(t, paletteModel(t, &calls, nil), "enroll --label x", "enter")
	if len(calls) != 0 || !strings.Contains(visible(m.View()), "in a terminal") {
		t.Fatalf("with flags it ran %v", lines(calls))
	}
}

func TestOutputIsCapped(t *testing.T) {
	var c capped
	for range 3 {
		if n, err := c.Write(make([]byte, outputCap/2+1)); n != outputCap/2+1 || err != nil {
			t.Fatal(n, err)
		}
	}

	if c.Len() != outputCap {
		t.Errorf("kept %d", c.Len())
	}
}

// A command with the terminal: it waits for enter, and a request to end this
// process ends the command and then the TUI.
func TestHeldWaitsAndCanBeToldToStop(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	start := func(script string, hold bool) (*io.PipeWriter, chan os.Signal, chan error) {
		r, w := io.Pipe()
		h := &held{Cmd: exec.Command(sh, "-c", script), hold: hold, term: make(chan os.Signal, 1)}
		h.SetStdout(io.Discard)
		h.Stdin = nil
		h.in = r
		done := make(chan error, 1)
		go func() { done <- h.Run() }()
		return w, h.term, done
	}

	enter, _, done := start("exit 0", true)
	select {
	case <-done:
		t.Fatal("it did not wait for enter")
	case <-time.After(300 * time.Millisecond):
	}

	_, _ = enter.Write([]byte("x\n"))
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	_, term, done := start("sleep 30", true)
	term <- os.Interrupt
	if err := <-done; !errors.Is(err, errTold) {
		t.Fatalf("told to stop: %v", err)
	}

	_, term, done = start("exit 0", true)
	time.Sleep(300 * time.Millisecond)
	term <- os.Interrupt
	if err := <-done; !errors.Is(err, errTold) {
		t.Fatalf("told to stop at the question: %v", err)
	}

	for _, msg := range []tea.Msg{ranMsg{id: paletteID, err: errTold}, profileExitMsg{name: "x", err: errTold}} {
		if _, cmd := (model{}).Update(msg); cmd == nil || cmd() != (tea.QuitMsg{}) {
			t.Errorf("%T did not end the TUI", msg)
		}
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
	h := held{Cmd: exec.Command(sh, "-c", "echo hello"), hold: true}
	h.SetStdout(&said)
	h.SetStderr(os.Stderr)
	h.in = strings.NewReader("\n")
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
