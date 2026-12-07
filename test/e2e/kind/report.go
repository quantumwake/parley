package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// transcript keeps every command a scenario ran, so a failure can show
// what happened without the passing scenarios filling the screen.
type transcript struct {
	mu      sync.Mutex
	lines   []string
	verbose bool
	file    io.Writer
}

func (t *transcript) cmd(who string, r result) {
	line := fmt.Sprintf("  %s$ parley %s  [exit %d, %s]", who, redactArgs(r.args), r.code, r.took.Round(time.Millisecond))
	if r.runErr != nil {
		line += " (" + r.runErr.Error() + ")"
	}

	body := strings.TrimRight(r.out, "\n")
	if e := strings.TrimRight(r.err, "\n"); e != "" {
		body += "\n[stderr] " + e
	}

	if body = strings.TrimSpace(body); body != "" {
		line += "\n" + indentLines(redactArgs([]string{body}), "      ")
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, line)
	if t.file != nil {
		fmt.Fprintln(t.file, line)
	}

	if t.verbose {
		fmt.Fprintln(os.Stderr, line)
	}
}

func (t *transcript) note(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines = append(t.lines, "  # "+s)
	if t.file != nil {
		fmt.Fprintln(t.file, "  # "+s)
	}
}

// since returns the lines after mark.
func (t *transcript) since(mark int) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string{}, t.lines[mark:]...)
}

func (t *transcript) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.lines)
}

func indentLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}

	return strings.Join(lines, "\n")
}

// errSkip marks a scenario that cannot run with this parley; its message
// says why.
type errSkip struct{ why string }

func (e errSkip) Error() string { return e.why }

func skip(format string, a ...any) error { return errSkip{fmt.Sprintf(format, a...)} }
