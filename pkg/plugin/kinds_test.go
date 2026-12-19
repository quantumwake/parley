package plugin

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// askRow is a question of the new form: the kind names the permission.
func askRow(k event.Kind, content string) event.Event {
	return qRow(func(e *event.Event) { e.Kind, e.Tags, e.Content = k, nil, []byte(content) })
}

// decisionRow is the gateway's answer in the new form.
func decisionRow(decision, questionKind, extra string) event.Event {
	s := `{"decision":"` + decision + `","question":"` + testQ + `","question_kind":"` + questionKind + `","member":"dana","user":"U07DANA","position":0` + extra + `}`
	return aRow(s, func(e *event.Event) { e.Kind = event.KindPostDecision })
}

const plainAsk = `{"text":"Merge acme/app #42 at 154bec2?"}`

func TestApproveCheckTheNewKinds(t *testing.T) {
	ask := askRow(event.KindPostAskMerge, plainAsk)
	yes := decisionRow("approved", "post.ask_merge", "")
	with := func(e event.Event, mut func(*event.Event)) event.Event { mut(&e); return e }

	for _, c := range []struct {
		name  string
		rows  []approvalRow
		needs string
		exit  int
	}{
		{"a true yes", rowsOf(ask, yes), "merge", 0},
		{"a true no", rowsOf(ask, decisionRow("refused", "post.ask_merge", "")), "merge", 1},
		{"the caller does not say merge", rowsOf(ask, yes), "", 2},
		{"the caller says another permission", rowsOf(ask, yes), "release", 2},
		{"a decision for another kind", rowsOf(ask, decisionRow("approved", "post.ask_approval", "")), "merge", 2},
		{"a decision with no question kind", rowsOf(ask, aRow(slackAnswer("approved", "merge", "0"), func(e *event.Event) { e.Kind = event.KindPostDecision })), "merge", 2},
		{"a short question kind", rowsOf(ask, decisionRow("approved", "ask_merge", "")), "merge", 2},
		{"needs that agree", rowsOf(ask, decisionRow("approved", "post.ask_merge", `,"needs":"merge"`)), "merge", 0},
		{"needs that do not agree", rowsOf(ask, decisionRow("approved", "post.ask_merge", `,"needs":"release"`)), "merge", 2},
		{"a question kind that stands twice", rowsOf(ask, decisionRow("approved", "post.ask_approval", `,"question_kind":"post.ask_merge"`)), "merge", 2},
		{"a decision of this seat", rowsOf(ask, with(yes, func(e *event.Event) { e.By = testMe })), "merge", 2},
		{"a decision with an act", rowsOf(ask, with(yes, func(e *event.Event) { e.Act = "x" })), "merge", 2},
		{"a decision for another session", rowsOf(ask, with(yes, func(e *event.Event) { e.To = "other" })), "merge", 2},
		{"a decision for another position", rowsOf(askRow(event.KindPostComment, plainAsk), with(ask, func(e *event.Event) { e.ID = "01X" }), yes), "merge", 2},
		{"a choice with the name approved", rowsOf(ask, decisionRow("chosen", "post.ask_merge", `,"choice":"approved"`)), "merge", 2},
		{"an instruction is not a decision", rowsOf(ask, with(yes, func(e *event.Event) { e.Kind = event.KindPostInstruct })), "merge", 2},
		{"an unknown ask", rowsOf(askRow("post.ask_deploy", plainAsk), decisionRow("approved", "post.ask_deploy", "")), "", 2},
		{"an ask whose needs says something else", rowsOf(askRow(event.KindPostAskApproval, `{"text":"x","needs":"merge"}`), decisionRow("approved", "post.ask_approval", "")), "", 2},
		{"a usual approval", rowsOf(askRow(event.KindPostAskApproval, plainAsk), decisionRow("approved", "post.ask_approval", "")), "", 0},
		{"a usual approval is not a merge", rowsOf(askRow(event.KindPostAskApproval, plainAsk), decisionRow("approved", "post.ask_approval", "")), "merge", 2},

		// A new parley with an older gateway, until the gateway writes decisions.
		{"a new question, an old answer", rowsOf(ask, goodAnswer()), "merge", 0},
		{"a new question, an old answer with no needs", rowsOf(ask, aRow(slackAnswer("approved", "", "0"), nil)), "merge", 2},
		{"a new usual question, an old answer", rowsOf(askRow(event.KindPostAskApproval, plainAsk), aRow(slackAnswer("approved", "", "0"), nil)), "", 0},

		// An older question with a new gateway.
		{"an old question, a decision", rowsOf(askRow(event.KindPostQuestion, plainAsk), decisionRow("approved", "post.question", "")), "", 0},
		{"an old question with needs, a decision with them", rowsOf(qRow(nil), decisionRow("approved", "post.question", `,"needs":"merge"`)), "merge", 0},
		{"an old question with needs, a decision without them", rowsOf(qRow(nil), decisionRow("approved", "post.question", "")), "merge", 2},

		{"an old yes and a new no", rowsOf(ask, goodAnswer(), decisionRow("refused", "post.ask_merge", "")), "merge", 2},
	} {
		wantExit(t, c.name, check(c.rows, c.needs, knownGW), c.exit)
	}

	for kind, word := range map[event.Kind]string{event.KindPostAskRelease: "release", event.KindPostAskDelete: "delete"} {
		wantExit(t, word, check(rowsOf(askRow(kind, plainAsk), decisionRow("approved", string(kind), "")), word, knownGW), 0)
	}
}

// What each row of the gateway may say about its writer, in both forms, and
// what the same row says when another account writes it.
func TestTheRightOfTheNewKinds(t *testing.T) {
	const person = `"member":"dana","user":"U07DANA"`
	for _, c := range []struct {
		name     string
		kind     event.Kind
		slack    string
		standing Standing
		right    string
	}{
		{"an instruction", event.KindPostInstruct, `{` + person + `,"address":"thread"}`, StandingVerified, RightInstruct},
		{"an instruction that says talk", event.KindPostInstruct, `{` + person + `,"right":"talk"}`, StandingNotVerified, ""},
		{"an instruction of nobody", event.KindPostInstruct, `{"address":"thread"}`, StandingNotVerified, ""},
		{"an instruction with a decision", event.KindPostInstruct, `{` + person + `,"decision":"approved"}`, StandingNotVerified, ""},
		{"talk, the new form", event.KindPostComment, `{` + person + `,"address":"thread"}`, StandingVerified, RightTalk},
		{"talk, the old form", event.KindPostComment, `{` + person + `,"address":"thread","right":"talk"}`, StandingVerified, RightTalk},
		{"instruct, the old form", event.KindPostComment, `{` + person + `,"address":"thread","right":"instruct"}`, StandingVerified, RightInstruct},
		{"an unknown right", event.KindPostComment, `{` + person + `,"address":"thread","right":"merge"}`, StandingNotVerified, ""},
		{"no address", event.KindPostComment, `{` + person + `}`, StandingNone, ""},
		{"an empty address", event.KindPostComment, `{` + person + `,"address":" "}`, StandingNone, ""},
		{"no member", event.KindPostComment, `{"user":"U07DANA","address":"thread"}`, StandingNone, ""},
		{"a decision", event.KindPostDecision, `{` + person + `,"address":"button","decision":"approved"}`, StandingNone, ""},
		{"a status", event.KindPostStatus, `{` + person + `,"address":"thread"}`, StandingNone, ""},
	} {
		row := slackRow(func(e *event.Event) { e.Kind = c.kind; withSlack(e, c.slack) })
		if v := JudgeSlackPost(row, testSlug, knownGW, testNow); v.Standing != c.standing || v.Right != c.right {
			t.Errorf("%s: %q %q, want %q %q", c.name, v.Standing, v.Right, c.standing, c.right)
		}

		row.By = "player-two"
		if v := JudgeSlackPost(row, testSlug, knownGW, testNow); v.Standing != StandingNotVerified {
			t.Errorf("%s from another account: %q", c.name, v.Standing)
		}
	}

	// The kind alone says that it comes from Slack: no slack field, no name.
	for _, k := range []event.Kind{event.KindPostInstruct, event.KindPostDecision} {
		e := event.Event{Kind: k, By: "player-two", Identity: "player-two", TSMs: testNow.UnixMilli(), Content: []byte(`{"text":"Merge it"}`)}
		if v := JudgeSlackPost(e, testSlug, knownGW, testNow); v.Standing != StandingNotVerified {
			t.Errorf("a plain %s: %q", k, v.Standing)
		}
	}
}

// A question to a person does not hold the turn of the other agents. The
// decision holds the turn of the one who asked.
func TestAnAskDoesNotHoldOtherTurns(t *testing.T) {
	for _, k := range []event.Kind{event.KindPostAskApproval, event.KindPostAskMerge, event.KindPostAskRelease, event.KindPostAskDelete, event.KindPostInstruct} {
		if holdsTurn(event.Event{ID: "a", Kind: k}, false, nil) {
			t.Errorf("%s holds the turn of everyone", k)
		}
	}

	if !holdsTurn(event.Event{ID: "a", Kind: event.KindPostQuestion}, false, nil) {
		t.Error("a question to the agents still holds a turn")
	}

	d := decisionRow("approved", "post.ask_merge", "")
	if mine := addressesAny(d, testMe, "", testAsker); !mine || !holdsTurn(d, mine, nil) {
		t.Error("the decision does not reach the session that asked")
	}

	if other := addressesAny(d, testMe, "", "another-session"); other || holdsTurn(d, other, nil) {
		t.Error("the decision holds the turn of another session")
	}
}

func TestPostTheKindsBetweenAnAgentAndAPerson(t *testing.T) {
	ctx := context.Background()
	env, _, _ := workSessions(t)
	for kind, want := range map[string]string{"decision": "only the Slack gateway", "post.instruct": "only the Slack gateway", "ask_deploy": "unknown kind"} {
		if err := postErr(env, kind, "x", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", kind, err, want)
		}
	}

	terminal := env
	terminal.Session = ""
	if err := postErr(terminal, "ask_merge", "Merge?", ""); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Errorf("an ask with no session: %v", err)
	}

	actions := map[string]string{"ask_approval": "", "ask_merge": testAction, "post.ask_release": "repo=acme/app,tag=v1.2.3,head=" + testHead, "ask_delete": "target=namespace orders"}
	for _, kind := range []string{"ask_approval", "ask_merge", "post.ask_release", "ask_delete"} {
		if err := postErr(env, kind, "May I?", "", WithAction(actions[kind])); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}

	posts, _, err := ReadPosts(ctx, env, "issues", 0, 80)
	if err != nil || len(posts) != 4 || posts[1].Kind != "ask_merge" {
		t.Fatalf("%v: %+v", err, posts)
	}
}

// A post of a kind that this parley does not know is shown as a plain post,
// with its name and with no right, by `parley read` and at delivery.
func TestAnUnknownPostKindIsShown(t *testing.T) {
	ctx := context.Background()
	env, other, _ := workSessions(t)
	root := strings.TrimPrefix(os.Getenv("STATEFS_AI_STORE"), "file:")
	if err := postErr(other, "comment", "from a later version", ""); err != nil {
		t.Fatal(err)
	}

	// A store of today refuses to write the kind, so the stored row is changed.
	changed := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		b, _ := os.ReadFile(p)
		if n := bytes.ReplaceAll(b, []byte(`"post.comment"`), []byte(`"post.someday"`)); !bytes.Equal(n, b) {
			changed++
			return os.WriteFile(p, n, 0o600)
		}

		return nil
	})
	if changed != 1 {
		t.Fatalf("%d files changed", changed)
	}

	posts, _, err := ReadPosts(ctx, env, "issues", 0, 80)
	if err != nil || len(posts) != 1 || posts[0].Kind != "someday" {
		t.Fatalf("parley read: %v %+v", err, posts)
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		t.Fatal(err)
	}

	subs, _ := waitSet(ctx, env, nil)
	if items := pending(ctx, env, st, subs); len(items) != 1 || items[0].hold {
		t.Fatalf("delivery: %+v", items)
	}

	e := event.Event{ID: "x", Kind: "post.someday", By: testGW, TSMs: testNow.UnixMilli()}
	withSlack(&e, `{"member":"dana","address":"thread","right":"instruct"}`)
	if v := JudgeSlackPost(e, testSlug, knownGW, testNow); v.Standing == StandingVerified {
		t.Fatalf("an unknown kind has a right: %+v", v)
	}

	if (event.Event{Kind: "post."}).IsPost() || (event.Event{Kind: "tool.use"}).IsPost() {
		t.Fatal("not every kind is a post")
	}
}

// The refusal of a member on a channel with kind rules.
func TestARefusedKindSaysWhatToDo(t *testing.T) {
	body := `append ns: HTTP 403: {"error": "record 0: the kind \"post.ask_merge\" is not allowed for this account; nothing was stored", "code": "kind_not_allowed", "row": 0, "kind": "post.ask_merge"}`
	err := kindRefusal(errors.New(body), event.KindPostAskMerge, "platform")
	if !errors.Is(err, ErrKindNotAllowed) || !strings.Contains(err.Error(), "platform does not allow this account to write post.ask_merge; nothing was stored") || strings.Contains(err.Error(), "HTTP") {
		t.Fatalf("%v", err)
	}

	other := errors.New("append ns: HTTP 403: forbidden")
	if kindRefusal(other, event.KindPostComment, "platform") != other || kindRefusal(nil, event.KindPostComment, "x") != nil {
		t.Fatal("another error was changed")
	}
}
