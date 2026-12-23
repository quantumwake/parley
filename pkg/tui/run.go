package tui

// run.go runs parley's own commands for the TUI: the command search
// (palette.go) and the new-profile questions (newprofile.go).
//
// Decision: the TUI runs the same program a person would type, as a child,
// and shows what it said. So a command has one implementation, acts under
// its own profile and network fence, and cannot write over the screen. A
// command that asks questions or opens a browser gets the terminal, and the
// TUI comes back when the person presses enter.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
)

// runLimit is how long a command may take, and outputCap how much of its
// output is kept.
const (
	runLimit  = 60 * time.Second
	outputCap = 256 << 10
)

// ranMsg is a command having ended. id says who asked for it.
type ranMsg struct {
	id   string
	args []string
	out  string
	err  error
}

// Runner runs parley with args. Env is added to this process's. When
// terminal is set the command has the terminal. Tests replace it.
type Runner func(id string, args, env []string, terminal bool) tea.Cmd

// runner is m's Runner: this parley, as a child.
func (m model) runner() Runner {
	if m.run != nil {
		return m.run
	}

	self := m.env.Self
	if self == "" {
		self, _ = os.Executable()
	}

	return runnerOf(self)
}

// runnerOf runs the program self.
func runnerOf(self string) Runner {
	return func(id string, args, env []string, terminal bool) tea.Cmd {
		if self == "" {
			return func() tea.Msg { return ranMsg{id: id, args: args, err: errors.New("cannot find this parley to run")} }
		}

		if terminal {
			return runInTerminal(self, id, args, env)
		}

		return runCaptured(self, id, args, env)
	}
}

// asProfile names this TUI's profile on every command. The machine's default
// and the project's pin can change while the TUI is open, and a child that
// chose for itself would then act as another profile than the screens show.
// With no profile yet there is nothing to name.
func (m model) asProfile(args []string) []string {
	if !HasProfile(m.env) {
		return args
	}

	return append([]string{"--profile", m.env.Profile.Label()}, args...)
}

func runCaptured(self, id string, args, env []string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Env = append(os.Environ(), env...)
		var out capped
		cmd.Stdout, cmd.Stderr = &out, &out
		// A process that the command left behind may hold the output open. After
		// this delay the answer shows without it, and its output closes: such a
		// helper must write to its own log, or a later print can end it.
		cmd.WaitDelay = 2 * time.Second
		err := cmd.Run()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil // the command ended well; only something it started still runs
		}

		if ctx.Err() != nil {
			err = fmt.Errorf("stopped after %s", runLimit)
		}

		return ranMsg{id: id, args: args, out: clean(out.String()), err: err}
	}
}

// capped keeps the first outputCap bytes and drops the rest.
type capped struct{ bytes.Buffer }

func (c *capped) Write(b []byte) (int, error) {
	if room := outputCap - c.Len(); room > 0 {
		_, _ = c.Buffer.Write(b[:min(room, len(b))])
	}

	return len(b), nil
}

// clean makes output safe to draw: a post can hold escape codes, and they
// would act on this terminal.
func clean(s string) string {
	s = strings.ReplaceAll(xansi.Strip(s), "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r != '\n' && (r < ' ' || (r >= 0x7f && r < 0xa0)) {
			return -1
		}

		return r
	}, s)
}

func runInTerminal(self, id string, args, env []string) tea.Cmd {
	cmd := exec.Command(self, args...)
	cmd.Env = append(os.Environ(), env...)
	return tea.Exec(&held{Cmd: cmd, hold: true}, func(err error) tea.Msg { return ranMsg{id: id, args: args, err: err} })
}

// errTold is a command ended because this process was told to end.
var errTold = errors.New("parley was told to stop")

// held is a command that has the terminal. With hold, its last words stay
// until the person presses enter.
//
// The TUI's own signal handling is off while a command has the terminal, so
// a request to end this process is taken here: the command ends, and the TUI
// quits after it (errTold).
type held struct {
	*exec.Cmd
	hold bool
	in   io.Reader      // where enter is read
	term chan os.Signal // tests send on it
}

func (h *held) SetStdin(r io.Reader)  { h.Stdin, h.in = r, r }
func (h *held) SetStdout(w io.Writer) { h.Stdout = w }
func (h *held) SetStderr(w io.Writer) { h.Stderr = w }

func (h *held) Run() error {
	if h.term == nil {
		h.term = make(chan os.Signal, 1)
		signal.Notify(h.term, syscall.SIGTERM)
		defer signal.Stop(h.term)
	}

	if err := h.Start(); err != nil {
		return err
	}

	done := make(chan error, 1)
	go func() { done <- h.Wait() }()
	var err error
	select {
	case <-h.term:
		h.end(done)
		return errTold
	case err = <-done:
	}

	if !h.hold {
		return err
	}

	fmt.Fprint(h.Stdout, "\nPress enter to go back to parley. ")
	read := make(chan struct{})
	go func() { defer close(read); untilEnter(h.in) }()
	select {
	case <-h.term:
		return errTold
	case <-read:
		return err
	}
}

// endGrace is how long a command has to end by itself: another parley TUI
// puts the terminal back as it was.
var endGrace = 3 * time.Second // tests change it

// end asks the command to end, and makes it end after endGrace. Where there
// is no such signal (Windows) it ends at once.
func (h *held) end(done <-chan error) {
	if h.Process.Signal(syscall.SIGTERM) == nil {
		select {
		case <-done:
			return
		case <-time.After(endGrace):
		}
	}

	_ = h.Process.Kill()
	<-done
}

func untilEnter(r io.Reader) {
	one := make([]byte, 1)
	for {
		n, err := r.Read(one)
		if err != nil || (n == 1 && (one[0] == '\n' || one[0] == '\r')) {
			return
		}
	}
}

// splitLine reads a typed line into words. Quotes keep words together, and
// in double quotes a backslash keeps a quote or a backslash as it is. There
// is no shell, so nothing else is special.
func splitLine(line string) ([]string, error) {
	words, _, err := cutLine(line)
	if err != nil {
		return nil, err
	}

	return words, nil
}

// cutLine is splitLine, and where the last word starts: the length of line
// when it ends between words. An open quote ends with the line, and is an
// error beside the words.
func cutLine(line string) (words []string, last int, err error) {
	var word strings.Builder
	quote, inWord, escaped := rune(0), false, false
	last = len(line)
	for i, r := range line {
		if !inWord && r != ' ' {
			inWord, last = true, i
		}

		switch {
		case escaped:
			if r != '"' && r != '\\' {
				word.WriteRune('\\')
			}

			word.WriteRune(r)
			escaped = false
		case quote == '"' && r == '\\':
			escaped = true
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
		case r == ' ':
			if inWord {
				words = append(words, word.String())
				word.Reset()
			}

			inWord, last = false, len(line)
		default:
			word.WriteRune(r)
		}
	}

	if inWord {
		words = append(words, word.String())
	}

	if quote != 0 {
		err = errors.New("a quote is not closed")
	}

	return words, last, err
}

// quoted is s as one word for splitLine: what it reads back is s, whatever
// is in it. A channel's name comes from another person, so a name must never
// become a second word or a flag.
func quoted(s string) string {
	if s != "" && !strings.ContainsAny(s, ` '"\`) {
		return s
	}

	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}
