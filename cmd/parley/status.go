package main

// status.go is how `parley status`, `parley list` and `parley subscriptions`
// look on a terminal (internal/termui). On a pipe each prints what it
// printed before: scripts and agents read that.

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
)

// recordingNow is the sessions, by their short tag, whose capture daemon runs.
func recordingNow(env plugin.Env) map[string]bool {
	live := map[string]bool{}
	locks, err := filepath.Glob(filepath.Join(env.DataDir, "daemon-*.lock"))
	if err != nil {
		return live
	}

	for _, lf := range locks {
		sid := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(lf), "daemon-"), ".lock")
		if plugin.DaemonRunning(env, sid) {
			live[plugin.SessionTag(sid)] = true
		}
	}

	return live
}

// statusGroups is where each line of statusFacts goes.
var statusGroups = []fieldGroup{
	{"Identity", []string{"enrolled", "signed in", "auth", "identity", "pinned"}},
	{"Parley", []string{"parley", "upgrade", "session", "profile", "refused", "ignored"}},
	{"Settings", []string{"directory", "network", "statefs.ai", "thinking", "config", "data dir"}},
}

// statusValue is one value for the eye: good and bad states in colour, and
// an explanation dimmed.
func statusValue(p *termui.Printer, key, value string) string {
	switch {
	case key == "enrolled" && (strings.HasPrefix(value, "unverified") || strings.HasPrefix(value, "refused")), key == "refused":
		return p.Bad(value)
	case key == "enrolled":
		name, note, _ := strings.Cut(value, " (")
		return p.Good(name) + p.Faint(" ("+note)
	case key == "upgrade", key == "ignored", key == "signed in" && strings.HasPrefix(value, "no"):
		return p.Warning(value)
	case key == "parley" && strings.HasPrefix(value, "on"):
		return p.Good("on") + p.Faint(strings.TrimPrefix(value, "on"))
	case key == "parley" && strings.HasPrefix(value, "off"):
		return p.Warning("off") + p.Faint(strings.TrimPrefix(value, "off"))
	}

	return p.WithNote(value)
}

// statusRows bounds each list of the styled status, as the plain one does.
const (
	statusWaits = 5
	statusNames = 10
)

func statusStyled(p *termui.Printer, env plugin.Env, facts string) {
	sections := grouped(statusGroups, plainFields(facts), func(k, v string) string { return statusValue(p, k, v) })
	p.Sections(sections...)
	statusWaitTable(p, env)
	statusRecorded(p, env)
}

func statusWaitTable(p *termui.Printer, env plugin.Env) {
	waits := plugin.WaitReports(env)
	if len(waits) == 0 {
		return
	}

	waits = waits[:min(len(waits), statusWaits)]
	rows := make([][]string, len(waits))
	var troubles [][]string
	for i, w := range waits {
		who, state, at := "session "+plugin.WaitSeatName(env, w.Session), "stopped", positions(w.State.Positions)
		if w.Poller {
			who, at = "identity "+w.Session, ""
			if len(w.Attached) > 0 {
				names := make([]string, len(w.Attached))
				for j, sid := range w.Attached {
					names[j] = plugin.WaitSeatName(env, sid)
				}

				at = "for sessions " + strings.Join(names, ", ")
			}
		}

		if w.Running {
			state = "running"
		}

		last := "never"
		if w.State.LastOkMs > 0 {
			last = time.Since(time.UnixMilli(w.State.LastOkMs)).Round(time.Second).String() + " ago"
		}

		if w.State.UnreachableSinceMs > 0 {
			state = "offline"
		}

		rows[i] = []string{who, state, last, at}
		troubles = append(troubles, waitTroubles(who, w.State)...)
	}

	p.Blank()
	p.Heading("Background waits")
	p.ListTable([]string{"WHO", "STATE", "LAST OK", "POSITIONS"}, rows, func(_, col int, s string) string {
		switch {
		case col == 1 && s == "running":
			return p.Good(s)
		case col == 1 && s == "offline":
			return p.Bad(s)
		case col == 1:
			return p.Faint(s)
		}

		return s
	})

	if len(troubles) > 0 {
		p.Blank()
		p.ListTable([]string{"WAIT", "CHANNEL", "PROBLEM"}, troubles, func(_, col int, s string) string {
			if col == 2 {
				return p.Bad(s)
			}

			return s
		})
	}
}

// waitTroubles is what one wait could not read, or its last error, with the
// channels in a fixed order.
func waitTroubles(who string, w plugin.WaitState) [][]string {
	var out [][]string
	for name, why := range w.Unreadable {
		out = append(out, []string{who, name, why})
	}

	slices.SortFunc(out, func(a, b []string) int { return strings.Compare(a[1], b[1]) })
	if len(out) == 0 && w.LastError != "" {
		out = append(out, []string{who, "", w.LastError})
	}

	for _, name := range w.Reconnecting {
		out = append(out, []string{who, name, "reconnecting"})
	}

	return out
}

func positions(at map[string]int64) string {
	out := make([]string, 0, len(at))
	for name, pos := range at {
		out = append(out, fmt.Sprintf("%s at %d", name, pos))
	}

	slices.Sort(out)
	return strings.Join(out, ", ")
}

func statusRecorded(p *termui.Printer, env plugin.Env) {
	all, live := plugin.NamesByTime(env), recordingNow(env)
	p.Blank()
	p.Heading(fmt.Sprintf("Recorded from this machine: %d", len(all)))
	if len(all) == 0 {
		return
	}

	rows := make([][]string, 0, statusNames)
	for _, n := range all[:min(len(all), statusNames)] {
		state := ""
		if live[n.Name[strings.LastIndex(n.Name, "#")+1:]] {
			state = "recording"
		}

		rows = append(rows, []string{n.At.Local().Format("Jan 02 15:04"), state, n.ID, n.Name})
	}

	p.ListTable([]string{"LAST ACTIVE", "NOW", "ID", "CONVERSATION"}, rows, func(_, col int, s string) string {
		switch col {
		case 1:
			return p.Good(s)
		case 2:
			return p.Faint(s)
		}

		return s
	})

	if len(all) > statusNames {
		p.Line("  %s", p.Faint(fmt.Sprintf("the last %d; all of them: parley find agent=<me> --heads", statusNames)))
	}
}

// showChannels is `parley list`.
func showChannels(ctx context.Context, env plugin.Env, tag, q string, w io.Writer) error {
	p := newPrinter(w)
	if !p.Styled() {
		return plugin.ListShared(ctx, env, tag, q, w)
	}

	found, err := plugin.ListSharedRows(ctx, env, tag, q)
	if err != nil {
		return err
	}

	if len(found) == 0 {
		p.Warn("No channel found")
		return nil
	}

	rows := make([][]string, len(found))
	for i, r := range found {
		rows[i] = []string{r.Name, r.Access, r.Subscribed, r.Description}
	}

	p.Heading("Channels")
	p.ListTable([]string{"NAME", "ACCESS", "FOLLOWED", "DESCRIPTION"}, rows, func(_, col int, s string) string {
		switch {
		case col == 0:
			return p.Strong(s)
		case col == 1 && s == "grant?":
			return p.Warning(s)
		case col == 2 && s == "-":
			return p.Faint(s)
		case col == 2:
			return p.Good(s)
		}

		return s
	})
	p.Next(termui.S("parley join <name>", "follow a channel"), termui.S("parley read <name>", "read it from where you were"))
	return nil
}

// showFollowing is `parley subscriptions`.
func showFollowing(ctx context.Context, env plugin.Env, w io.Writer) error {
	p := newPrinter(w)
	if !p.Styled() {
		return plugin.ShowSubscriptions(ctx, env, w)
	}

	following, err := plugin.FollowingRows(ctx, env)
	if err != nil {
		return err
	}

	rows := make([][]string, len(following))
	for i, s := range following {
		rows[i] = []string{s.Shown(), strconv.FormatInt(s.Unread, 10), s.Mode, orNone(s.Participant), strconv.FormatInt(s.Cursor, 10), s.ID}
	}

	p.Heading("Channels you follow")
	p.ListTable([]string{"NAME", "UNREAD", "MODE", "AS", "READ TO", "ID"}, rows, func(_, col int, s string) string {
		switch {
		case col == 0:
			return p.Strong(s)
		case col == 1 && s != "0":
			return p.Warning(s)
		case col == 1, col > 3:
			return p.Faint(s)
		}

		return s
	})
	return nil
}
