package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

const (
	adHolder = "acct-holder-1a2b"
	adAdmin  = "acct-admin-3c4d"
	adOther  = "acct-other-5e6f"
)

// stubAdmins makes channelAdmins answer names and read for every channel.
func stubAdmins(t *testing.T, names []string, read bool) {
	t.Helper()
	old := channelAdmins
	channelAdmins = func(context.Context, Env, string) ([]string, bool) { return names, read }
	t.Cleanup(func() { channelAdmins = old })
}

func adContent(m map[string]any) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}

// adBoard is a request with a claim by adHolder, and a close of that claim
// written by row, folded with the set names (read says it was read).
func adBoard(names []string, read bool, row event.Event, outcome string, content map[string]any) (*workLog, *WorkItem) {
	l := newWorkLog()
	l.AdminLookup = func() ([]string, bool) { return names, read }
	req := event.Event{ID: "01JREQ0000000000000000000D", Kind: event.KindPostRequest, Identity: adOther, By: adOther, Content: adContent(map[string]any{"text": "ship it"})}
	claim := event.Event{ID: "01JCLM0000000000000000000D", Kind: event.KindPostClaim, Identity: adHolder, By: adHolder, ParentID: req.ID, ReplyTo: req.ID, Content: adContent(map[string]any{"text": "mine"})}
	if content == nil {
		content = map[string]any{"text": "done in v0.7.7", "for": adHolder, "evidence": "PR 101 in tag v0.7.7"}
	}
	content["outcome"] = outcome
	row.ID, row.Kind, row.ParentID, row.ReplyTo, row.Content = "01JCLS0000000000000000000D", event.KindPostClose, claim.ID, claim.ID, adContent(content)
	for i, e := range []event.Event{req, claim, row} {
		l.Apply(e, int64(i+1))
	}

	return l, l.Items[req.ID]
}

// A channel owner or tenant admin closes a claim for its holder: the work
// ends, and the board says who closed it, for whom, and why.
func TestAnAdminClosesAClaimForItsHolder(t *testing.T) {
	l, item := adBoard([]string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeResolved, nil)
	if item.State != WorkClosed || item.Outcome != OutcomeResolved {
		t.Fatalf("state %s %s, effect %q", item.State, item.Outcome, l.Effects["01JCLS0000000000000000000D"])
	}

	if got := describeState(Env{}, item); got != "closed, resolved, by "+adAdmin+" for "+adHolder+": PR 101 in tag v0.7.7" {
		t.Fatalf("board: %q", got)
	}

	if l.ForCloses != 1 || !l.AdminsRead || !slices.Equal(l.Admins, []string{adAdmin}) {
		t.Fatalf("the set the close was checked against is not kept: %d %v %v", l.ForCloses, l.AdminsRead, l.Admins)
	}

	// handed_over by an admin gives the work back, and says who did it.
	_, item = adBoard([]string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeHandedOver, nil)
	if item.State != WorkOpen || !strings.Contains(describeState(Env{}, item), "open again (handed_over, by "+adAdmin+" for "+adHolder) {
		t.Fatalf("handed over: %s %q", item.State, describeState(Env{}, item))
	}
}

// Each condition of the rule, one at a time: a close that fails one leaves
// the claim held, and the board says why.
func TestACloseForTheHolderThatFailsTheRuleLeavesTheClaim(t *testing.T) {
	cases := []struct {
		name    string
		names   []string
		read    bool
		row     event.Event
		content map[string]any
		why     string
	}{
		{"not an admin", []string{adAdmin}, true, event.Event{Identity: adOther, By: adOther}, nil, adOther + " is not a channel owner or tenant admin"},
		{"the set was never read", nil, false, event.Event{Identity: adAdmin, By: adAdmin}, nil, "could not be read from the directory"},
		{"no member stamp", []string{adAdmin}, true, event.Event{Identity: adAdmin}, nil, "no member stamp"},
		{"the identity says admin, the stamp does not", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adOther}, nil, adOther + " is not a channel owner"},
		{"an agent session through the admin", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin, Via: &event.Via{Host: "claude-code", Session: "s", Agent: "agent-mac"}}, nil, "an agent session wrote it"},
		{"a via with no host", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin, Via: &event.Via{Session: "s", Agent: "agent-mac"}}, nil, "an agent session wrote it"},
		{"an empty via", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin, Via: &event.Via{}}, nil, "an agent session wrote it"},
		{"blank evidence", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, map[string]any{"text": "x", "for": adHolder, "evidence": " \t\n"}, "needs --evidence"},
		{"a stamp in another case", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: strings.ToUpper(adAdmin)}, nil, "is not a channel owner or tenant admin"},
		{"--for names someone else", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, map[string]any{"text": "x", "for": adOther, "evidence": "e"}, "--for names " + adOther + ", but " + adHolder + " holds the claim"},
		{"no evidence", []string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, map[string]any{"text": "x", "for": adHolder}, "needs --evidence"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, item := adBoard(c.names, c.read, c.row, OutcomeResolved, c.content)
			if item.State != WorkClaimed || item.HoldID != adHolder {
				t.Fatalf("the claim did not hold: %s %s", item.State, item.HoldID)
			}

			if eff := l.Effects["01JCLS0000000000000000000D"]; !strings.Contains(eff, c.why) {
				t.Fatalf("effect %q, want %q", eff, c.why)
			}

			board := describeState(Env{}, item)
			if !strings.Contains(board, "a close for the holder at @3 was refused: ") || !strings.Contains(board, c.why) {
				t.Fatalf("the board does not say why: %q", board)
			}
		})
	}
}

// The holder's own close with --for is an ordinary close, and a close for
// the holder replies to the claim, never to the request.
func TestCloseForEdges(t *testing.T) {
	_, item := adBoard(nil, false, event.Event{Identity: adHolder, By: adHolder}, OutcomeResolved, nil)
	if item.State != WorkClosed || item.ClosedBy != "" {
		t.Fatalf("the holder's own close: %s by %q", item.State, item.ClosedBy)
	}

	l := newWorkLog()
	l.AdminLookup = func() ([]string, bool) { return []string{adAdmin}, true }
	req := event.Event{ID: "01JREQ0000000000000000000E", Kind: event.KindPostRequest, Identity: adOther, By: adOther, Content: adContent(map[string]any{"text": "x"})}
	cls := event.Event{ID: "01JCLS0000000000000000000E", Kind: event.KindPostClose, Identity: adAdmin, By: adAdmin, ParentID: req.ID, ReplyTo: req.ID, Content: adContent(map[string]any{"text": "x", "for": adOther, "evidence": "e", "outcome": OutcomeResolved})}
	l.Apply(req, 1)
	l.Apply(cls, 2)
	if !strings.Contains(l.Effects[cls.ID], "replies to the claim, not the request") || l.Items[req.ID].State != WorkOpen {
		t.Fatalf("a close for on a request: %q", l.Effects[cls.ID])
	}

	// A new claim after an admin gave the work back clears the marks.
	l, item = adBoard([]string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeHandedOver, nil)
	again := event.Event{ID: "01JCLM0000000000000000000F", Kind: event.KindPostClaim, Identity: adOther, By: adOther, ParentID: item.ID, ReplyTo: item.ID, Content: adContent(map[string]any{"text": "mine now"})}
	l.Apply(again, 4)
	if item.State != WorkClaimed || item.ClosedBy != "" || item.ClosedFor != "" || item.Evidence != "" || item.Refused != "" {
		t.Fatalf("marks kept after a new claim: %+v", item)
	}

	// With no lookup, the set kept on the log is used.
	l = newWorkLog()
	l.Admins, l.AdminsRead = []string{adAdmin}, true
	if names, read := l.AdminSet(); !read || !slices.Equal(names, []string{adAdmin}) {
		t.Fatalf("kept set: %v %v", names, read)
	}

	if isChannelAdmin([]string{""}, " ") || !isChannelAdmin([]string{adAdmin}, " "+adAdmin+" ") {
		t.Fatal("isChannelAdmin")
	}
}

// Through Post and the board: an admin closes another identity's claim,
// and when the directory later no longer names that person, the board
// folds again and the claim holds once more (champion @2103: accepted, and
// said here).
func TestAnAdminCloseCountsOnlyWhileTheCloserIsAnAdmin(t *testing.T) {
	_, b, o := workSessions(t)
	handle(t, b, "builder")
	handle(t, o, "lead")
	memberStamp = func(env Env) string { return authorOf(env) }
	t.Cleanup(func() { memberStamp = nil })

	claim, _ := post(t, b, "claim", "the member row", "", WithSubject("member-row"))
	evidence := WithLodestar("", "", "", "", "", "", "", "PR 97 in tag v0.7.7", "", "", "", "", "", "")

	stubAdmins(t, nil, false)
	if err := postErr(o, "close", "done", claim, WithOutcome(OutcomeResolved), WithFor(authorOf(b)), evidence); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("with no set read, nothing counts: %v", err)
	}

	stubAdmins(t, []string{authorOf(o)}, true)
	if err := postErr(o, "close", "done", claim, WithOutcome(OutcomeResolved), WithFor(authorOf(b))); err == nil || !strings.Contains(err.Error(), "--evidence") {
		t.Fatalf("no evidence: %v", err)
	}
	if err := postErr(o, "close", "done", claim, WithOutcome(OutcomeResolved), WithFor("someone-else"), evidence); err == nil || !strings.Contains(err.Error(), "holds the claim") {
		t.Fatalf("the wrong holder: %v", err)
	}
	if err := postErr(b, "close", "done", claim, WithOutcome(OutcomeResolved), WithFor(authorOf(b)), evidence); err == nil || !strings.Contains(err.Error(), "close it without --for") {
		t.Fatalf("the holder with --for: %v", err)
	}
	if err := postErr(o, "comment", "x", "", WithFor(authorOf(b))); err == nil || !strings.Contains(err.Error(), "--for belongs on a close") {
		t.Fatalf("--for on a comment: %v", err)
	}
	if err := postErr(o, "close", "done", "", WithOutcome(OutcomeResolved), WithFor(authorOf(b)), evidence); err == nil || !strings.Contains(err.Error(), "replies to their claim") {
		t.Fatalf("no reply: %v", err)
	}
	if err := postErr(o, "close", "done", claim, WithFor(authorOf(b)), evidence); err == nil || !strings.Contains(err.Error(), "needs an outcome") {
		t.Fatalf("no outcome: %v", err)
	}

	post(t, o, "close", "done in v0.7.7", claim, WithOutcome(OutcomeResolved), WithFor(authorOf(b)), evidence)
	if got := listWork(t, o, true); !strings.Contains(got, "closed, resolved, by "+authorOf(o)+" for "+authorOf(b)+": PR 97 in tag v0.7.7") {
		t.Fatalf("board after the close:\n%s", got)
	}

	// The directory no longer names that person: the board folds again.
	stubAdmins(t, []string{"acct-someone-else"}, true)
	got := listWork(t, o, true)
	if !strings.Contains(got, "in progress") || !strings.Contains(got, authorOf(o)+" is not a channel owner or tenant admin") {
		t.Fatalf("board after the set changed:\n%s", got)
	}
}

// The set: tenant admins and the channel's owner, persons only, live only.
func TestTheAdminSetIsLivePersonAdminsAndTheOwner(t *testing.T) {
	retired := "2026-12-01T00:00:00Z"
	members := []adminMember{
		{Username: adAdmin, Kind: "person", IsAdmin: true},
		{Username: "agent-admin", Kind: "agent", IsAdmin: true},
		{Username: "svc-admin", Kind: "service", IsAdmin: true},
		{Username: "gone-admin", Kind: "person", IsAdmin: true, RetiredAt: &retired},
		{Username: adHolder, Kind: "person"},
		{Username: "agent-owner", Kind: "agent"},
		{Username: "  ", Kind: "person", IsAdmin: true},
	}

	dir := func(owner string, pages ...[]string) dirGet {
		return func(path string, out any) error {
			var body any
			switch {
			case path == "/api/v1/tenant/members":
				body = map[string]any{"members": members}
			case strings.HasPrefix(path, "/api/v1/tenant/access/seat"):
				n := 0
				if _, c, ok := strings.Cut(path, "cursor="); ok {
					n = int(c[0] - '0')
				}
				var items []map[string]string
				for _, ns := range pages[n] {
					items = append(items, map[string]string{"namespace": ns, "owner": owner})
				}
				next := ""
				if n+1 < len(pages) {
					next = string(rune('0' + n + 1))
				}
				body = map[string]any{"items": items, "next": next}
			default:
				return errors.New("unexpected " + path)
			}
			b, _ := json.Marshal(body)
			return json.Unmarshal(b, out)
		}
	}

	cases := []struct {
		name  string
		get   dirGet
		want  []string
		error bool
	}{
		{"the owner on the second page", dir(adHolder, []string{"a"}, []string{"chan"}), []string{adAdmin, adHolder}, false},
		{"an agent owner does not count", dir("agent-owner", []string{"chan"}), []string{adAdmin}, false},
		{"an owner who is also an admin is once", dir(adAdmin, []string{"chan"}), []string{adAdmin}, false},
		{"a channel the view does not list", dir(adHolder, []string{"a"}, []string{"b"}), []string{adAdmin}, false},
		{"the members cannot be read", func(string, any) error { return errors.New("down") }, nil, true},
		{"the view cannot be read", func(path string, out any) error {
			if path == "/api/v1/tenant/members" {
				return dir("", []string{})(path, out)
			}
			return errors.New("down")
		}, nil, true},
	}

	for _, c := range cases {
		got, err := adminsFrom(c.get, Env{DataDir: t.TempDir()}, "chan")
		if (err != nil) != c.error || !slices.Equal(got, c.want) {
			t.Errorf("%s: %v %v, want %v", c.name, got, err, c.want)
		}
	}

	// A view longer than parley reads counts no owner, and still the admins.
	endless := func(path string, out any) error {
		if path == "/api/v1/tenant/members" {
			return dir("", []string{})(path, out)
		}
		return json.Unmarshal([]byte(`{"items":[{"namespace":"x","owner":"`+adHolder+`"}],"next":"more"}`), out)
	}
	if got, err := adminsFrom(endless, Env{DataDir: t.TempDir()}, "chan"); err != nil || !slices.Equal(got, []string{adAdmin}) {
		t.Errorf("endless view: %v %v", got, err)
	}
}

// The set is kept for adminTTL. A failed read uses the last set; with none
// it is not read (fail closed); and the directory is not asked again until
// adminRetry has passed.
func TestTheAdminSetIsKeptAndFailsClosed(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	calls := 0
	answer := []string{adAdmin}
	var fail error
	old := fetchAdmins
	fetchAdmins = func(context.Context, Env, string) ([]string, error) {
		calls++
		return answer, fail
	}
	t.Cleanup(func() { fetchAdmins = old })

	fail = errors.New("directory down")
	if names, read := readChannelAdmins(context.Background(), env, "chan"); read || names != nil || calls != 1 {
		t.Fatalf("no set and no directory: %v %v (%d calls)", names, read, calls)
	}
	if _, read := readChannelAdmins(context.Background(), env, "chan"); read || calls != 1 {
		t.Fatalf("asked again before adminRetry: %d calls", calls)
	}

	oldRetry := adminRetry
	adminRetry = 0
	t.Cleanup(func() { adminRetry = oldRetry })
	fail = nil
	if names, read := readChannelAdmins(context.Background(), env, "chan"); !read || !slices.Equal(names, answer) || calls != 2 {
		t.Fatalf("first read: %v %v (%d calls)", names, read, calls)
	}
	if _, read := readChannelAdmins(context.Background(), env, "chan"); !read || calls != 2 {
		t.Fatalf("read again inside adminTTL: %d calls", calls)
	}

	oldTTL := adminTTL
	adminTTL = -time.Second
	t.Cleanup(func() { adminTTL = oldTTL })
	fail = errors.New("directory down")
	if names, read := readChannelAdmins(context.Background(), env, "chan"); !read || !slices.Equal(names, answer) || calls != 3 {
		t.Fatalf("a failed read keeps the last set: %v %v (%d calls)", names, read, calls)
	}

	// With no data dir nothing is kept.
	fail = nil
	if names, read := readChannelAdmins(context.Background(), Env{}, "chan"); !read || !slices.Equal(names, answer) {
		t.Fatalf("no data dir: %v %v", names, read)
	}

	// adminLookup reads at most once.
	n := 0
	channelAdmins = func(context.Context, Env, string) ([]string, bool) { n++; return answer, true }
	t.Cleanup(func() { channelAdmins = readChannelAdmins })
	look := adminLookup(context.Background(), env, "chan")
	look()
	look()
	if n != 1 {
		t.Fatalf("adminLookup read %d times", n)
	}
}
