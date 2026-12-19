package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/store"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// mergeAsk is an ask_merge with the test action.
func mergeAsk() event.Event {
	return askRow(event.KindPostAskMerge, `{"text":"Merge?","action":`+testActionJSON+`}`)
}

// decisionWith is a decision with the action and the time of the gateway.
func decisionWith(id, decision, action, extra string, at time.Time) event.Event {
	e := decisionRow(decision, "post.ask_merge", `,"action":`+action+`,"decided_at":"`+at.UTC().Format(gate.DecidedAtLayout)+`"`+extra)
	e.ID, e.TSMs = id, at.UnixMilli()
	return e
}

func TestApproveCheckTheAction(t *testing.T) {
	at := testNow.Add(-time.Minute)
	yes := decisionWith("01D1", "approved", testActionJSON, "", at)
	revoke := decisionWith("01D2", "revoked", testActionJSON, "", at.Add(10*time.Second))
	refuse := decisionWith("01D3", "refused", testActionJSON, `,"reason":"not\nthis week"`, at)
	otherPR := strings.Replace(testActionJSON, `"pr":42`, `"pr":43`, 1)

	for _, c := range []struct {
		name string
		rows []approvalRow
		exit int
		line string
	}{
		{"approved with the action", rowsOf(mergeAsk(), yes), 0, "approved: dana approved"},
		{"a revoke after the approval wins", rowsOf(mergeAsk(), yes, revoke), 1, "revoked: dana revoked the approval of"},
		{"a revoke before the approval wins", rowsOf(mergeAsk(), revoke, yes), 1, "revoked:"},
		{"a refusal with a reason", rowsOf(mergeAsk(), refuse), 1, "(reason: not this week). Do not act."},
		{"a decision with another action", rowsOf(mergeAsk(), decisionWith("01D1", "approved", otherPR, "", at)), 2, "does not carry the action"},
		{"a decision with no action", rowsOf(mergeAsk(), decisionRow("approved", "post.ask_merge", "")), 2, "does not carry the action"},
		{"a question whose action cannot be read", rowsOf(askRow(event.KindPostAskMerge, `{"text":"x","action":{"Kind":"merge"}}`), yes), 2, "question's action cannot be read"},
	} {
		got := check(c.rows, "merge", knownGW)
		wantExit(t, c.name, got, c.exit)
		if !strings.Contains(got.Line, c.line) {
			t.Errorf("%s: %q, want %q", c.name, got.Line, c.line)
		}
	}
}

func TestJudgeEvidence(t *testing.T) {
	at := testNow.Add(-time.Minute)
	rows := []event.Event{mergeAsk(), decisionWith("01D1", "approved", testActionJSON, "", at)}
	w := GateWho{Slug: testSlug, Gateway: testGW, Me: testMe, Session: testAsker, Now: testNow}
	ev := JudgeEvidence(rows, testQ, gate.Merge, w)
	if !ev.Approved || ev.QuestionKind != "post.ask_merge" || ev.QuestionSession != testAsker ||
		ev.DecidedAt != at.UTC().Format(gate.DecidedAtLayout) || ev.DecisionTSMs != at.UnixMilli() {
		t.Fatalf("%+v", ev)
	}

	asked, err1 := gate.ParseAction(ev.QuestionAction)
	decided, err2 := gate.ParseAction(ev.DecisionAction)
	if err1 != nil || err2 != nil || !asked.Equal(decided) || asked.PR != 42 {
		t.Fatalf("%+v %v %+v %v", asked, err1, decided, err2)
	}

	if ev := JudgeEvidence(rows, "01NONE", gate.Merge, w); ev.Approved || ev.QuestionKind != "" {
		t.Fatalf("no question: %+v", ev)
	}
}

// approvedMerge is a real channel (a file store) with an ask_merge posted
// with --action and an approval of the pinned gateway a minute old. It
// answers the env of the session that asked, and the question id.
func approvedMerge(t *testing.T) (Env, string) {
	t.Helper()
	ctx := context.Background()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir := t.TempDir()
	f, _ := identityfile.Generate("alice")
	_ = identityfile.Write(filepath.Join(dir, "identity"), f)
	env := Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Session: "alice-session-0001"}
	memberStamp = func(Env) string { return "alice" }
	t.Cleanup(func() { memberStamp = nil })

	var out bytes.Buffer
	if err := CreateShared(ctx, env, "platform", "", nil, &out); err != nil {
		t.Fatal(err)
	}

	if err := Post(ctx, env, "platform", "ask_merge", "Merge acme/app #42?", "", "", nil, &out, WithAction(testAction)); err != nil {
		t.Fatal(err)
	}

	if _, _, err := PinGateway(ctx, env, dirOf(svc(testGW))); err != nil {
		t.Fatal(err)
	}

	posts, _, _ := ReadPosts(ctx, env, "platform", 0, 80)
	q := posts[0]
	st, _ := StoreFromEnv(env)
	cid, _ := resolveShared(ctx, env, st, "platform")
	at := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	slack := fmt.Sprintf(`{"decision":"approved","question":%q,"question_kind":"post.ask_merge","position":%d,"member":"dana","action":%s,"decided_at":%q}`,
		q.ID, q.Pos, testActionJSON, at.UTC().Format(gate.DecidedAtLayout))
	e := event.Event{
		ID: event.NewID(), TSMs: at.UnixMilli(), Source: event.SourceProduct, Kind: event.KindPostDecision,
		Identity: testGW, By: testGW, To: q.Session, ReplyTo: q.ID, ParentID: q.ID, Thread: q.ID, Content: []byte(`{"text":"ok","slack":` + slack + `}`),
	}
	if _, err := conversation.Attach(st, cid).Append(ctx, true, e); err != nil {
		t.Fatal(err)
	}

	return env, q.ID
}

// The adapter reads a real channel (a file store): a question posted with
// --action, a decision of the pinned gateway, and the gate allows the
// merge once.
func TestGateApprovalsReadsTheChannel(t *testing.T) {
	ctx := context.Background()
	env, qid := approvedMerge(t)
	dir := env.DataDir
	deps := gate.Deps{Approvals: GateApprovals{Env: env}, Marker: gate.FileMarker{Dir: filepath.Join(dir, "approvals-used"), Now: time.Now}, Recorder: GateApprovals{Env: env}, Repos: gate.FakeRepos{}}
	line := "PARLEY_APPROVAL=" + qid + " PARLEY_CHANNEL=platform gh pr merge 42 -R acme/app --squash --match-head-commit " + testHead
	req := gate.Request{Line: line, Session: env.Session, Now: time.Now()}
	if r := gate.Check(ctx, req, deps); !r.Allow {
		t.Fatalf("%+v", r)
	}

	if r := gate.Check(ctx, req, deps); r.Allow || !strings.Contains(r.Reason, "used before") {
		t.Fatalf("the second use: %+v", r)
	}

	// The use is in the channel: with the file on this machine deleted, the
	// approval stays used (review M3).
	if err := os.RemoveAll(filepath.Join(dir, "approvals-used")); err != nil {
		t.Fatal(err)
	}

	if r := gate.Check(ctx, req, deps); r.Allow || !strings.Contains(r.Reason, "the channel holds the record") {
		t.Fatalf("after the file was deleted: %+v", r)
	}

	posts, _, _ := ReadPosts(ctx, env, "platform", 0, 80)
	if last := posts[len(posts)-1]; last.Kind != "status" || !strings.Contains(last.Text, "used the approval of "+qid) {
		t.Fatalf("the record: %+v", last)
	}

	approvalStore = func(Env) (store.Store, error) { return nil, errors.New("no store") }
	defer func() { approvalStore = StoreFromEnv }()
	if _, err := (GateApprovals{Env: env}).Evidence(ctx, "platform", qid, gate.Merge); err == nil {
		t.Fatal("a store that cannot open gave evidence")
	}
}

// brokenStore is a store whose Head or Scan fails.
type brokenStore struct {
	store.Store
	head, scan bool
}

func (b brokenStore) Head(ctx context.Context, ns string) (store.Position, error) {
	if b.head {
		return 0, errors.New("head broke")
	}

	return b.Store.Head(ctx, ns)
}

func (b brokenStore) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	if !b.scan {
		return b.Store.Scan(ctx, ns, from, to)
	}

	return func(yield func(event.Event, error) bool) {
		yield(event.Event{}, errors.New("scan broke"))
	}
}

// A channel whose head or rows cannot be read gives no evidence: the gate
// denies with exit 2, and `parley approve check` is not a yes (review 4,
// L5). With the store whole again, the same approval passes, so the deny
// came from the error.
func TestGateDeniesWhenTheChannelCannotBeRead(t *testing.T) {
	ctx := context.Background()
	env, qid := approvedMerge(t)
	deps := gate.Deps{Approvals: GateApprovals{Env: env}, Marker: &gate.FakeMarker{}, Recorder: GateApprovals{Env: env}, Repos: gate.FakeRepos{}}
	line := "PARLEY_APPROVAL=" + qid + " PARLEY_CHANNEL=platform gh pr merge 42 -R acme/app --squash --match-head-commit " + testHead
	req := gate.Request{Line: line, Session: env.Session, Now: time.Now()}
	defer func() { approvalStore = StoreFromEnv }()

	for _, c := range []struct {
		name       string
		head, scan bool
		want       string
	}{
		{"head", true, false, "head broke"},
		{"scan", false, true, "scan broke"},
	} {
		approvalStore = func(e Env) (store.Store, error) {
			st, err := StoreFromEnv(e)
			return brokenStore{Store: st, head: c.head, scan: c.scan}, err
		}

		if r := gate.Check(ctx, req, deps); r.Allow || r.Exit != gate.ExitError || !strings.Contains(r.Reason, c.want) {
			t.Fatalf("%s: %+v", c.name, r)
		}

		var w bytes.Buffer
		if code, err := CheckApproval(ctx, env, "platform", qid, "merge", &w); code == ApproveYes || err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("approve check, %s: %d %v %q", c.name, code, err, w.String())
		}
	}

	approvalStore = StoreFromEnv
	if r := gate.Check(ctx, req, deps); !r.Allow {
		t.Fatalf("with the store whole: %+v", r)
	}
}
