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
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/profile"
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

	return func(id string, args, env []string, terminal bool) tea.Cmd {
		if terminal {
			return runInTerminal(self, id, args, env)
		}

		return runCaptured(self, id, args, env)
	}
}

// asProfile puts --profile before args when a flag chose this TUI's profile:
// a child does not see the flag, so it would act as another one.
func (m model) asProfile(args []string) []string {
	if m.env.Profile.Source != profile.SourceFlag {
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
		err := cmd.Run()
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
	return tea.Exec(&held{Cmd: cmd}, func(err error) tea.Msg { return ranMsg{id: id, args: args, err: err} })
}

// held is a command that keeps its last words on the terminal until the
// person presses enter.
type held struct{ *exec.Cmd }

func (h *held) SetStdin(r io.Reader)  { h.Stdin = r }
func (h *held) SetStdout(w io.Writer) { h.Stdout = w }
func (h *held) SetStderr(w io.Writer) { h.Stderr = w }

func (h *held) Run() error {
	err := h.Cmd.Run()
	fmt.Fprint(h.Stdout, "\nPress enter to go back to parley. ")
	one := make([]byte, 1)
	for {
		n, rerr := h.Stdin.Read(one)
		if rerr != nil || (n == 1 && (one[0] == '\n' || one[0] == '\r')) {
			return err
		}
	}
}

// splitLine reads a typed line into words. Quotes keep words together; there
// is no shell, so nothing else is special.
func splitLine(line string) ([]string, error) {
	var out []string
	var word strings.Builder
	quote, inWord := rune(0), false
	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(r)
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ':
			if inWord {
				out = append(out, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}

	if quote != 0 {
		return nil, errors.New("a quote is not closed")
	}

	if inWord {
		out = append(out, word.String())
	}

	return out, nil
}
