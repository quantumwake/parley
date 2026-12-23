package main

// accounts.go — `parley accounts`: everything about sign-in on this
// machine, as one tree (pkg/plugin/machine.go), and the one place for the
// commands that change it.
//
// Problem: who acts here was spread over a dozen commands (profile,
// identity, agent, org, login, logout, enroll, participant, roster), and
// none showed how they fit together.
//
// Decision: `parley accounts` draws the tree: the profiles, their keys,
// the roster and the live sessions, each marked as local to this machine.
// Its subcommands are the old commands under one name; the old names keep
// working.

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
)

// cmdAccounts draws the tree. Its other words are turned into the old
// commands before dispatch (groupArgs, groups.go).
func cmdAccounts(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "guide" {
		return accountsGuide(ctx, args[1:]) // the tree, and what to do with it (accountsguide.go)
	}

	verbose := false
	for _, a := range args {
		switch a {
		case "list", "tree":
		case "--verbose", "-v":
			verbose = true
		default:
			return fmt.Errorf("parley accounts: no command %q (%s)", a, strings.Join(accountsWords(), ", "))
		}
	}

	drawMachine(newPrinter(os.Stdout), os.Stdout, plugin.Machine(), currentSession(), verbose)
	return nil
}

// currentSession is this process's agent session, "" in a terminal.
func currentSession() string { return plugin.AgentSessionFromEnv() }

// drawMachine draws the tree.
func drawMachine(p *termui.Printer, w io.Writer, m plugin.MachineView, me string, verbose bool) {
	p.Heading("This machine " + p.Faint("(profiles, keys and names live here; each profile talks to its directory)"))
	if len(m.Profiles) == 0 {
		fmt.Fprintln(w, "  no profile yet: "+p.Warning("parley login"))
	}

	width := 10
	for _, pv := range m.Profiles {
		width = max(width, len(pv.Name))
	}

	placed := map[string]bool{}
	for i, pv := range m.Profiles {
		branch, stem := "├─", "│ "
		if i == len(m.Profiles)-1 {
			branch, stem = "└─", "  "
		}

		tags := []string{}
		if pv.Default {
			tags = append(tags, p.Good("machine default"))
		}

		switch {
		case pv.Err != nil:
			fmt.Fprintf(w, "%s %s  %s\n", branch, p.Bad(pv.Name), p.Bad("cannot be read: "+pv.Err.Error()))
			continue
		case pv.Auth == "oidc":
			who := "your sign-in"
			if !pv.SignedIn {
				who += ", " + p.Warning("signed out")
			}

			tags = append([]string{who}, tags...)
		default:
			tags = append([]string{"agent keys"}, tags...)
		}

		fmt.Fprintf(w, "%s %-*s  %-22s %s\n", branch, width, pv.Name, p.Faint(hostOf(pv.Directory)), strings.Join(tags, " · "))
		if verbose && pv.Tenant != "" {
			fmt.Fprintf(w, "%s    %s\n", stem, p.Faint("organization: "+pv.Tenant))
		}

		for j, iv := range pv.Identities {
			ib := "├─"
			if j == len(pv.Identities)-1 {
				ib = "└─"
			}

			who := iv.Username
			if who == "" {
				who = p.Faint("-")
			}

			sub := "│"
			if j == len(pv.Identities)-1 {
				sub = " "
			}

			fmt.Fprintf(w, "%s  %s %-8s %s\n", stem, ib, iv.Name, who)
			for _, ls := range iv.Sessions {
				placed[ls.ID] = true
				fmt.Fprintf(w, "%s  %s    %s\n", stem, sub, sessionLine(p, ls, me))
			}
		}
	}

	fmt.Fprintln(w)
	drawNames(p, w, m, me)

	var other []plugin.LiveSession
	for _, ls := range m.Sessions {
		if !placed[ls.ID] {
			other = append(other, ls)
		}
	}

	if len(other) > 0 {
		fmt.Fprintln(w)
		p.Heading("Other live sessions " + p.Faint("(what they act as is not known here)"))
		for _, ls := range other {
			fmt.Fprintf(w, "  %s\n", sessionLine(p, ls, me))
		}
	}

	fmt.Fprintln(w)
	fmt.Fprintln(w, p.Faint("change it: parley login (arrow keys) · parley accounts use|agent|identity|name|logout"))
}

// drawNames is the names of this machine (plugin.MachineView.Names): each
// name, who it acts as, and the session that uses it now. A name shows when a
// session takes it; the roster adds the names that the user reserved.
func drawNames(p *termui.Printer, w io.Writer, m plugin.MachineView, me string) {
	names := m.Names()
	reserved := m.HasRoster && len(m.Roster.Participants) > 0
	switch {
	case m.RosterErr != nil:
		p.Heading("Names " + p.Faint("(local)"))
		fmt.Fprintln(w, "  "+p.Bad("the roster cannot be read: "+m.RosterErr.Error()))
	case len(names) == 0:
		p.Heading("Names " + p.Faint("(local: no session has a name yet. A name shows here when a session takes one)"))
		return
	case reserved:
		p.Heading("Names " + p.Faint("(local: the names of the sessions here. The roster reserves some: a session takes only those)"))
	default:
		p.Heading("Names " + p.Faint("(local: the names of the sessions here. Each shows when a session takes it)"))
	}

	nw, aw := 8, 8
	for _, n := range names {
		nw, aw = max(nw, len(n.Name)), max(aw, len(strings.Join(n.ActsAs, ", ")))
	}

	for _, n := range names {
		acts := strings.Join(n.ActsAs, ", ")
		if acts == "" {
			acts = "-"
		}

		var state []string
		if n.Reserved {
			state = append(state, "reserved")
		}

		for _, s := range n.Live {
			state = append(state, "used by "+sessionText(s, me))
		}

		if len(n.Live) == 0 {
			state = append(state, p.Good("free"))
		}

		fmt.Fprintf(w, "  %-*s  %-*s  %s\n", nw, n.Name, aw, acts, strings.Join(state, " · "))
	}

	if !reserved {
		fmt.Fprintln(w, "  "+p.Faint("to keep a name for one identity only: parley roster add <name> --identity <profile>[/<identity>]"))
	}
}

// sessionLine is one live session: its name first, then the program.
func sessionLine(p *termui.Printer, s plugin.LiveSession, me string) string {
	name := s.Handle
	if name == "" {
		name = p.Warning("no name")
	}

	line := fmt.Sprintf("● %-22s %s", name, p.Faint(s.Program+" "+shortID(s.ID)))
	if s.ID == me {
		line += "  " + p.Good("← this session")
	}

	return line
}

func sessionText(s plugin.LiveSession, me string) string {
	name := s.Handle
	if name == "" {
		name = "no name"
	}

	t := s.Program + " " + shortID(s.ID) + " (" + name + ")"
	if s.ID == me {
		t += " ← this session"
	}

	return t
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}

	return id
}

// hostOf is a directory URL without its scheme.
func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	return strings.TrimRight(u, "/")
}
