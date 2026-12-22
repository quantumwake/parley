package plugin

// reindex.go — saying when parley rebuilds a channel's work from its posts.
//
// Problem: a read that rebuilds a channel's work index said nothing while
// it ran. Decision: the CLI and the TUI say when they rebuild it.
//
// readWork folds a conversation's request, claim, move and close posts into
// a local index (<DataDir>/work/<id>.json) and continues it from where it
// stopped. Most reads add a handful of posts and are instant. A rebuild
// from scratch (no index, an unreadable one, one from other fold rules, or
// one from a reset channel) reads every post in the channel, and on a busy
// channel that takes seconds. Without a word, the command looks hung.
//
// So the fold reports, through Env.Reindex, when a caller asks for it:
//
//	start     the channel, why (from scratch, or catching up), how far behind
//	progress  posts read so far, at most every reindexTick
//	done      posts read, open work, time taken; or where it stopped
//
// A rebuild from scratch always reports. A catch-up reports only when it is
// large (reindexShowBehind) or slow (reindexShowAfter). An up-to-date index
// reports nothing, so a normal command prints no noise.
//
// Who listens: `parley work` and `parley post` print to stderr
// (ReindexPrinter), never to stdout, which scripts parse. The TUI shows it
// in its status line. The delivery paths (hooks, `parley wait`) set no
// reporter: their output is an agent's context, and a fold there is bounded
// by workFoldTimeout anyway.

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// When a catch-up is worth a word. A rebuild from scratch always is.
var (
	// reindexShowBehind: a catch-up this many posts behind is shown from
	// its start. Five hundred posts is about where a remote read stops
	// feeling instant.
	reindexShowBehind int64 = 500
	// reindexShowAfter: a catch-up still running after this long is shown
	// from then on. Below it, a person does not notice the wait.
	reindexShowAfter = 300 * time.Millisecond
	// reindexSlowMinPosts: a slow catch-up of fewer posts than this is a
	// slow network round trip, not a rebuild, and is not shown.
	reindexSlowMinPosts int64 = 50
	// reindexTick: progress goes out at most this often, so a counter on a
	// terminal updates smoothly without a write per post.
	reindexTick = 100 * time.Millisecond
)

// Why a fold starts from scratch. Empty means it continues an index.
const (
	reindexNoIndex    = "no local index"
	reindexUnreadable = "the local index is unreadable"
	reindexOldRules   = "the local index is from another parley version"
	reindexReset      = "the local index does not match the channel"
	reindexAdmins     = "the channel owner or tenant admins changed"
)

// ReindexPhase is where a rebuild of a channel's work stands.
type ReindexPhase int

const (
	ReindexStart    ReindexPhase = iota // the rebuild is worth showing; it may already have read posts
	ReindexProgress                     // more posts read
	ReindexDone                         // finished, or stopped (Err)
)

// ReindexEvent is one report on a rebuild of a channel's work from its
// posts.
type ReindexEvent struct {
	Phase   ReindexPhase
	Name    string        // the channel as shown; its id when no name is known
	Reason  string        // why it starts from scratch; empty when it catches up an index
	From    int64         // the first position read
	Head    int64         // the channel's head when the rebuild started; 0 when not known
	Posts   int64         // posts read so far
	Open    int           // done: work items not closed
	Elapsed time.Duration // time since the rebuild started
	Err     error         // done: why it stopped early
}

// FromScratch is whether the rebuild reads the channel from its first post.
func (e ReindexEvent) FromScratch() bool { return e.Reason != "" }

// Behind is how many posts the rebuild has to read; 0 when not known.
func (e ReindexEvent) Behind() int64 {
	if e.Head <= e.From {
		return 0
	}

	return e.Head - e.From
}

// ReindexReporter hears about rebuilds of a channel's work. It is called
// from the goroutine that folds, so it must not block for long.
type ReindexReporter func(ReindexEvent)

// reindexRun follows one fold and decides what of it to report. A nil
// run reports nothing, so a caller with no reporter pays nothing.
type reindexRun struct {
	report ReindexReporter
	ev     ReindexEvent
	start  time.Time
	last   time.Time
	shown  bool
}

// startReindex begins following a fold of conversation id from position
// from. reason is why the fold starts from scratch ("" to catch up), and
// head the conversation's head, or -1 when it was not read.
func startReindex(env Env, id, name, reason string, from, head int64) *reindexRun {
	if env.Reindex == nil {
		return nil
	}

	if name == "" {
		name = id
	}

	r := &reindexRun{report: env.Reindex, start: time.Now(), ev: ReindexEvent{Name: name, Reason: reason, From: from, Head: max(head, 0)}}
	switch {
	case head >= 0 && head <= from:
		// Nothing to read: an empty channel, or an index at its head.
	case reason != "", r.ev.Behind() > reindexShowBehind:
		r.show()
	}

	return r
}

// row counts one post read.
func (r *reindexRun) row() {
	if r == nil {
		return
	}

	r.ev.Posts++
	now := time.Now()
	if !r.shown {
		if r.slow(now) {
			r.show()
		}

		return
	}

	if now.Sub(r.last) >= reindexTick {
		r.last = now
		r.emit(ReindexProgress)
	}
}

// done reports how the fold ended, if anything of it was shown. A slow
// catch-up that ended between two posts is shown here, start and end.
func (r *reindexRun) done(l *workLog, err error) {
	if r == nil {
		return
	}

	if !r.shown && r.slow(time.Now()) {
		r.show()
	}

	if !r.shown {
		return
	}

	r.ev.Err = err
	if l != nil {
		r.ev.Open = openWork(l)
	}

	r.emit(ReindexDone)
}

// slow is whether a catch-up has run long enough, over enough posts, to
// be worth a word.
func (r *reindexRun) slow(now time.Time) bool {
	return now.Sub(r.start) >= reindexShowAfter && max(r.ev.Posts, r.ev.Behind()) >= reindexSlowMinPosts
}

func (r *reindexRun) show() {
	r.shown, r.last = true, time.Now()
	r.emit(ReindexStart)
}

func (r *reindexRun) emit(p ReindexPhase) {
	r.ev.Phase, r.ev.Elapsed = p, time.Since(r.start)
	r.report(r.ev)
}

// openWork counts the items in l that are not closed.
func openWork(l *workLog) int {
	n := 0
	for _, item := range l.Items {
		if item.State != WorkClosed {
			n++
		}
	}

	return n
}

// readHead is the conversation's head, or -1 when it cannot be read.
func readHead(ctx context.Context, st store.Store, id string) int64 {
	head, err := st.Head(ctx, id)
	if err != nil {
		return -1
	}

	return int64(head)
}

// ReindexPrinter reports rebuilds to a person on w: a start line, a done
// line, and, when tty, a post counter between them that rewrites itself
// in place. Off a terminal it writes only the two lines, with no carriage
// returns, so a log stays clean. Give it stderr, never stdout.
func ReindexPrinter(w io.Writer, tty bool) ReindexReporter {
	var mu sync.Mutex
	counting := false
	return func(e ReindexEvent) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Phase {
		case ReindexStart:
			fmt.Fprintln(w, ReindexStartLine(e))
		case ReindexProgress:
			if tty {
				fmt.Fprintf(w, "\r… %s posts\x1b[K", Commas(e.Posts))
				counting = true
			}
		case ReindexDone:
			if counting {
				fmt.Fprint(w, "\r\x1b[K")
				counting = false
			}
			fmt.Fprintln(w, ReindexDoneLine(e))
		}
	}
}

// ReindexStartLine says a rebuild began and why, such as
// `reindexing work in "statefs" from the channel (no local index, 18,203 posts)…`.
func ReindexStartLine(e ReindexEvent) string {
	why := e.Reason
	if !e.FromScratch() {
		why = "catching up"
	}

	if n := e.Behind(); n > 0 {
		why += ", " + Commas(n) + " posts"
	}

	return fmt.Sprintf("reindexing work in %q from the channel (%s)…", e.Name, why)
}

// ReindexDoneLine says how a rebuild ended, such as
// `reindexed work in "statefs": 18,203 posts, 7 open (2.1s)`.
func ReindexDoneLine(e ReindexEvent) string {
	secs := fmt.Sprintf("%.1fs", e.Elapsed.Seconds())
	if e.Err != nil {
		return fmt.Sprintf("reindexing work in %q stopped after %s posts (%s); the next read continues from there", e.Name, Commas(e.Posts), secs)
	}

	return fmt.Sprintf("reindexed work in %q: %s posts, %d open (%s)", e.Name, Commas(e.Posts), e.Open, secs)
}

// ReindexProgressLine is the counter while a rebuild runs, such as
// `reindexing work in statefs… 12,400 posts`, for a status line.
func ReindexProgressLine(e ReindexEvent) string {
	return fmt.Sprintf("reindexing work in %s… %s posts", e.Name, Commas(e.Posts))
}

// Commas writes n with thousands separators: 18203 is "18,203".
func Commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := n < 0
	if neg {
		s = s[1:]
	}

	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}

	if neg {
		return "-" + s
	}

	return s
}
