package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
)

// reindexEvents collects what a fold reports.
type reindexEvents []ReindexEvent

func (r *reindexEvents) report(e ReindexEvent) { *r = append(*r, e) }

func (r reindexEvents) phases(p ReindexPhase) []ReindexEvent {
	var out []ReindexEvent
	for _, e := range r {
		if e.Phase == p {
			out = append(out, e)
		}
	}

	return out
}

// talk appends n comments to "issues" in one write: rows the fold reads
// and passes over, as on a busy channel.
func talk(t *testing.T, env Env, n int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"text": "noise"})
	rows := make([]event.Event, n)
	for i := range rows {
		rows[i] = event.Event{ID: event.NewID(), Source: event.SourceClaudeCode, Kind: event.KindPostComment, Identity: "agent", Content: body, TSMs: time.Now().UnixMilli()}
	}

	if _, err := conversation.Attach(mustStore(t, env), mustID(t, env, "issues")).Append(context.Background(), true, rows...); err != nil {
		t.Fatal(err)
	}
}

func issuesHead(t *testing.T, env Env) int64 {
	t.Helper()
	head, err := mustStore(t, env).Head(context.Background(), mustID(t, env, "issues"))
	if err != nil {
		t.Fatal(err)
	}

	return int64(head)
}

func dropWorkIndex(t *testing.T, env Env) {
	t.Helper()
	if err := os.Remove(workCachePath(env, mustID(t, env, "issues"))); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func setReindexTick(t *testing.T, d time.Duration) {
	t.Helper()
	old := reindexTick
	reindexTick = d
	t.Cleanup(func() { reindexTick = old })
}

// listWorkReporting runs `parley work` with a reporter and answers stdout.
func listWorkReporting(t *testing.T, env Env, r ReindexReporter) string {
	t.Helper()
	env.Reindex = r
	var out bytes.Buffer
	if err := ListWork(context.Background(), env, nil, WorkFilter{}, &out); err != nil {
		t.Fatal(err)
	}

	return out.String()
}

// A rebuild from scratch reports its start, its progress and its end,
// with the channel's name and the right counts.
func TestReindexFromScratchReportsStartProgressDone(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	post(t, a, "request", "two", "")
	talk(t, a, 40)
	dropWorkIndex(t, a)
	setReindexTick(t, 0)
	head := issuesHead(t, a)

	var got reindexEvents
	listWorkReporting(t, a, got.report)
	starts, dones, progress := got.phases(ReindexStart), got.phases(ReindexDone), got.phases(ReindexProgress)
	if len(starts) != 1 || len(dones) != 1 || got[0].Phase != ReindexStart || got[len(got)-1].Phase != ReindexDone {
		t.Fatalf("one start first, one done last: %+v", got)
	}

	s := starts[0]
	if s.Name != "issues" || s.Reason != reindexNoIndex || !s.FromScratch() || s.From != 0 || s.Behind() != head {
		t.Fatalf("the start says which channel, why, and how far: %+v (head %d)", s, head)
	}

	if len(progress) == 0 {
		t.Fatal("no progress was reported")
	}
	for i := 1; i < len(progress); i++ {
		if progress[i].Posts <= progress[i-1].Posts {
			t.Fatalf("progress counts up: %+v", progress)
		}
	}

	if d := dones[0]; d.Posts != head || d.Open != 2 || d.Err != nil {
		t.Fatalf("the done counts every post and the open work: %+v (head %d)", d, head)
	}
}

// An index at the channel's head, or a few posts behind it, reports
// nothing: a normal command makes no noise.
func TestReindexUpToDateIndexIsSilent(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	listWork(t, a, false) // the index is at the head

	var got reindexEvents
	listWorkReporting(t, a, got.report)
	talk(t, a, 3)
	listWorkReporting(t, a, got.report)
	if len(got) != 0 {
		t.Fatalf("an up-to-date index reported: %+v", got)
	}
}

// A catch-up more than reindexShowBehind posts behind is shown from its
// start, as a catch-up.
func TestReindexLargeCatchUpReports(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	listWork(t, a, false)
	from := issuesHead(t, a)
	talk(t, a, int(reindexShowBehind)+100)

	var got reindexEvents
	listWorkReporting(t, a, got.report)
	starts, dones := got.phases(ReindexStart), got.phases(ReindexDone)
	if len(starts) != 1 || len(dones) != 1 {
		t.Fatalf("a large catch-up reports a start and a done: %+v", got)
	}

	if s := starts[0]; s.FromScratch() || s.From != from || s.Behind() != reindexShowBehind+100 {
		t.Fatalf("the start is a catch-up of the posts behind: %+v", s)
	}

	if d := dones[0]; d.Posts != reindexShowBehind+100 || d.Open != 1 {
		t.Fatalf("the done counts the posts read: %+v", d)
	}
}

// A slow catch-up is shown once it has run reindexShowAfter, but not when
// it is only a few posts: that is a slow network, not a rebuild.
func TestReindexSlowCatchUpNeedsEnoughPosts(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	listWork(t, a, false)
	old := reindexShowAfter
	reindexShowAfter = 0
	t.Cleanup(func() { reindexShowAfter = old })

	var got reindexEvents
	talk(t, a, int(reindexSlowMinPosts)-1)
	listWorkReporting(t, a, got.report)
	if len(got) != 0 {
		t.Fatalf("a slow catch-up of a few posts reported: %+v", got)
	}

	talk(t, a, int(reindexSlowMinPosts))
	listWorkReporting(t, a, got.report)
	if len(got.phases(ReindexStart)) != 1 || len(got.phases(ReindexDone)) != 1 {
		t.Fatalf("a slow catch-up of enough posts is shown: %+v", got)
	}
}

// An index from other fold rules is rebuilt from scratch, and says why.
func TestReindexOldIndexSaysWhy(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	stale := newWorkLog()
	stale.Version, stale.Next = workFoldVersion-1, 1
	saveWorkCache(a, mustID(t, a, "issues"), stale)

	var got reindexEvents
	listWorkReporting(t, a, got.report)
	if s := got.phases(ReindexStart); len(s) != 1 || s[0].Reason != reindexOldRules {
		t.Fatalf("an old index says why it is rebuilt: %+v", got)
	}
}

// A claim reads the work before it posts: that read reports too, named.
func TestReindexPostReports(t *testing.T) {
	a, _, _ := workSessions(t)
	req, _ := post(t, a, "request", "one", "")
	dropWorkIndex(t, a)

	var got reindexEvents
	a.Reindex = got.report
	post(t, a, "claim", "mine", req)
	if s := got.phases(ReindexStart); len(s) != 1 || s[0].Name != "issues" || s[0].Reason != reindexNoIndex {
		t.Fatalf("a post's read reports its rebuild: %+v", got)
	}
}

// The printer writes to stderr only: stdout, which scripts parse, has the
// work and no reindex line. Off a terminal there are two lines and no
// carriage returns.
func TestReindexPrinterKeepsStdoutClean(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	talk(t, a, 30)
	dropWorkIndex(t, a)
	setReindexTick(t, 0)
	n := Commas(issuesHead(t, a))

	var stderr bytes.Buffer
	stdout := listWorkReporting(t, a, ReindexPrinter(&stderr, false))
	if strings.Contains(stdout, "reindex") || !strings.Contains(stdout, "one") {
		t.Fatalf("stdout is the work alone: %q", stdout)
	}

	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if strings.Contains(stderr.String(), "\r") || len(lines) != 2 {
		t.Fatalf("off a terminal: two lines, no carriage return: %q", stderr.String())
	}

	if lines[0] != `reindexing work in "issues" from the channel (no local index, `+n+` posts)…` {
		t.Fatalf("the start line: %q", lines[0])
	}

	if !strings.HasPrefix(lines[1], `reindexed work in "issues": `+n+` posts, 1 open (`) {
		t.Fatalf("the done line: %q", lines[1])
	}
}

// On a terminal the counter rewrites itself in place and is wiped before
// the done line.
func TestReindexPrinterCountsOnATerminal(t *testing.T) {
	a, _, _ := workSessions(t)
	post(t, a, "request", "one", "")
	talk(t, a, 30)
	dropWorkIndex(t, a)
	setReindexTick(t, 0)
	n := Commas(issuesHead(t, a))

	var stderr bytes.Buffer
	listWorkReporting(t, a, ReindexPrinter(&stderr, true))
	out := stderr.String()
	if !strings.Contains(out, "\r… 1 posts") || !strings.Contains(out, "\r\x1b[Kreindexed work in \"issues\": "+n+" posts") {
		t.Fatalf("a terminal gets a counter, wiped before the done line: %q", out)
	}
}

func TestReindexLines(t *testing.T) {
	e := ReindexEvent{Name: "statefs", From: 100, Head: 2500, Posts: 18203, Open: 7, Elapsed: 2100 * time.Millisecond}
	if got := ReindexStartLine(e); got != `reindexing work in "statefs" from the channel (catching up, 2,400 posts)…` {
		t.Fatal(got)
	}

	if got := ReindexDoneLine(e); got != `reindexed work in "statefs": 18,203 posts, 7 open (2.1s)` {
		t.Fatal(got)
	}

	if got := ReindexProgressLine(e); got != "reindexing work in statefs… 18,203 posts" {
		t.Fatal(got)
	}

	e.Err = context.DeadlineExceeded
	if got := ReindexDoneLine(e); !strings.HasPrefix(got, `reindexing work in "statefs" stopped after 18,203 posts`) {
		t.Fatal(got)
	}

	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567", -4500: "-4,500"} {
		if got := Commas(n); got != want {
			t.Fatalf("Commas(%d) = %q", n, got)
		}
	}
}
