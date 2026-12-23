package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// WorkGuide is what an agent is told about posts and work. cmd names the
// parley command it can reach.
func WorkGuide(cmd string) string {
	return "Work posts: `request` names a task; `claim` it (reply to the request) before starting; work nobody requested is a `claim` with no reply and a `subject` (path, branch or PR); " +
		"reply to your claim to `move` it (--stage) or `close` it: resolved, handed_over or dropped. A question needs no claim, but claim it when answering is real work; its first answer ends it for everyone. " +
		"Comment, report, status and artifact are talk. Where a repo's checkout is claimed, work in your own git worktree. `" + cmd + " work` lists the work"
}

// workFoldTimeout bounds a fold done on the delivery path.
var workFoldTimeout = 2 * time.Second

// readWork folds a conversation's work, continuing a cached fold from where
// it stopped. Rows never change, so the cache is a derivation, not state.
func readWork(ctx context.Context, env Env, st store.Store, id string) (*workLog, error) {
	return foldWork(ctx, env, st, id, "")
}

// foldWork is readWork for a caller that knows the conversation's name, so
// a rebuild it reports (env.Reindex, reindex.go) names the channel.
func foldWork(ctx context.Context, env Env, st store.Store, id, name string) (*workLog, error) {
	l, reason := loadWorkCacheWhy(env, id)
	head := int64(-1)
	if l.Next > 0 || env.Reindex != nil {
		head = readHead(ctx, st, id)
	}

	// A cache past the conversation's head belongs to another
	// conversation that had this id (a reset store): fold afresh.
	if l.Next > 0 && head >= 0 && head < l.Next {
		l, reason = newWorkLog(), reindexReset
	}

	// A board that holds a close for a holder was checked against a set of
	// channel owner and tenant admins. When the directory names another
	// set now, those closes are checked again from the start.
	lookup := adminLookup(ctx, env, id)
	if l.ForCloses > 0 {
		names, read := lookup()
		if read != l.AdminsRead || !slices.Equal(names, l.Admins) {
			l, reason = newWorkLog(), reindexAdmins
		}
	}
	l.AdminLookup = lookup

	run := startReindex(env, id, name, reason, l.Next, head)
	folded := l.Next
	pos := l.Next - 1
	for e, err := range conversation.Attach(st, id).Scan(ctx, store.Position(l.Next), 0) {
		if errors.Is(err, event.ErrBadRow) {
			pos++ // the row has a position, and one row does not close the board
			l.Skip(e.ID, pos)
			run.row()
			continue
		}

		if err != nil {
			if pos+1 != folded {
				l.Next = pos + 1
				saveWorkCache(env, id, l)
			}

			run.done(l, err)
			return nil, err
		}

		pos++
		l.Apply(e, pos)
		run.row()
	}

	l.Next = pos + 1
	if l.Next != folded {
		saveWorkCache(env, id, l)
	}

	run.done(l, nil)
	return l, nil
}

// adminLookup reads the set of channel owner and tenant admins of channel
// id at most once, when a fold first asks for it.
func adminLookup(ctx context.Context, env Env, id string) func() ([]string, bool) {
	var (
		done  bool
		names []string
		read  bool
	)
	return func() ([]string, bool) {
		if !done {
			names, read = channelAdmins(ctx, env, id)
			done = true
		}
		return names, read
	}
}

func workCachePath(env Env, id string) string {
	return filepath.Join(env.DataDir, "work", filepath.Base(id)+".json")
}

func loadWorkCache(env Env, id string) *workLog {
	l, _ := loadWorkCacheWhy(env, id)
	return l
}

// loadWorkCacheWhy is the cached fold, or a new one and why the cache
// could not be used.
func loadWorkCacheWhy(env Env, id string) (*workLog, string) {
	if env.DataDir == "" {
		return newWorkLog(), reindexNoIndex
	}

	b, err := os.ReadFile(workCachePath(env, id))
	if errors.Is(err, os.ErrNotExist) {
		return newWorkLog(), reindexNoIndex
	}
	if err != nil {
		return newWorkLog(), reindexUnreadable
	}

	l := newWorkLog()
	if json.Unmarshal(b, l) != nil || l.Items == nil || l.Claims == nil || l.Subjects == nil || l.Effects == nil || l.Authors == nil {
		return newWorkLog(), reindexUnreadable
	}

	if l.Version != workFoldVersion {
		return newWorkLog(), reindexOldRules
	}

	return l, ""
}

func saveWorkCache(env Env, id string, l *workLog) {
	if env.DataDir != "" {
		_ = writeJSONFile(workCachePath(env, id), l)
	}
}

// memberStamp is set only by tests. Production leaves it nil: the member
// writes _by on the stored row, and a later read carries it.
var memberStamp func(Env) string

// WorkFilter narrows `parley work`: closed work too, one stage, one
// objective, or ("none") the work that points at no objective.
type WorkFilter struct {
	Label     string // key=value: only work carrying that label
	All       bool
	Stage     string
	Objective string
}

// NoObjective is the WorkFilter.Objective that lists unlinked work.
const NoObjective = "none"

func (f WorkFilter) keeps(item *WorkItem) bool {
	switch {
	case !f.All && item.State == WorkClosed:
		return false
	case f.Stage != "" && item.Stage != f.Stage:
		return false
	case f.Label != "" && !hasLabel(item.Labels, f.Label):
		return false
	case f.Objective == NoObjective:
		return item.Objective == ""
	case f.Objective != "" && item.Objective != f.Objective:
		return false
	}

	return true
}

// ListWork prints the work in the conversations followed. A conversation
// whose work names stages is grouped by stage, in the order the stages first
// appear, with work that names none first: the board puts it in the
// project's first stage. Work that points at no objective is flagged.
func ListWork(ctx context.Context, env Env, names []string, f WorkFilter, w io.Writer) error {
	subs, err := waitSet(ctx, env, names)
	if err != nil {
		return err
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	shown, failed := 0, 0
	var unread []string
	for _, s := range subs {
		l, err := foldWork(ctx, env, st, s.ID, s.Shown())
		if err != nil {
			fmt.Fprintf(w, "[%s] cannot read: %s\n", s.Shown(), plainLine(err.Error()))
			failed++
			continue
		}

		if n := len(l.Unread); n > 0 {
			unread = append(unread, fmt.Sprintf("[%s] %s cannot be read, the last at @%d; a card older than that cannot be claimed, moved or closed", s.Shown(), plural(n, "row"), l.Unread[n-1]))
		}

		items := make([]*WorkItem, 0, len(l.Order))
		staged := false
		for _, id := range l.Order {
			if item := l.Items[id]; f.keeps(item) {
				items = append(items, item)
				staged = staged || item.Stage != ""
			}
		}

		sort.SliceStable(items, func(i, j int) bool { return rank(items[i].State) < rank(items[j].State) })
		if staged {
			items = byStage(items)
		}

		group := "\x00"
		for _, item := range items {
			if staged && item.Stage != group {
				group = item.Stage
				label := workField(item.Stage, maxFieldRunes)
				if label == "" {
					label = "no stage (the project's first)"
				}
				fmt.Fprintf(w, "[%s] stage %s\n", s.Shown(), label)
			}

			flag := ""
			if item.Objective == "" {
				flag = " · no objective"
			}

			fmt.Fprintf(w, "[%s] @%d %s · %s · by %s%s · %s%s\n    %s\n", s.Shown(), item.Pos, strings.TrimPrefix(string(item.Kind), "post."),
				age(time.UnixMilli(item.AtMs)), workField(item.By, 0), whose(env, item.ByID, item.BySn), describeItem(env, item), flag, workText(item.Text))
			shown++
		}
	}

	for _, line := range unread {
		fmt.Fprintln(w, line)
	}

	if failed > 0 {
		return fmt.Errorf("work: %d conversation(s) could not be read", failed)
	}

	if shown == 0 && (f.Stage != "" || f.Objective != "") {
		fmt.Fprintln(w, "no work at that stage or objective in the conversations followed")
	} else if shown == 0 {
		fmt.Fprintln(w, "no open or claimed work in the conversations followed")
	}

	return nil
}

// byStage orders items into stage groups: no stage first, then each stage
// in the order it first appears, keeping the order within a group.
func byStage(items []*WorkItem) []*WorkItem {
	first := map[string]int{"": -1}
	for i, item := range items {
		if _, ok := first[item.Stage]; !ok {
			first[item.Stage] = i
		}
	}

	sort.SliceStable(items, func(i, j int) bool { return first[items[i].Stage] < first[items[j].Stage] })
	return items
}

// workText is the first line of a work post's text, for the list. It stands
// on a line of its own, so brackets stay (Markdown), but no text in it reads
// as one of parley's marks, and no control or invisible character is left.
func workText(s string) string {
	line := firstLine(lineBreaks.Replace(s), 140)
	line = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}

		return r
	}, line)
	return neutralizeMarks(line)
}

func describeItem(env Env, item *WorkItem) string {
	at := ""
	if item.Stage != "" {
		at = " · stage " + workField(item.Stage, maxFieldRunes)
	}
	if item.ShippedIn != "" {
		at += " · shipped in " + workField(item.ShippedIn, maxShippedIn)
	}
	if item.Decide != "" && item.State != WorkClosed {
		at += " · decide: " + workField(item.Decide, maxDecide)
	}
	for i, l := range item.Labels {
		// A post made by parley has at most maxLabels; another client's can
		// have any number.
		if i == maxLabels {
			at += fmt.Sprintf(" · %d more labels", len(item.Labels)-i)
			break
		}

		at += " · " + workField(l, 2*maxLabelVal)
	}

	return describeState(env, item) + at
}

// hasLabel says labels carries want, a key=value compared without case
// around the =.
func hasLabel(labels []string, want string) bool {
	k, v, _ := strings.Cut(want, "=")
	want = strings.TrimSpace(k) + "=" + strings.TrimSpace(v)
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func describeState(env Env, item *WorkItem) string {
	switch item.State {
	case WorkOpen:
		if item.Outcome != "" {
			return "open again (" + workField(item.Outcome, maxFieldRunes) + closedFor(item) + ")"
		}

		return "open"
	case WorkClaimed:
		refused := ""
		if item.Refused != "" {
			refused = " · " + workField(item.Refused, maxRefused)
		}

		if item.ClaimID == item.ID {
			return "in progress" + sessionTag(item.HoldSn) + whose(env, item.HoldID, item.HoldSn) + refused
		}

		return fmt.Sprintf("claimed by %s @%d%s%s", holderLabel(item), item.ClaimAt, whose(env, item.HoldID, item.HoldSn), refused)
	default:
		return "closed, " + workField(item.Outcome, maxFieldRunes) + closedFor(item)
	}
}

// closedFor is ", by <admin> for <holder>: <evidence>" for work a channel
// owner or tenant admin closed for its holder, else "".
func closedFor(item *WorkItem) string {
	if item.ClosedBy == "" {
		return ""
	}

	s := ", by " + workField(item.ClosedBy, maxFieldRunes) + " for " + workField(item.ClosedFor, maxFieldRunes)
	if item.Evidence != "" {
		s += ": " + workField(item.Evidence, maxShippedIn)
	}

	return s
}

// whose marks what this reader wrote: by session when both sides have one,
// else by identity, which sessions sharing an identity cannot tell apart.
func whose(env Env, identity, session string) string {
	me := authorOf(env)
	switch {
	case identity == "" || identity != me:
		return ""
	case env.Session != "" && session != "":
		if session == env.Session {
			return " (mine)"
		}

		return ""
	default:
		return " (my identity)"
	}
}

func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

func rank(s WorkState) int {
	switch s {
	case WorkOpen:
		return 0
	case WorkClaimed:
		return 1
	}

	return 2
}
