package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
		{"enter again runs it", []string{"who", "enter", "enter"}, []string{"accounts whoami"}, "said by accounts whoami"},
		{"what it does, in words", []string{"who this session", "enter", "enter"}, []string{"accounts whoami"}, "said by accounts whoami"},
		{"tab completes the command and the channel", []string{"rea", "tab", "pl", "tab", "enter"}, []string{"read platform"}, "said by read platform"},
		{"a name with a space stays one word", []string{"read", " ", "parley", "tab", "enter"}, []string{"read parley development"}, "said by"},
		{"enter on an empty search runs nothing", []string{"enter"}, nil, "enter again runs it"},
		{"off is not scope off", []string{"off", "enter"}, nil, "enter again runs it"},
		{"a change of the machine asks", []string{"scope off", "enter"}, nil, "Run parley scope off ?"},
		{"and so does setup auto", []string{"setup auto", "enter"}, nil, "Run parley setup auto ?"},
		{"an open quote still completes", []string{"read \"parley", "tab", "enter"}, []string{"read parley development"}, "said by"},
		{"no mark on a whole command: enter runs the line", []string{"scope off ", "enter"}, nil, "Run parley scope off ?"},
		{"a chosen suggestion is taken, not run", []string{"scope off ", "down", "enter"}, nil, ": scope off --use"},
		{"a chosen one wins over the typed command", []string{"scope", "down", "enter"}, nil, "enter again runs it"},
		{"up goes back to the line", []string{"status ", "down", "up", "enter"}, []string{"status"}, "said by status"},
		{"a profile flag is refused", []string{"whoami --profile sso", "enter"}, nil, "commands here act as kind"},
		{"in every spelling", []string{"whoami -profile=sso", "enter"}, nil, "commands here act as kind"},
		{"flags complete from the help", []string{"profile create demo --dir", "tab"}, nil, "profile create demo --directory"},
		{"it says what is missing", []string{"join", " ", "enter"}, nil, "it needs <channel>"},
		{"a careful one asks", []string{"logout", "enter"}, nil, "Run parley logout ?"},
		{"and runs on y", []string{"logout", "enter", "y"}, []string{"logout"}, "said by logout"},
		{"and not on another key", []string{"logout", "enter", "n"}, nil, "nothing was run"},
		{"one for a terminal", []string{"wait", " ", "enter"}, nil, "run this one in a terminal"},
		{"no such command", []string{"zzz", "enter"}, nil, "there is no such command"},
		{"a quote not closed", []string{"read 'x", "enter"}, nil, "a quote is not closed"},
		{"the word parley in front", []string{"parley status", "enter"}, []string{"status"}, "said by status"},
		{"down takes the next one", []string{"settings", "down", "enter", "enter"}, []string{"settings parley"}, "said by settings parley"},
		{"an old spelling is found too", []string{"profile show", "enter"}, []string{"profile show"}, "said by profile show"},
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

// Every command that changes the machine asks, in every spelling, and one
// that a person must run in a terminal does not run.
func TestWhatAsks(t *testing.T) {
	for line, asks := range map[string]bool{
		"scope on": true, "scope off": true, "scope clear --project": true,
		"scope --project on": true, "scope --session off": true, "scope --project clear": true,
		"setup auto": true, "setup claude": true, "setup grok": true, "config --directory https://x.example.com": true,
		"enable": true, "enable ste --project": true, "disable": true, "install-path": true,
		"profile use sso": true, "identity use bot": true, "agent create bot": true, "agent remove bot": true, "agent list": false,
		"scope": false, "setup": false, "config": false, "whoami": false, "read platform": false,
	} {
		var calls []call
		m := press(t, paletteModel(t, &calls, nil), line, "enter")
		if asked := m.pal.asking != nil; asked != asks || (len(calls) == 0) != asks {
			t.Errorf("%s: asked %v, ran %q", line, asked, lines(calls))
		}
	}

	var calls []call
	m := press(t, paletteModel(t, &calls, nil), "delegate allow --session x", "enter")
	if len(calls) != 0 || !strings.Contains(visible(m.View()), "run this one in a terminal") {
		t.Errorf("delegate allow ran: %q", lines(calls))
	}
}

// The question shows a strange name as the one word it is.
func TestTheQuestionShowsOneWord(t *testing.T) {
	m := paletteModel(t, &[]call{}, nil)
	m.rows = []plugin.SharedRow{{Name: "general --yes"}}
	m = press(t, m, "delete ", "tab", "enter")
	if !strings.Contains(visible(m.View()), `Run parley delete "general --yes" ?`) {
		t.Fatal(visible(m.View()))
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

	soon := func(done chan error) error {
		t.Helper()
		select {
		case err := <-done:
			return err
		case <-time.After(time.Minute):
			t.Fatal("it did not end")
			return nil
		}
	}
	// ready waits until the script made the file: its trap is set by then.
	ready := func(file string) {
		t.Helper()
		for until := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(file); err == nil {
				return
			}
			if time.Now().After(until) {
				t.Fatal("the command did not start")
			}
		}
	}

	// No shell outlives the test, however it ends: the cleanup kills it, and
	// each loop below ends by itself in case this process is killed.
	const loop = "i=0; while [ $i -lt 200 ]; do i=$((i+1)); sleep 0.05; done"
	start := func(script string, hold bool) (*io.PipeWriter, chan os.Signal, chan error) {
		r, w := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		h := &held{Cmd: exec.CommandContext(ctx, sh, "-c", script), hold: hold, term: make(chan os.Signal, 1)}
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

	// Another key is not enter.
	if _, err := enter.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
		t.Fatal("it went on at a key that is not enter")
	case <-time.After(300 * time.Millisecond):
	}

	go func() { _, _ = enter.Write([]byte("\n")) }()
	if err := soon(done); err != nil {
		t.Fatal(err)
	}

	_, term, done := start("sleep 30", true)
	term <- os.Interrupt
	if err := soon(done); !errors.Is(err, errTold) {
		t.Fatalf("told to stop: %v", err)
	}

	// It is asked first, so it can put the terminal back, and then made to.
	// The limit is long here: a busy machine must not end it sooner.
	dir := t.TempDir()
	kept, set1, set2 := filepath.Join(dir, "kept"), filepath.Join(dir, "set1"), filepath.Join(dir, "set2")
	grace := endGrace
	t.Cleanup(func() { endGrace = grace })
	endGrace = time.Minute
	_, term, done = start("trap 'echo x > "+kept+"; exit 0' TERM; echo x > "+set1+"; "+loop, true)
	ready(set1)
	term <- os.Interrupt
	if err := soon(done); !errors.Is(err, errTold) {
		t.Fatalf("asked to end: %v", err)
	}

	if _, err := os.Stat(kept); err != nil {
		t.Error("the command had no time to end by itself")
	}

	endGrace = 300 * time.Millisecond
	_, term, done = start("trap '' TERM; echo x > "+set2+"; "+loop, true)
	ready(set2)
	term <- os.Interrupt
	if err := soon(done); !errors.Is(err, errTold) {
		t.Fatalf("a command that does not listen: %v", err)
	}

	_, term, done = start("exit 0", true)
	time.Sleep(300 * time.Millisecond)
	term <- os.Interrupt
	if err := soon(done); !errors.Is(err, errTold) {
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

	// Something it started and left behind does not hold the answer back.
	began := time.Now()
	if got := runCaptured(sh, "x", []string{"-c", "sleep 20 & echo hi"}, nil)().(ranMsg); got.err != nil || got.out != "hi\n" || time.Since(began) > 10*time.Second {
		t.Errorf("after %s: %+v", time.Since(began), got)
	}

	if got := runnerOf("")("x", nil, nil, false)().(ranMsg); got.err == nil || !strings.Contains(got.err.Error(), "cannot find this parley") {
		t.Errorf("no program: %+v", got)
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

// The mark, the keys line and enter say the same thing.
func TestTheMarkIsWhatEnterTakes(t *testing.T) {
	for line, want := range map[string]struct{ marked, takes bool }{
		"": {true, true}, "sco": {true, true}, "scope off ": {}, "read pl": {},
		"status": {marked: true}, "scope off": {marked: true}, // the mark is the line itself
	} {
		m := press(t, paletteModel(t, &[]call{}, nil), line)
		view := visible(m.View())
		if strings.Contains(view, "▶") != want.marked || strings.Contains(view, "takes the marked one") != want.takes || strings.Contains(view, "enter runs the line") == want.takes {
			t.Errorf("%q, want %+v:\n%s", line, want, view)
		}
	}
}
