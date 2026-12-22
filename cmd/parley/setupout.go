package main

// setupout.go prints what `parley setup` did to each agent CLI.
//
// Problem: setup printed two to four long lines for each CLI, so a person
// could not see quickly what changed, and what to do next.
//
// Decision: one line for each CLI: a mark, the CLI, what parley added, and
// the next step for the person. The detail (the files written, an old MCP
// server entry removed, why Codex shows no status line) prints only with
// --verbose or PARLEY_VERBOSE=1. Warnings and failures go to stderr and
// always print. The lines are the same on a pipe; a terminal adds colour
// (termui: not with NO_COLOR or TERM=dumb).

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
)

// hostReport is what setup did for one agent CLI.
type hostReport struct {
	name   string   // the CLI, as a person knows it: "Claude Code"
	did    []string // what parley added: "plugin", "hooks", "skill", "status line"
	then   string   // what the person does next: "restart its sessions"
	notes  []string // the detail, for --verbose
	warns  []string // a part left undone; always printed
	output string   // the CLI's own output, when a step that it ran failed
}

func (r *hostReport) done(what string) { r.did = append(r.did, what) }

func (r *hostReport) note(format string, a ...any) {
	r.notes = append(r.notes, fmt.Sprintf(format, a...))
}

func (r *hostReport) warn(format string, a ...any) {
	r.warns = append(r.warns, fmt.Sprintf(format, a...))
}

// restart is the next step for a CLI that loads hooks when a session starts.
func (r *hostReport) restart() { r.then = "restart its sessions" }

// failed keeps the CLI's own output of a failed step, for the person.
func (r *hostReport) failed(out string) { r.output = strings.TrimSpace(out) }

// skill installs the parley skill under home/rel.
func (r *hostReport) skill(home, rel string) error {
	dir := filepath.Join(home, rel)
	if err := plugin.InstallSkills(dir); err != nil {
		return fmt.Errorf("skills: %w", err)
	}

	r.done("skill")
	r.note("skill: %s", filepath.Join(dir, "parley"))
	return nil
}

// didOrder is the order of the parts in a line, whatever order setup did
// them in.
var didOrder = []string{"plugin", "plugin updated", "hooks", "skill", "status line"}

// what is the parts that parley added, in didOrder.
func (r *hostReport) what() string {
	did := slices.Clone(r.did)
	slices.SortStableFunc(did, func(a, b string) int {
		return slices.Index(didOrder, a) - slices.Index(didOrder, b)
	})
	return strings.Join(did, ", ")
}

// The columns of a host line. nameWidth fits "Antigravity CLI".
const (
	nameWidth = 15
	whatWidth = 26
)

// setupOut prints setup's lines: the host lines to out, and warnings and
// failures to errs.
type setupOut struct {
	out, errs *termui.Printer
	verbose   bool
	indent    string // "  " under a heading
}

func newSetupOut(stdout, stderr io.Writer, verbose bool) setupOut {
	return setupOut{out: newPrinter(stdout), errs: newPrinter(stderr), verbose: verbose}
}

// takeVerbose takes --verbose (or -v) out of args. PARLEY_VERBOSE=1 turns
// it on too.
func takeVerbose(args []string) ([]string, bool) {
	verbose := envVerbose()
	var rest []string
	for _, a := range args {
		switch a {
		case "-v", "-verbose", "--verbose":
			verbose = true
		default:
			rest = append(rest, a)
		}
	}

	return rest, verbose
}

// envVerbose is PARLEY_VERBOSE set to a value that is not "", "0" or "false".
func envVerbose() bool {
	switch strings.ToLower(os.Getenv("PARLEY_VERBOSE")) {
	case "", "0", "false", "no", "off":
		return false
	}

	return true
}

// heading starts a block of host lines.
func (o *setupOut) heading(title string) {
	o.out.Heading(title)
	o.indent = "  "
}

// detail is a line for --verbose only. A path in the home directory
// starts with ~.
func (o setupOut) detail(format string, a ...any) {
	if !o.verbose {
		return
	}

	s := fmt.Sprintf(format, a...)
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		s = strings.ReplaceAll(s, home+string(filepath.Separator), "~"+string(filepath.Separator))
	}

	o.out.Line("%s    %s", o.indent, o.out.Faint(s))
}

// current says that setup auto has nothing to do.
func (o setupOut) current() {
	o.out.Line("%s%s already set up for this parley; nothing changed", o.indent, o.out.Good("✓"))
}

// skipped is a CLI that is not on this machine.
func (o setupOut) skipped(h setupHost) {
	o.out.Line("%s%s %s", o.indent, o.out.Faint("-"), o.out.Faint(padRight(h.name, nameWidth)+"  not found, skipped"))
	for _, m := range h.missing {
		o.detail("%s", m)
	}
}

// run sets up one CLI of setup auto and prints its line. A failure is a
// line too; setup auto goes on with the next CLI.
func (o setupOut) run(ctx context.Context, h setupHost) error {
	r := &hostReport{name: h.name}
	err := h.setup(ctx, r)
	if err != nil {
		o.errs.Line("%s%s %s  %s", o.indent, o.errs.Bad("✗"), o.errs.Strong(padRight(r.name, nameWidth)), o.errs.Bad("failed: "+err.Error()))
	} else {
		o.done(r)
	}

	o.rest(r)
	return err
}

// one sets up the CLI that `parley setup <cli>` names. Its error is the
// command's error, which main prints.
func (o setupOut) one(ctx context.Context, h setupHost) error {
	r := &hostReport{name: h.name}
	err := h.setup(ctx, r)
	if err == nil {
		o.done(r)
	}

	o.rest(r)
	return err
}

// done is the line of a CLI that setup changed.
func (o setupOut) done(r *hostReport) {
	line := o.indent + o.out.Good("✓") + " " + o.out.Strong(padRight(r.name, nameWidth)) + "  " + padRight(r.what(), whatWidth)
	if r.then != "" {
		line += "  " + o.out.Accent(r.then)
	}

	o.out.Line("%s", strings.TrimRight(line, " "))
}

// rest prints what goes under a CLI's line: the detail (--verbose), the
// warnings, and the CLI's own output of a failed step.
func (o setupOut) rest(r *hostReport) {
	for _, n := range r.notes {
		o.detail("%s", n)
	}

	for _, w := range r.warns {
		o.errs.Line("%s    %s %s", o.indent, o.errs.Warning("!"), w)
	}

	if r.output != "" {
		for l := range strings.SplitSeq(r.output, "\n") {
			o.errs.Line("%s    %s", o.indent, l)
		}
	}
}

// padRight is s padded with spaces to width, measured as the terminal
// shows it.
func padRight(s string, width int) string {
	if n := ansi.StringWidth(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}

	return s
}
