package main

// roster.go — `parley roster`: the names of the participants on this
// machine, and the identity each one acts as (pkg/plugin/roster.go).

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/quantumwake/parley/pkg/plugin"
)

// refsFlag is a flag that can repeat.
type refsFlag []string

func (r *refsFlag) String() string     { return strings.Join(*r, ",") }
func (r *refsFlag) Set(v string) error { *r = append(*r, v); return nil }

func cmdRoster(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return rosterList(args)
	}

	switch args[0] {
	case "list":
		return rosterList(args[1:])
	case "add":
		return rosterAdd(args[1:])
	case "remove":
		return rosterRemove(args[1:])
	}

	return fmt.Errorf("parley roster: no command %q (list, add, remove)", args[0])
}

// rosterList shows each name, its identities, and the live session that
// uses it now.
func rosterList(args []string) error {
	fs := flag.NewFlagSet("roster", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, ok, err := plugin.LoadRoster()
	if err != nil {
		return err
	}

	if !ok || len(r.Participants) == 0 {
		fmt.Printf("no roster on this machine (%s): any name works.\n", plugin.RosterPath())
		fmt.Println("  parley roster add <name> --identity <profile>[/<identity>]    the user adds a name")
		return nil
	}

	used := map[string]string{}
	for _, s := range plugin.RunningSessions() {
		if s.Handle != "" {
			used[s.Handle] = s.Program + " " + s.ID
		}
	}

	for _, n := range r.Names() {
		who := "free"
		if s, ok := used[n]; ok {
			who = "used by " + s
		}

		fmt.Printf("%-20s %-40s %s\n", n, strings.Join(r.Participants[n].Identities, ", "), who)
	}

	return nil
}

func rosterAdd(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("parley roster add <name> --identity <profile>[/<identity>] (the flag can repeat)")
	}

	name, args := args[0], args[1:]
	fs := flag.NewFlagSet("roster add", flag.ContinueOnError)
	var refs refsFlag
	fs.Var(&refs, "identity", "an identity this name acts as: <profile> or <profile>/<identity>; the first is the default (can repeat)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := plugin.ValidHandle(name); err != nil {
		return err
	}

	if len(refs) == 0 {
		return errors.New("parley roster add: name at least one --identity <profile>[/<identity>]")
	}

	if err := notForAgent("the roster of this machine"); err != nil {
		return err
	}

	r, _, err := plugin.LoadRoster()
	if err != nil {
		return err
	}

	if r.Participants == nil {
		r.Participants = map[string]plugin.RosterEntry{}
	}

	name, _ = r.Lookup(name) // names compare without case: one entry for "Plumb" and "plumb"
	e := r.Participants[name]
	for _, s := range refs {
		ref, err := plugin.ParseRosterRef(s)
		if err != nil {
			return err
		}

		if err := plugin.CheckRosterRef(ref); err != nil {
			return err
		}

		if !slices.Contains(e.Identities, ref.String()) {
			e.Identities = append(e.Identities, ref.String())
		}
	}

	r.Participants[name] = e
	if err := plugin.SaveRoster(r); err != nil {
		return err
	}

	fmt.Printf("%s acts as %s (%s). A session takes the name with: parley participant %s\n", name, strings.Join(e.Identities, ", "), plugin.RosterPath(), name)
	return nil
}

func rosterRemove(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("parley roster remove <name> [--identity <profile>[/<identity>]]")
	}

	name, args := args[0], args[1:]
	fs := flag.NewFlagSet("roster remove", flag.ContinueOnError)
	only := fs.String("identity", "", "take away only this identity of the name")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if err := notForAgent("the roster of this machine"); err != nil {
		return err
	}

	r, ok, err := plugin.LoadRoster()
	if err != nil {
		return err
	}

	name, in := r.Lookup(name)
	e := r.Participants[name]
	if !ok || !in {
		return fmt.Errorf("%q is not in the roster", name)
	}

	switch {
	case *only == "":
		delete(r.Participants, name)
	default:
		ref, err := plugin.ParseRosterRef(*only)
		if err != nil {
			return err
		}

		before := len(e.Identities)
		e.Identities = slices.DeleteFunc(e.Identities, func(s string) bool { return s == ref.String() })
		if len(e.Identities) == before {
			return fmt.Errorf("%q does not act as %s", name, ref)
		}

		r.Participants[name] = e
		if len(e.Identities) == 0 {
			delete(r.Participants, name)
		}
	}

	if err := plugin.SaveRoster(r); err != nil {
		return err
	}

	fmt.Printf("removed from the roster: %s\n", strings.TrimSpace(name+" "+*only))
	return nil
}
