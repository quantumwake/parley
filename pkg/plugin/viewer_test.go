package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/procsession"
)

// viewerID is a derived session id for a pretend owning process: one per
// terminal tab in these tests.
func viewerID(pid int) string { return procsession.ID("test-machine", pid, "1") }

// viewerWorld is one identity on one machine with two terminal tabs (two
// viewers), one agent session, and a person elsewhere, all following
// "issues". The machine's follow was made from tab one.
func viewerWorld(t *testing.T) (tab1, tab2, agent, person Env) {
	t.Helper()
	clearHosts(t)
	ctx := context.Background()
	s, person := sessions(t, viewerID(1001), viewerID(1002), "aaaaaaaa-1111")
	tab1, tab2, agent = s[viewerID(1001)], s[viewerID(1002)], s["aaaaaaaa-1111"]
	// Each tab's own process would record its owner first thing; here the
	// test process stands in for both tabs' shells.
	_, me := procsession.Self()
	for _, tab := range []Env{tab1, tab2} {
		if err := writeJSONFile(seatOwnerFile(tab, tab.Session), me); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	_ = CreateShared(ctx, tab1, "issues", "", nil, &out)
	if err := Join(ctx, tab1, "issues", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, person, "issues", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	if err := Join(ctx, agent, "issues", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}

	withWaitStore(t, tab1)
	return tab1, tab2, agent, person
}

func waitOnce(t *testing.T, env Env) string {
	t.Helper()
	var w bytes.Buffer
	if err := Wait(context.Background(), env, nil, 400*time.Millisecond, &w); err != nil {
		t.Fatalf("wait: %v (%q)", err, w.String())
	}

	return w.String()
}

func postIssue(t *testing.T, env Env, text string) {
	t.Helper()
	if err := Post(context.Background(), env, "issues", "comment", text, "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
}

// The scenario: a terminal tab waits, the same person posts from
// another tab. The wait wakes on it; the tab that posted does not.
func TestTwoTerminalTabsSeeEachOthersPosts(t *testing.T) {
	tab1, tab2, _, _ := viewerWorld(t)
	seatViewer(tab1)
	seatViewer(tab2)

	postIssue(t, tab2, "question-from-tab-two")
	if got := waitOnce(t, tab1); !strings.Contains(got, "question-from-tab-two") {
		t.Fatalf("tab one's wait did not wake on tab two's post: %q", got)
	}

	if got := waitOnce(t, tab2); strings.Contains(got, "question-from-tab-two") {
		t.Fatalf("tab two was shown its own post: %q", got)
	}

	postIssue(t, tab1, "answer-from-tab-one")
	if got := waitOnce(t, tab2); !strings.Contains(got, "answer-from-tab-one") {
		t.Fatalf("tab two's wait did not wake on tab one's post: %q", got)
	}
}

// A post from an agent session of the same identity reaches every tab.
func TestAnAgentSessionsPostReachesEveryTab(t *testing.T) {
	tab1, tab2, agent, _ := viewerWorld(t)
	seatViewer(tab1)
	seatViewer(tab2)

	postIssue(t, agent, "from-the-agent")
	for i, tab := range []Env{tab1, tab2} {
		if got := waitOnce(t, tab); !strings.Contains(got, "from-the-agent") {
			t.Fatalf("tab %d did not see the agent's post: %q", i+1, got)
		}
	}
}

// A viewer never takes a post from an agent session, in either order:
// the agent is handed what a tab printed, and a tab prints what the agent
// handled.
func TestAViewerNeverTakesAPostFromAnAgentSession(t *testing.T) {
	ctx := context.Background()
	tab1, tab2, agent, person := viewerWorld(t)
	seatViewer(tab1)
	seatViewer(tab2)

	postIssue(t, person, "printed-by-a-tab-first")
	if got := waitOnce(t, tab1); !strings.Contains(got, "printed-by-a-tab-first") {
		t.Fatalf("tab one did not print it: %q", got)
	}
	if got := Inject(ctx, agent); !strings.Contains(got, "printed-by-a-tab-first") {
		t.Fatalf("the agent session was not handed a post a tab printed: %q", got)
	}

	postIssue(t, person, "handled-by-the-agent-first")
	if got := Inject(ctx, agent); !strings.Contains(got, "handled-by-the-agent-first") {
		t.Fatalf("the agent was not handed it: %q", got)
	}
	if got := waitOnce(t, tab2); !strings.Contains(got, "handled-by-the-agent-first") || !strings.Contains(got, "printed-by-a-tab-first") {
		t.Fatalf("tab two did not show every post: %q", got)
	}
}

// The machine backstop holds: a post no agent session took (a digest
// session dropped it as chatter) is printed by the next new tab, which
// skips, in the backlog it starts with, what the agent sessions handled.
// Once printed, the backstop moves past it: the old session-less terminal
// has nothing left to print.
func TestANewTabPrintsWhatNoAgentTookAndSkipsTheRestOfItsBacklog(t *testing.T) {
	ctx := context.Background()
	_, tab2, agent, person := viewerWorld(t)
	if err := Join(ctx, agent, "issues", "digest", "all", "", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	postIssue(t, person, "chatter-nobody-took")
	if err := Post(ctx, person, "issues", "report", "report-the-agent-handled", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := Inject(ctx, agent); !strings.Contains(got, "report-the-agent-handled") || strings.Contains(got, "chatter-nobody-took") {
		t.Fatalf("setup: the digest agent's turn: %q", got)
	}

	// Tab two opens now: it has never read here.
	got := waitOnce(t, tab2)
	if !strings.Contains(got, "chatter-nobody-took") {
		t.Fatalf("LOST: a post no agent here took was not printed by the new tab: %q", got)
	}
	if strings.Contains(got, "report-the-agent-handled") {
		t.Fatalf("the new tab replayed backlog the agent had handled: %q", got)
	}

	term := tab2
	term.Session = ""
	if m, _ := readMachine(term, "issues"); m.Cursor != 2 {
		t.Fatalf("the backstop is at %d after the tab printed, want 2", m.Cursor)
	}
}

// A tab's posts carry its derived session id, as an agent's carry theirs.
func TestATabsPostCarriesItsSession(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	postIssue(t, tab1, "signed-by-the-tab")
	rows := scanAll(t, tab1)
	for _, e := range rows {
		if strings.Contains(string(e.Content), "signed-by-the-tab") {
			if e.SessionID != tab1.Session {
				t.Fatalf("the tab's post carries session %q, want %q", e.SessionID, tab1.Session)
			}
			return
		}
	}

	t.Fatal("the post is not in the conversation")
}

func scanAll(t *testing.T, env Env) []event.Event {
	t.Helper()
	sub := Subscriptions(env)[0]
	st, err := StoreFromEnv(env)
	if err != nil {
		t.Fatal(err)
	}

	rows, err := scanNamespace(context.Background(), st, sub.ID, 0)
	if err != nil {
		t.Fatal(err)
	}

	out := make([]event.Event, len(rows))
	for i, r := range rows {
		out[i] = r.e
	}

	return out
}

// "Mine" is "written in this session", one rule. An old row with no
// session id is nobody's: shown, to its own identity too.
func TestFromMeIsTheSessionAlone(t *testing.T) {
	me := Env{Session: viewerID(1)}
	other := viewerID(2)
	cases := []struct {
		name string
		e    event.Event
		mine bool
	}{
		{"same session", event.Event{Kind: "post.comment", Identity: "alice", SessionID: me.Session}, true},
		{"same identity, another tab", event.Event{Kind: "post.comment", Identity: "alice", SessionID: other}, false},
		{"same identity, an agent session", event.Event{Kind: "post.comment", Identity: "alice", SessionID: "aaaaaaaa-1111"}, false},
		{"an old row with no session", event.Event{Kind: "post.comment", Identity: "alice"}, false},
		{"not a post", event.Event{Kind: "user.message", Identity: "alice", SessionID: me.Session}, false},
	}

	for _, c := range cases {
		if !c.e.IsPost() && c.mine {
			t.Fatalf("%s: bad case", c.name)
		}
		if got := fromMe(me, "alice", c.e); got != c.mine {
			t.Errorf("%s: fromMe %v, want %v", c.name, got, c.mine)
		}
	}
}

// What a gone tab, or the old terminal seat, left unprinted, the next
// tab's wait prints: the backstop's copy is never stranded with its tab.
func TestTheNextTabPrintsWhatAGoneTabLeft(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	gone := tab1
	gone.Session = viewerID(9999)
	if err := writeJSONFile(seatOwnerFile(gone, gone.Session), procsession.Owner{PID: deadPID(t), Start: "1", How: procsession.HowTTY}); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(gone, "[issues] left-by-a-gone-tab\n"); err != nil {
		t.Fatal(err)
	}
	term := tab1
	term.Session = ""
	if err := writeWake(term, "[issues] left-by-the-old-terminal\n"); err != nil {
		t.Fatal(err)
	}

	got := waitOnce(t, tab1)
	if !strings.Contains(got, "left-by-a-gone-tab") || !strings.Contains(got, "left-by-the-old-terminal") {
		t.Fatalf("the next tab did not print what was left: %q", got)
	}
}

// A live tab's copies stay its own: another tab does not print them.
func TestALiveTabsCopiesStayItsOwn(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	live := tab1
	live.Session = viewerID(4242)
	_, me := procsession.Self()
	if err := writeJSONFile(seatOwnerFile(live, live.Session), me); err != nil {
		t.Fatal(err)
	}
	if err := writeWake(live, "[issues] still-the-live-tabs\n"); err != nil {
		t.Fatal(err)
	}

	if got := waitOnce(t, tab1); strings.Contains(got, "still-the-live-tabs") {
		t.Fatalf("a tab printed a live tab's copy: %q", got)
	}
}

// Seat directories do not pile up: a gone tab's is removed once nothing in
// it waits to be printed. A live tab's, and a gone one holding a copy,
// stay.
func TestAGoneTabsSeatIsSwept(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	seat := func(pid int, owner procsession.Owner, wake bool) string {
		env := tab1
		env.Session = viewerID(pid)
		if err := writeJSONFile(seatOwnerFile(env, env.Session), owner); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONFile(sessionFile(env, "issues"), sessionState{Cursor: 3, Joined: true}); err != nil {
			t.Fatal(err)
		}
		if wake {
			if err := writeWake(env, "kept\n"); err != nil {
				t.Fatal(err)
			}
		}
		return filepath.Join(sessionsDir(env), env.Session)
	}

	_, me := procsession.Self()
	dead := procsession.Owner{PID: deadPID(t), Start: "1", How: procsession.HowParent}
	goneEmpty := seat(7001, dead, false)
	goneHolding := seat(7002, dead, true)
	alive := seat(7003, me, false)

	lastSweep.Store(0)
	sweepSeats(tab1)

	if _, err := os.Stat(goneEmpty); !os.IsNotExist(err) {
		t.Fatalf("a gone tab's empty seat was kept: %v", err)
	}
	for _, dir := range []string{goneHolding, alive} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("%s was removed: %v", dir, err)
		}
	}
}

// A tab is live while its owning process runs, and is shown by its
// terminal's name.
func TestATabIsLiveWhileItsOwnerRunsAndNamedByItsTerminal(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	_, me := procsession.Self()
	me.TTY = "ttys042"
	if err := writeJSONFile(seatOwnerFile(tab1, tab1.Session), me); err != nil {
		t.Fatal(err)
	}
	if !seatLive(tab1, tab1.Session) {
		t.Fatal("a tab whose owner runs is not live")
	}
	if got := SeatName(tab1, tab1.Session); got != "tty:ttys042" {
		t.Fatalf("seat name %q", got)
	}
	if got := SeatName(tab1, "aaaaaaaa-1111-4000-8000-000000000000"); got != "aaaaaaaa" {
		t.Fatalf("an agent seat's name %q", got)
	}

	me.PID = deadPID(t)
	if err := writeJSONFile(seatOwnerFile(tab1, tab1.Session), me); err != nil {
		t.Fatal(err)
	}
	if seatLive(tab1, tab1.Session) {
		t.Fatal("a tab whose owner is gone is live")
	}
}

// A tab has no agent to arm a listener for: `parley arm` refuses it.
func TestAViewerIsNeverAnAgentToArm(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	if err := Arm(tab1); err == nil || !strings.Contains(err.Error(), "no agent session") {
		t.Fatalf("arming a tab: %v", err)
	}
}

// A session pin (`identity use X --session`) now holds per terminal tab:
// the pinned tab acts as X, another tab as the default.
func TestASessionPinHoldsPerTab(t *testing.T) {
	identityHome(t)
	clearHosts(t)
	for _, k := range []string{"STATEFS_KEY_FILE", "PARLEY_IDENTITY", "PARLEY_SESSION", "CLAUDE_CODE_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA", "PARLEY_PROFILE"} {
		t.Setenv(k, "")
	}
	alice, _ := ResolveIdentity("default")
	bot, _ := ResolveIdentity("bot")
	if _, err := UseIdentity(alice, ""); err != nil {
		t.Fatal(err)
	}

	tab := func(id string) {
		prev := derivedSession
		derivedSession = func() string { return id }
		t.Cleanup(func() { derivedSession = prev })
	}

	tab(viewerID(1))
	env := EnvFromProcess()
	if env.Session != viewerID(1) {
		t.Fatalf("a tab's env has session %q", env.Session)
	}
	if err := PinSessionIdentity(env, SessionFromEnv(), "bot"); err != nil {
		t.Fatal(err)
	}
	if got := ActingEnv(env); got.IdentityPath != bot.Path {
		t.Fatalf("the pinned tab acts as %s", got.IdentityPath)
	}

	tab(viewerID(2))
	env = EnvFromProcess()
	if got := ActingEnv(env); got.IdentityPath != alice.Path {
		t.Fatalf("another tab acts as %s; the pin is the first tab's", got.IdentityPath)
	}

	tab(viewerID(1))
	if got := ActingEnv(EnvFromProcess()); got.IdentityPath != bot.Path {
		t.Fatalf("back in the pinned tab, it acts as %s", got.IdentityPath)
	}
}

// A seat's owner record is plain JSON a person can read.
func TestOwnerRecordShape(t *testing.T) {
	b, _ := json.Marshal(procsession.Owner{PID: 4242, Start: "1.5", How: procsession.HowTTY, TTY: "ttys003"})
	if string(b) != `{"pid":4242,"start":"1.5","how":"tty session leader","tty":"ttys003"}` {
		t.Fatalf("%s", b)
	}
}

// The seats list names a tab by its terminal and marks it a viewer, so the
// TUI need not show a bare id.
func TestSeatsNameATabByItsTerminal(t *testing.T) {
	tab1, _, agent, _ := viewerWorld(t)
	_, me := procsession.Self()
	me.TTY = "ttys007"
	if err := writeJSONFile(seatOwnerFile(tab1, tab1.Session), me); err != nil {
		t.Fatal(err)
	}

	byID := map[string]Seat{}
	for _, s := range Seats(agent) {
		byID[s.Session] = s
	}

	tab := byID[tab1.Session]
	if tab.Name != "tty:ttys007" || !tab.Viewer || tab.Closed {
		t.Fatalf("the tab's seat: %+v", tab)
	}
	if a := byID[agent.Session]; a.Name != "aaaaaaaa" || a.Viewer {
		t.Fatalf("the agent's seat: %+v", a)
	}
}

// Viewer review finding 1: an older parley's poller serving a tab's wait
// takes the tab's seat for an agent's and keeps the posts that need no
// turn in its context.jsonl, past its cursor. The tab's own wait and read
// print them.
func TestATabPrintsWhatAnOlderPollerKeptForIt(t *testing.T) {
	ctx := context.Background()
	tab1, tab2, _, _ := viewerWorld(t)
	keep := func(tab Env, text string) {
		writeKept(viewerKeptPath(tab), []keptEntry{{Kept: time.Now().UnixMilli(), ID: text, Line: "- [issues] post.comment other (" + text + ") @0: " + text}})
	}

	keep(tab1, "kept-by-an-old-poller")
	if got := waitOnce(t, tab1); !strings.Contains(got, "kept-by-an-old-poller") {
		t.Fatalf("LOST: the tab's wait did not print what the old poller kept: %q", got)
	}
	if _, err := os.Stat(viewerKeptPath(tab1)); !os.IsNotExist(err) {
		t.Fatalf("the kept file is still there after the print: %v", err)
	}

	keep(tab2, "kept-for-a-read")
	var out bytes.Buffer
	if err := Read(ctx, tab2, "issues", -1, false, 0, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "kept-for-a-read") {
		t.Fatalf("the tab's read did not print what the old poller kept: %q", out.String())
	}
}

// A seat with a version 8 shaped id and no owner record is an agent's (a
// host or a person chose an id that happens to have that shape).
func TestAShapedIdWithNoOwnerIsNoViewer(t *testing.T) {
	tab1, _, _, _ := viewerWorld(t)
	odd := tab1
	odd.Session = viewerID(31337)
	if isViewer(odd) {
		t.Fatal("a v8-shaped id with no owner record was taken for a viewer")
	}
}

// Viewer review finding 2: a tab that only pins an identity (or a handle)
// keeps the pin while its owner lives, however often the sweep runs and
// however old the seat; once the owner is gone, the seat goes.
func TestATabsPinSurvivesTheSweepWhileItsOwnerLives(t *testing.T) {
	identityHome(t)
	clearHosts(t)
	for _, k := range []string{"STATEFS_KEY_FILE", "PARLEY_IDENTITY", "PARLEY_SESSION", "CLAUDE_CODE_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA", "PARLEY_PROFILE"} {
		t.Setenv(k, "")
	}
	prev := derivedSession
	derivedSession = func() string { return viewerID(5150) }
	t.Cleanup(func() { derivedSession = prev })

	tab := EnvFromProcess()
	tab.DataDir = t.TempDir()
	if err := PinSessionIdentity(tab, tab.Session, "bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := SetParticipant(tab, "tabby"); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(sessionsDir(tab), tab.Session)
	sweepSeatsNow(tab, time.Now())
	old := time.Now().Add(-3 * time.Hour)
	_ = os.Chtimes(dir, old, old)
	sweepSeatsNow(tab, time.Now())
	for _, f := range []string{"acting", "participant", "owner.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("the live tab lost %s to the sweep: %v", f, err)
		}
	}
	if bot, _ := ResolveIdentity("bot"); ActingEnv(tab).IdentityPath != bot.Path {
		t.Fatalf("after the sweeps the tab acts as %s, not its pin", ActingEnv(tab).IdentityPath)
	}

	o, _ := readSeatOwner(tab, tab.Session)
	o.PID = deadPID(t)
	if err := writeJSONFile(seatOwnerFile(tab, tab.Session), o); err != nil {
		t.Fatal(err)
	}
	sweepSeatsNow(tab, time.Now())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a gone tab's pinned seat was kept: %v", err)
	}
}

// Viewer review finding 4: a digest follow does not hold the backstop, so a
// new tab does not print the same history again.
func TestADigestFollowDoesNotHoldTheBackstop(t *testing.T) {
	ctx := context.Background()
	tab1, tab2, _, person := viewerWorld(t)
	if err := Join(ctx, tab1, "issues", "digest", "all", "", &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}

	postIssue(t, person, "chatter-a-digest-tab-drops")
	if err := Post(ctx, person, "issues", "report", "report-it-prints", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if got := waitOnce(t, tab1); !strings.Contains(got, "report-it-prints") || strings.Contains(got, "chatter-a-digest-tab-drops") {
		t.Fatalf("setup: the digest tab's wait: %q", got)
	}

	term := tab1
	term.Session = ""
	if m, _ := readMachine(term, "issues"); m.Cursor != 2 {
		t.Fatalf("the backstop stayed at %d behind the digest tab's drop, want 2", m.Cursor)
	}
	if got := waitOnce(t, tab2); strings.Contains(got, "report-it-prints") {
		t.Fatalf("a new tab printed history again: %q", got)
	}
}

// Viewer review finding 5: with no poller (a cron-only machine), a viewer's
// read sweeps gone seats, at most once per sweepEvery across processes.
func TestAViewersReadSweepsGoneSeats(t *testing.T) {
	ctx := context.Background()
	tab1, _, _, _ := viewerWorld(t)
	gone := tab1
	gone.Session = viewerID(6006)
	if err := writeJSONFile(seatOwnerFile(gone, gone.Session), procsession.Owner{PID: deadPID(t), Start: "1", How: procsession.HowParent}); err != nil {
		t.Fatal(err)
	}

	_ = os.Remove(sweptStamp(tab1))
	if err := Read(ctx, tab1, "issues", -1, false, 0, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sessionsDir(tab1), gone.Session)); !os.IsNotExist(err) {
		t.Fatalf("a viewer's read left a gone seat: %v", err)
	}

	again := tab1
	again.Session = viewerID(6007)
	if err := writeJSONFile(seatOwnerFile(again, again.Session), procsession.Owner{PID: deadPID(t), Start: "1", How: procsession.HowParent}); err != nil {
		t.Fatal(err)
	}
	if err := Read(ctx, tab1, "issues", -1, false, 0, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sessionsDir(tab1), again.Session)); err != nil {
		t.Fatalf("a second read within sweepEvery swept again: %v", err)
	}
}

// Viewer review finding 9: below the backstop a new tab prints only what the
// old terminal left to a session and nobody settled, not the rest of what
// the terminal had already passed.
func TestANewTabPrintsOnlyUnsettledLeftPostsBelowTheBackstop(t *testing.T) {
	tab1, tab2, _, person := viewerWorld(t)
	for _, text := range []string{"one-the-terminal-printed", "two-left-to-a-gone-session", "three-the-terminal-printed"} {
		postIssue(t, person, text)
	}

	term := tab1
	term.Session = ""
	sub := Subscriptions(term)[0]
	if err := advanceMachine(term, "issues", 3); err != nil {
		t.Fatal(err)
	}
	if err := recordLeft(term, sub, []leftPost{{Pos: 2, Sid: "a-gone-session"}}, nil); err != nil {
		t.Fatal(err)
	}

	got := waitOnce(t, tab2)
	if !strings.Contains(got, "two-left-to-a-gone-session") {
		t.Fatalf("LOST: the left post was not printed: %q", got)
	}
	if strings.Contains(got, "one-the-terminal-printed") || strings.Contains(got, "three-the-terminal-printed") {
		t.Fatalf("the new tab reprinted what the terminal had passed: %q", got)
	}
	if left := leftPositions(term, sub); len(left) != 0 {
		t.Fatalf("the left post is still unsettled after a tab printed it: %v", left)
	}
}
