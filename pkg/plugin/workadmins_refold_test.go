package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
)

const adNext = "acct-next-7a8b"

func adEvent(id string, kind event.Kind, who, parent string, content map[string]any) event.Event {
	content["text"] = "x"
	return event.Event{ID: id, Kind: kind, Identity: who, By: who, ParentID: parent, ReplyTo: parent, Content: adContent(content)}
}

func adLog(names []string, read bool) *workLog {
	l := newWorkLog()
	l.AdminLookup = func() ([]string, bool) { return names, read }
	return l
}

func adFor(outcome string) map[string]any {
	return map[string]any{"for": adHolder, "evidence": "left the team", "outcome": outcome}
}

// Work that its holder finished stays finished with the holder's own
// outcome, whether an admin's close of the claim counts or not: the closer
// is an admin or not, the set was read or not, and the admin's close came
// before or after. Nobody has claimed the work in between.
func TestTheHoldersCloseDecidesWhetherOrNotTheAdminsCounts(t *testing.T) {
	sets := []struct {
		name  string
		names []string
		read  bool
	}{
		{"an admin", []string{adAdmin}, true},
		{"not an admin", []string{adOther}, true},
		{"the set was not read", nil, false},
	}

	for _, unprompted := range []bool{false, true} {
		for _, adminOutcome := range []string{OutcomeResolved, OutcomeHandedOver, OutcomeDropped} {
			for _, order := range []string{"before", "after"} {
				for _, set := range sets {
					t.Run(fmt.Sprintf("unprompted %v/%s/%s/%s", unprompted, adminOutcome, order, set.name), func(t *testing.T) {
						l := adLog(set.names, set.read)
						root, claim := "REQ", "CLM"
						if unprompted {
							root = claim
							l.Apply(adEvent(claim, event.KindPostClaim, adHolder, "", map[string]any{"subject": "s"}), 1)
						} else {
							l.Apply(adEvent(root, event.KindPostRequest, adOther, "", map[string]any{}), 1)
							l.Apply(adEvent(claim, event.KindPostClaim, adHolder, root, map[string]any{}), 2)
						}
						admin := adEvent("ADM", event.KindPostClose, adAdmin, claim, adFor(adminOutcome))
						own := adEvent("OWN", event.KindPostClose, adHolder, claim, map[string]any{"outcome": OutcomeResolved, "shipped_in": "v1.2.3"})
						rows := []event.Event{admin, own}
						if order == "after" {
							rows = []event.Event{own, admin}
						}
						for i, e := range rows {
							l.Apply(e, int64(3+i))
						}

						item := l.Items[root]
						if got := describeState(Env{}, item); got != "closed, resolved" || item.ShippedIn != "v1.2.3" || (item.HoldID != adHolder && item.HoldID != "") {
							t.Fatalf("%q shipped in %q, held by %s: %v", got, item.ShippedIn, item.HoldID, l.Effects)
						}
					})
				}
			}
		}
	}
}

// What the holder of an ended claim can still do in the fold, and what not.
func TestAnEndedClaimGivesItsHolderOnlyTheResult(t *testing.T) {
	board := func(adminOutcome string, rows ...event.Event) (*workLog, *WorkItem) {
		l := adLog([]string{adAdmin}, true)
		l.Apply(adEvent("REQ", event.KindPostRequest, adOther, "", map[string]any{}), 1)
		l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "REQ", map[string]any{}), 2)
		l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(adminOutcome)), 3)
		for i, e := range rows {
			l.Apply(e, int64(4+i))
		}
		return l, l.Items["REQ"]
	}
	own := func(id, outcome string) event.Event {
		return adEvent(id, event.KindPostClose, adHolder, "CLM", map[string]any{"outcome": outcome})
	}
	next := adEvent("NXT", event.KindPostClaim, adNext, "REQ", map[string]any{})

	// Before another claim, the holder's outcome stands, also a give-back,
	// and nothing of the admin's close stays.
	withShip := adFor(OutcomeResolved)
	withShip["shipped_in"] = "v9"
	l, item := board(OutcomeResolved, own("O1", OutcomeHandedOver))
	if item.State != WorkOpen || describeState(Env{}, item) != "open again (handed_over)" || item.Ended != nil {
		t.Fatalf("a give-back: %q %v", describeState(Env{}, item), l.Effects)
	}

	l = adLog([]string{adAdmin}, true)
	l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "", map[string]any{"subject": "s"}), 1)
	l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", withShip), 2)
	if l.Items["CLM"].ShippedIn != "v9" {
		t.Fatalf("setup: shipped in %q", l.Items["CLM"].ShippedIn)
	}
	l.Apply(own("O1", OutcomeDropped), 3)
	if item := l.Items["CLM"]; item.State != WorkClosed || item.Outcome != OutcomeDropped || item.ShippedIn != "" {
		t.Fatalf("dropped by its holder: %+v", item)
	}

	// After another claim, no outcome takes the work from its next holder,
	// and none closes it once that holder gave it back.
	back := adEvent("BCK", event.KindPostClose, adNext, "NXT", map[string]any{"outcome": OutcomeHandedOver})
	for _, outcome := range []string{OutcomeResolved, OutcomeHandedOver, OutcomeDropped} {
		if l, item = board(OutcomeHandedOver, next, own("O1", outcome)); item.State != WorkClaimed || item.HoldID != adNext || !strings.Contains(l.Effects["O1"], "no longer holds") {
			t.Fatalf("%s took the work from its next holder: %+v %q", outcome, item, l.Effects["O1"])
		}
		if _, item = board(OutcomeHandedOver, next, back, own("O1", outcome)); item.State != WorkOpen {
			t.Fatalf("%s after the next holder gave it back: %+v", outcome, item)
		}
	}

	// An admin who gave back unprompted work: its next holder keeps it too.
	l = adLog([]string{adAdmin}, true)
	l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "", map[string]any{}), 1)
	l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeHandedOver)), 2)
	l.Apply(adEvent("NXT", event.KindPostClaim, adNext, "CLM", map[string]any{}), 3)
	l.Apply(own("O1", OutcomeDropped), 4)
	if item := l.Items["CLM"]; item.State != WorkClaimed || item.HoldID != adNext {
		t.Fatalf("unprompted work was taken from its next holder: %+v", item)
	}

	// Work the next holder finished keeps that holder's result.
	done := adEvent("DON", event.KindPostClose, adNext, "NXT", map[string]any{"outcome": OutcomeResolved, "shipped_in": "v2"})
	if _, item = board(OutcomeHandedOver, next, done, own("O1", OutcomeResolved)); item.ShippedIn != "v2" || item.HoldID != adNext {
		t.Fatalf("the next holder's result: %+v", item)
	}

	// An earlier claim of the same holder decides nothing.
	l = adLog([]string{adAdmin}, true)
	for i, e := range []event.Event{
		adEvent("REQ", event.KindPostRequest, adOther, "", map[string]any{}),
		adEvent("CL1", event.KindPostClaim, adHolder, "REQ", map[string]any{}),
		adEvent("BCK", event.KindPostClose, adHolder, "CL1", map[string]any{"outcome": OutcomeHandedOver}),
		adEvent("CLM", event.KindPostClaim, adHolder, "REQ", map[string]any{}),
		adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeHandedOver)),
		adEvent("OLD", event.KindPostClose, adHolder, "CL1", map[string]any{"outcome": OutcomeResolved}),
	} {
		l.Apply(e, int64(i+1))
	}
	if item = l.Items["REQ"]; item.State != WorkOpen || item.ClosedBy != adAdmin {
		t.Fatalf("an earlier claim decided: %+v", item)
	}

	// Nobody else decides, and the holder decides once.
	other := adEvent("OTH", event.KindPostClose, adOther, "CLM", map[string]any{"outcome": OutcomeResolved})
	if _, item = board(OutcomeHandedOver, other); item.State != WorkOpen {
		t.Fatalf("someone else decided: %+v", item)
	}
	if _, item = board(OutcomeHandedOver, own("O1", OutcomeResolved), own("O2", OutcomeHandedOver)); item.State != WorkClosed {
		t.Fatalf("the holder decided twice: %+v", item)
	}
	if _, item = board(OutcomeResolved, own("O1", OutcomeHandedOver), own("O2", OutcomeResolved)); item.State != WorkOpen {
		t.Fatalf("the holder gave it back, and then decided again: %+v", item)
	}
}

// The marks of an admin's close are for that close: they go when someone
// else closes the work later, on each way to close it.
func TestTheMarksOfAnAdminsCloseEndWithTheNextClose(t *testing.T) {
	for _, c := range []struct {
		name, root string
		last       event.Event
	}{
		{"the starter ends unprompted work", "CLM", adEvent("X", event.KindPostClose, adHolder, "CLM", map[string]any{"outcome": OutcomeResolved})},
		{"the requester closes the request", "REQ", adEvent("X", event.KindPostClose, adOther, "REQ", map[string]any{"outcome": OutcomeResolved})},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := adLog([]string{adAdmin}, true)
			parent := ""
			if c.root == "REQ" {
				parent = "REQ"
				l.Apply(adEvent("REQ", event.KindPostRequest, adOther, "", map[string]any{}), 1)
			}
			l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, parent, map[string]any{}), 2)
			l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeHandedOver)), 3)
			l.Apply(c.last, 4)
			if got := describeState(Env{}, l.Items[c.root]); got != "closed, resolved" {
				t.Fatalf("board: %q", got)
			}
		})
	}

	// A refused close leaves its reason only while the claim holds.
	l, item := adBoard(nil, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeResolved, nil)
	if item.Refused == "" {
		t.Fatal("setup: no reason on the board")
	}
	l.Apply(adEvent("OWN", event.KindPostClose, adHolder, item.ClaimID, map[string]any{"outcome": OutcomeHandedOver}), 4)
	if item.Refused != "" {
		t.Fatalf("the reason stayed: %q", item.Refused)
	}
}

// The order of the checks, the spelling of the holder, and a long name.
func TestTheChecksOfACloseForAHolder(t *testing.T) {
	l := adLog([]string{adAdmin}, true)
	l.Apply(adEvent("REQ", event.KindPostRequest, adOther, "", map[string]any{}), 1)
	l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "REQ", map[string]any{}), 2)
	l.Apply(adEvent("BCK", event.KindPostClose, adHolder, "CLM", map[string]any{"outcome": OutcomeHandedOver}), 3)
	l.Apply(adEvent("NXT", event.KindPostClaim, adNext, "REQ", map[string]any{}), 4)
	l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeResolved)), 5)
	if item := l.Items["REQ"]; item.State != WorkClaimed || item.HoldID != adNext || l.ForCloses != 0 || !strings.Contains(l.Effects["ADM"], "no longer holds") {
		t.Fatalf("a close on a claim that ended: %+v %q", item, l.Effects["ADM"])
	}

	_, item := adBoard([]string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeResolved, map[string]any{"for": strings.ToUpper(adHolder), "evidence": "e"})
	if item.State != WorkClosed || item.ClosedFor != adHolder {
		t.Fatalf("the holder in another case: %s for %q", item.State, item.ClosedFor)
	}

	l, _ = adBoard([]string{adAdmin}, true, event.Event{Identity: adAdmin, By: adAdmin}, OutcomeResolved, map[string]any{"for": strings.Repeat("y", 5000), "evidence": "e"})
	if n := len(l.Effects["01JCLS0000000000000000000D"]); n > 1000 {
		t.Fatalf("a refusal of %d bytes", n)
	}
}

// appendRow stores e in "issues" as another client writes it, with no check.
func appendRow(t *testing.T, env Env, parent string, content map[string]any) {
	t.Helper()
	st, _ := StoreFromEnv(env)
	e := event.Event{ID: event.NewID(), TSMs: time.Now().UnixMilli(), Source: event.SourceProduct, Kind: event.KindPostClose,
		Identity: authorOf(env), By: authorOf(env), SessionID: env.Session, ParentID: parent, ReplyTo: parent, Content: adContent(content)}
	if _, err := conversation.Attach(st, mustID(t, env, "issues")).Append(context.Background(), false, e); err != nil {
		t.Fatal(err)
	}
}

// A refused close for a holder does not make later folds start again, for
// each reason it is refused before the set is asked.
func TestARefusedCloseForAHolderDoesNotFoldTheBoardAgain(t *testing.T) {
	for name, content := range map[string]map[string]any{
		"the wrong holder": {"for": "nobody", "evidence": "e", "outcome": OutcomeResolved},
		"no evidence":      {"for": "", "outcome": OutcomeResolved},
	} {
		t.Run(name, func(t *testing.T) {
			_, b, o := workSessions(t)
			stubAdmins(t, []string{adAdmin}, true)
			claim, _ := post(t, b, "claim", "the member row", "", WithSubject("member-row"))
			if content["for"] == "" {
				content["for"] = authorOf(b)
			}
			appendRow(t, o, claim, content)

			again := 0
			report := func(ev ReindexEvent) {
				if ev.Phase == ReindexDone && ev.Reason == reindexAdmins {
					again++
				}
			}
			for range 4 {
				listWorkReporting(t, b, report)
			}
			if again != 0 {
				t.Fatalf("%d of 4 folds started again", again)
			}
		})
	}
}

// Through the store and the cache: a close that did not count when it was
// written counts later, for both causes, and the finished work stays
// finished. A claim that is still open does close then.
func TestFinishedWorkStaysFinishedWhenTheSetChanges(t *testing.T) {
	for _, first := range []struct {
		name  string
		names []string
		read  bool
	}{{"the writer becomes an admin", []string{adAdmin}, true}, {"the directory can be read again", nil, false}} {
		t.Run(first.name, func(t *testing.T) {
			_, b, o := workSessions(t)
			handle(t, b, "builder")
			handle(t, o, "lead")
			memberStamp = authorOf
			t.Cleanup(func() { memberStamp = nil })
			stubAdmins(t, first.names, first.read)

			finished, _ := post(t, b, "claim", "mine", "", WithSubject("one"))
			open, _ := post(t, b, "claim", "also mine", "", WithSubject("two"))
			for _, c := range []string{finished, open} {
				appendRow(t, o, c, map[string]any{"text": "x", "for": authorOf(b), "evidence": "e", "outcome": OutcomeResolved})
			}
			post(t, b, "close", "done", finished, WithOutcome(OutcomeResolved), WithInitiative("v1.2.3", "", "", nil))
			if got := listWork(t, b, true); !strings.Contains(got, "closed, resolved · shipped in v1.2.3") || !strings.Contains(got, "was refused") {
				t.Fatalf("setup:\n%s", got)
			}

			stubAdmins(t, []string{authorOf(o)}, true)
			got := listWork(t, b, true)
			if !strings.Contains(got, "closed, resolved · shipped in v1.2.3") {
				t.Fatalf("finished work changed:\n%s", got)
			}
			if !strings.Contains(got, "closed, resolved, by "+authorOf(o)+" for "+authorOf(b)) {
				t.Fatalf("the close of the open claim does not count:\n%s", got)
			}

			// parley does not write a close on a claim an admin ended.
			if err := postErr(b, "close", "done", open, WithOutcome(OutcomeHandedOver)); err == nil || !strings.Contains(err.Error(), "no longer holds the work") {
				t.Fatalf("a close on an ended claim was written: %v", err)
			}
		})
	}
}

// An empty set that was read is not the same as no set: the board says the
// reason that is true now.
func TestAnEmptySetIsNotAnUnreadSet(t *testing.T) {
	_, b, o := workSessions(t)
	memberStamp = authorOf
	t.Cleanup(func() { memberStamp = nil })
	claim, _ := post(t, b, "claim", "mine", "", WithSubject("one"))
	appendRow(t, o, claim, map[string]any{"for": authorOf(b), "evidence": "e", "outcome": OutcomeResolved})

	stubAdmins(t, nil, false)
	if got := listWork(t, b, true); !strings.Contains(got, "could not be read from the directory") {
		t.Fatalf("no set:\n%s", got)
	}
	stubAdmins(t, nil, true)
	if got := listWork(t, b, true); !strings.Contains(got, "is not a channel owner or tenant admin") {
		t.Fatalf("an empty set:\n%s", got)
	}
}

// parley reads 20 pages of the access view and no more, as the design says.
func TestTheOwnerIsReadFromTheFirstPagesOnly(t *testing.T) {
	for _, c := range []struct {
		page int
		want []string
	}{{20, []string{adHolder}}, {21, nil}} {
		n := 0
		get := func(path string, out any) error {
			if path == "/api/v1/tenant/members" {
				return json.Unmarshal([]byte(`{"members":[{"username":"`+adHolder+`","kind":"person"}]}`), out)
			}
			n++
			ns := "another"
			if n == c.page {
				ns = "chan"
			}
			return json.Unmarshal([]byte(fmt.Sprintf(`{"items":[{"namespace":%q,"owner":%q}],"next":"c%d"}`, ns, adHolder, n)), out)
		}
		names, err := adminsFrom(get, Env{DataDir: t.TempDir()}, "chan")
		if err != nil || !slices.Equal(names, c.want) || n > 20 {
			t.Errorf("owner on page %d: %v %v after %d pages, want %v", c.page, names, err, n, c.want)
		}
	}
}

// Names in a cache file with no read time are not a set.
func TestACachedSetWithNoReadTimeIsNoSet(t *testing.T) {
	env := Env{DataDir: t.TempDir()}
	old := fetchAdmins
	fetchAdmins = func(context.Context, Env, string) ([]string, error) { return nil, errors.New("down") }
	t.Cleanup(func() { fetchAdmins = old })
	if err := os.MkdirAll(filepath.Dir(adminCachePath(env, "chan")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adminCachePath(env, "chan"), []byte(`{"names":["x"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if names, read := readChannelAdmins(context.Background(), env, "chan"); read || names != nil {
		t.Fatalf("%v %v", names, read)
	}
}

// The set comes from the directory over HTTP, with the acting token; a
// refusal of the token or of a route is an error, never an empty set.
func TestTheSetIsReadFromTheDirectoryWithTheActingToken(t *testing.T) {
	profileWorld(t)
	acting := fakeJWT(t, map[string]any{"sub": "demo.alice", "tenant": "demo"})
	refuse, asked := "", 0
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch {
		case r.URL.Path == refuse, r.URL.Path != "/auth/token" && r.Header.Get("Authorization") != "Bearer "+acting:
			http.Error(w, `{"error":"no"}`, http.StatusForbidden)
		case r.URL.Path == "/auth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{"token": acting, "expires_in": 120})
		case r.URL.Path == "/api/v1/tenant/members":
			fmt.Fprintf(w, `{"members":[{"username":%q,"kind":"person","is_admin":true},{"username":%q,"kind":"person"}]}`, adAdmin, adHolder)
		case r.URL.Path == "/api/v1/tenant/access/seat":
			fmt.Fprintf(w, `{"items":[{"namespace":"chan","owner":%q}]}`, adHolder)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(dir.Close)

	self := filepath.Join(t.TempDir(), "parley")
	if err := os.WriteFile(self, []byte("#!/bin/sh\necho x.y.z\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	signedIn := func() Env {
		env := EnvFromProcess()
		env.Self = self
		return env
	}

	paths := oidcProfile(t, "sso", dir.URL)
	if _, err := fetchChannelAdmins(context.Background(), signedIn(), "chan"); err == nil || asked != 0 {
		t.Fatalf("with no sign-in: %v after %d requests", err, asked)
	}

	signIn(t, paths, "subject-1", "x.y.z", time.Now().Add(time.Hour), "r")
	names, err := fetchChannelAdmins(context.Background(), signedIn(), "chan")
	if err != nil || !slices.Equal(names, []string{adAdmin, adHolder}) {
		t.Fatalf("%v %v", names, err)
	}

	for _, refuse = range []string{"/api/v1/tenant/members", "/api/v1/tenant/access/seat"} {
		if names, err := fetchChannelAdmins(context.Background(), signedIn(), "chan"); err == nil || names != nil {
			t.Fatalf("%s refused: %v %v", refuse, names, err)
		}
	}
}

// The closes that change nothing, after an admin gave the work back or
// closed it: the starter hands over open work, and a request is closed twice.
func TestClosesThatChangeNothingAfterAnAdminsClose(t *testing.T) {
	l := adLog([]string{adAdmin}, true)
	l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "", map[string]any{}), 1)
	l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeHandedOver)), 2)
	l.Apply(adEvent("X", event.KindPostClose, adHolder, "CLM", map[string]any{"outcome": OutcomeHandedOver}), 3)
	if item := l.Items["CLM"]; item.State != WorkOpen || item.ClosedBy != adAdmin || !strings.Contains(l.Effects["X"], "already open") {
		t.Fatalf("%+v %q", item, l.Effects["X"])
	}

	l = adLog([]string{adAdmin}, true)
	l.Apply(adEvent("REQ", event.KindPostRequest, adOther, "", map[string]any{}), 1)
	l.Apply(adEvent("CLM", event.KindPostClaim, adHolder, "REQ", map[string]any{}), 2)
	l.Apply(adEvent("ADM", event.KindPostClose, adAdmin, "CLM", adFor(OutcomeResolved)), 3)
	l.Apply(adEvent("X", event.KindPostClose, adOther, "REQ", map[string]any{"outcome": OutcomeDropped}), 4)
	if item := l.Items["REQ"]; item.Outcome != OutcomeResolved || item.ClosedBy != adAdmin || !strings.Contains(l.Effects["X"], "already closed") {
		t.Fatalf("%+v %q", item, l.Effects["X"])
	}
}
