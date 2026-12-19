package main

// scope.go is `parley scope` and `parley enable|disable --project`: where
// parley is on (pkg/scope).
//
//	parley scope                      is parley on here, and why
//	parley scope off                  off for this machine, unless a project turns it on
//	parley scope on                   on for this machine again (the built-in default)
//	parley scope on --project         on for this project (the git root, or this directory)
//	parley scope off --project        off for this project
//	parley scope clear --project      remove this project's rule
//	parley scope on --session         on for this agent session, from now on
//	parley scope off --session        off for this agent session
//	parley scope clear --session      remove this session's rule
//	parley enable --project           the same as parley scope on --project
//	parley disable --project          the same as parley scope off --project
//
// Only the hooks obey the answer: a command a person types still runs.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/scope"
)

// scopeOver is what a `parley scope` verb applies to.
type scopeOver string

const (
	overMachine scopeOver = ""
	overProject scopeOver = "--project"
	overSession scopeOver = "--session"
)

// cmdScope is `parley scope [on|off|clear] [--project|--session]`.
func cmdScope(args []string, w io.Writer) error {
	verb, over, err := scopeArgs(args)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	switch {
	case verb == "":
		printScope(newPrinter(w), plugin.EnvFromProcess().Session, cwd)
		return nil
	case over == overSession:
		return sessionScope(w, plugin.EnvFromProcess(), cwd, verb)
	case verb == "clear" && over == overProject:
		return clearProjectScope(w, cwd)
	case verb == "clear":
		return errors.New("parley scope clear needs --project or --session (`parley scope on` puts the machine back to the built-in default)")
	case over == overProject:
		return setProjectScope(w, cwd, verb == scope.On)
	}

	return setMachineScope(w, cwd, verb == scope.On)
}

// scopeArgs reads on|off|clear and --project or --session, in any order.
func scopeArgs(args []string) (verb string, over scopeOver, err error) {
	for _, a := range args {
		switch a {
		case "--project", "-project", "--session", "-session":
			named := scopeOver("--" + strings.TrimLeft(a, "-"))
			if over != overMachine && over != named {
				return "", "", errors.New("parley scope: one of --project or --session")
			}

			over = named
		case scope.On, scope.Off, "clear":
			if verb != "" {
				return "", "", errors.New("parley scope: one of on, off or clear")
			}

			verb = a
		default:
			return "", "", fmt.Errorf("parley scope: unexpected %q (on, off, clear, --project, --session)", a)
		}
	}

	if over != overMachine && verb == "" {
		return "", "", fmt.Errorf("parley scope %s needs on, off or clear", over)
	}

	return verb, over, nil
}

// sessionScope is `parley scope on|off|clear --session`, in an agent session.
func sessionScope(w io.Writer, env plugin.Env, dir, verb string) error {
	var changed bool
	var err error
	if verb == "clear" {
		changed, err = plugin.ClearSessionScope(env, dir, time.Now())
	} else {
		changed, err = plugin.SetSessionScope(env, dir, verb == scope.On, time.Now())
	}

	if err != nil {
		return fmt.Errorf("parley scope %s --session: %w", verb, err)
	}

	here := scope.For(env.Session, dir)
	msg := "parley is off for this session: its hooks record nothing and send nothing"
	if here.On {
		msg = "parley is on for this session from now on; what happened while it was off stays unrecorded"
	}

	if !changed {
		msg = "no change: parley is " + here.Word() + " for this session"
	}

	if p := newPrinter(w); p.Styled() {
		p.Success("%s", msg)
		p.Fields(termui.F("decided by", here.Why()))
		return nil
	}

	fmt.Fprintf(w, "%s\ndecided by: %s\n", msg, here.Why())
	return nil
}

// projectFlag takes --project out of enable/disable's arguments.
func projectFlag(args []string) (rest []string, project bool) {
	for _, a := range args {
		if a == "--project" || a == "-project" {
			project = true
			continue
		}

		rest = append(rest, a)
	}

	return rest, project
}

// printScope is `parley scope` with no verb: the answer for session in dir,
// and why.
func printScope(p *termui.Printer, session, dir string) {
	here, machine := scope.For(session, dir), scope.Machine()
	if !p.Styled() {
		p.Line("parley: %s", here.Word())
		p.Line("directory: %s", dir)
		p.Line("decided by: %s", here.Why())
		p.Line("machine default: %s", machineLine(machine))
		return
	}

	if here.On {
		p.Success("parley is on here")
	} else {
		p.Warn("parley is off here: the hooks record nothing and send nothing")
	}

	p.Fields(
		termui.F("directory", dir),
		termui.F("decided by", here.Why()),
		termui.F("machine default", machineLine(machine)),
	)

	steps := []termui.Step{termui.S("parley enable --project", "turn parley on for this project")}
	if here.On {
		steps = []termui.Step{termui.S("parley disable --project", "turn parley off for this project")}
	}

	if machine.On {
		steps = append(steps, termui.S("parley scope off", "turn parley off everywhere else"))
	} else {
		steps = append(steps, termui.S("parley scope on", "turn parley on everywhere again"))
	}

	p.Next(steps...)
}

// machineLine is the machine default in a few words.
func machineLine(a scope.Answer) string {
	if a.Source == scope.SourceBuiltIn {
		return "on (no " + scope.MachinePath() + ")"
	}

	line := a.Word() + " (" + a.Path + ")"
	if a.Note != "" {
		line += ", " + a.Note
	}

	return line
}

func setMachineScope(w io.Writer, dir string, on bool) error {
	changed, err := scope.SetMachine(on)
	if err != nil {
		return err
	}

	p := newPrinter(w)
	here := scope.At(dir)
	msg := "parley is on for this machine: every session is recorded unless a project turns parley off"
	if !on {
		msg = "parley is off for this machine: no session is recorded unless its project turns parley on"
	}

	if !changed {
		msg = "no change: " + msg
	}

	if !p.Styled() {
		p.Line("%s", msg)
		p.Line("here: %s (%s)", here.Word(), here.Why())
		return nil
	}

	p.Success("%s", msg)
	p.Fields(termui.F("here", here.Word()+", "+here.Why()))
	if !on {
		p.Next(
			termui.S("cd <project> && parley enable --project", "turn parley on for one project"),
			termui.S("parley scope", "see whether parley is on in a directory, and why"),
		)
	}

	return nil
}

func setProjectScope(w io.Writer, dir string, on bool) error {
	path, changed, err := scope.SetProject(dir, on)
	if err != nil {
		return err
	}

	p := newPrinter(w)
	root, machine := filepath.Dir(path), scope.Machine()
	msg := fmt.Sprintf("parley is %s for %s and every directory under it", onWord(on), root)
	if !changed {
		msg = "no change: " + msg
	}

	same := machine.On == on
	if !p.Styled() {
		p.Line("%s (%s)", msg, path)
		if same {
			p.Line("note: the machine default is %s too, so this rule changes nothing until the default changes", machine.Word())
		}

		return nil
	}

	p.Success("%s", msg)
	p.Fields(
		termui.F("rule", path),
		termui.F("machine default", machineLine(machine)),
	)
	if same {
		p.Warn("the machine default is %s too, so this rule changes nothing until the default changes", machine.Word())
	}

	steps := []termui.Step{termui.S("parley scope", "check it")}
	if on {
		steps = append(steps,
			termui.S("parley identity use <name> --project", "act as one identity here (run it where you start sessions)"))
	}

	if on && machine.On {
		steps = append(steps, termui.S("parley scope off", "turn parley off everywhere else"))
	}

	p.Next(steps...)
	return nil
}

func clearProjectScope(w io.Writer, dir string) error {
	path, err := scope.ClearProject(dir)
	if err != nil {
		return err
	}

	p := newPrinter(w)
	here := scope.At(dir)
	if path == "" {
		msg := "no project rule applies here; " + here.Why() + " decides"
		if p.Styled() {
			p.Warn("%s", msg)
			return nil
		}

		p.Line("%s", msg)
		return nil
	}

	msg := fmt.Sprintf("removed %s: parley is %s here (%s)", path, here.Word(), here.Why())
	if p.Styled() {
		p.Success("%s", msg)
		return nil
	}

	p.Line("%s", msg)
	return nil
}

func onWord(on bool) string {
	if on {
		return scope.On
	}

	return scope.Off
}

// scopeStatusLine is the one line `parley status` prints about where
// parley is on.
func scopeStatusLine(session, dir string) string {
	a := scope.For(session, dir)
	return a.Word() + " here (" + strings.TrimSpace(a.Why()) + ")"
}
