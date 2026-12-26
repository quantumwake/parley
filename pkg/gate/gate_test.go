package gate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	now     = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	session = "s-1"
)

const qid = "01QUESTION"

func mergeAction() Action {
	return Action{Kind: Merge, Repo: "acme/app", PR: 31, Head: head}
}

func actionJSON(a Action) json.RawMessage {
	b, _ := json.Marshal(a)
	return b
}

// approved is the evidence of a question that the gateway approved age ago.
func approved(a Action, age time.Duration) Evidence {
	at := now.Add(-age)
	return Evidence{
		Approved: true, Line: "approved: dana approved " + qid + ".", QuestionKind: "post.ask_" + string(a.Kind), QuestionSession: session,
		QuestionAction: actionJSON(a), DecisionAction: actionJSON(a),
		DecidedAt: at.Format(DecidedAtLayout), DecisionTSMs: at.UnixMilli(),
	}
}

func deps(ev Evidence) (Deps, *FakeApprovals, *FakeMarker) {
	f := &FakeApprovals{Rows: map[string]Evidence{qid: ev}}
	m := &FakeMarker{}
	return Deps{Approvals: f, Marker: m, Recorder: &FakeRecorder{}, Repos: testRepos}, f, m
}

func run(line string, d Deps) Result {
	return Check(context.Background(), Request{Line: line, Dir: "/work", Session: session, Now: now}, d)
}

const prefix = "PARLEY_APPROVAL=" + qid + " PARLEY_CHANNEL=statefs "

var mergeLine = prefix + "gh pr merge 31 -R acme/app --squash --match-head-commit " + head

func TestCheckAllowsAnApprovedMergeOnce(t *testing.T) {
	d, f, _ := deps(approved(mergeAction(), 5*time.Minute))
	r := run(mergeLine, d)
	if !r.Allow || r.Exit != ExitAllow || !strings.Contains(r.Reason, "approved merge: kind=merge,repo=acme/app,pr=31") {
		t.Fatalf("%+v", r)
	}

	if len(f.Asked) != 1 || f.Asked[0] != "statefs "+qid+" merge" {
		t.Errorf("asked %q", f.Asked)
	}

	r = run(mergeLine, d)
	if r.Allow || r.Exit != ExitDeny || !strings.Contains(r.Reason, "used before") {
		t.Fatalf("the second use: %+v", r)
	}
}

func TestCheckPassesAPlainCommandWithoutAsking(t *testing.T) {
	d, f, _ := deps(Evidence{})
	for _, line := range []string{"git status", `echo "gh pr merge 1"`, "gh pr view 31", ""} {
		if r := run(line, d); !r.Allow || r.Reason != "not a gated command" {
			t.Errorf("%q: %+v", line, r)
		}
	}

	if len(f.Asked) != 0 {
		t.Errorf("a plain command read an approval: %q", f.Asked)
	}
}

// Every reason the gate denies, one by one.
func TestCheckDenies(t *testing.T) {
	good := approved(mergeAction(), 5*time.Minute)
	with := func(mut func(*Evidence)) Evidence { e := good; mut(&e); return e }
	other := mergeAction()
	other.PR = 32
	release := Action{Kind: Release, Repo: "acme/app", Tag: "v1", Head: head}

	for _, c := range []struct {
		name string
		line string
		ev   Evidence
		want string
	}{
		{"no prefix", "gh pr merge 31 -R acme/app --match-head-commit " + head, good, "needs an approval"},
		{"only the approval", "PARLEY_APPROVAL=" + qid + " gh pr merge 31 -R acme/app --match-head-commit " + head, good, "needs an approval"},
		{"a dynamic approval", "PARLEY_APPROVAL=$Q PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --match-head-commit " + head, good, "as plain text"},
		{"the second command has no prefix", mergeLine + " && gh pr merge 32 -R acme/app --match-head-commit " + head, good, "needs an approval"},
		{"two approvals", mergeLine + " && PARLEY_APPROVAL=01OTHER PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --match-head-commit " + head, good, "the same approval"},
		{"two kinds", mergeLine + " && " + prefix + "gh release delete v1 -R acme/app", good, "one kind of gated step"},
		{"kubectl beside an approved merge", mergeLine + "; kubectl get pods", good, "kubectl does not run here"},
		{"a second merge in the line (review M5)", mergeLine + "; gh pr -R acme/app merge 99 --admin", good, "add --match-head-commit"},
		{"a second merge with its head (review M5)", mergeLine + "; gh pr -R acme/app merge 99 --admin --match-head-commit " + head, good, "needs an approval"},
		{"a hidden -R with an approval (review M1)", prefix + "gh pr merge 31 -R acme/app --match-head-commit " + head + " -sRother/repo", good, "write short flags apart"},
		{"another host with an approval (review M2)", "GH_HOST=ghe.example " + mergeLine, good, "a variable in front of gh (GH_HOST)"},
		{"a PR URL of another host (review M2)", prefix + "gh pr merge https://ghe.example/acme/app/pull/31 --match-head-commit " + head, good, "name the PR by its number or its github.com URL"},
		{"a push to main with an approval", prefix + "git push origin HEAD:refs/heads/main", good, "names no PR"},
		{"unreadable", mergeLine + " '", good, "cannot read"},
		{"not approved", mergeLine, with(func(e *Evidence) { e.Approved, e.Line = false, "refused: dana refused it. Do not act." }), "not approved: refused"},
		{"revoked", mergeLine, with(func(e *Evidence) { e.Approved, e.Line = false, "revoked: sam revoked the approval" }), "not approved: revoked"},
		{"no question", prefix + "gh pr merge 31 -R acme/app --match-head-commit " + head, Evidence{Line: "no proof"}, "not approved: no proof"},
		{"an ask_approval", mergeLine, with(func(e *Evidence) { e.QuestionKind = "post.ask_approval" }), "only a post.ask_merge approves a merge"},
		{"an old question with needs", mergeLine, with(func(e *Evidence) { e.QuestionKind = "post.question" }), "only a post.ask_merge approves a merge"},
		{"another session", mergeLine, with(func(e *Evidence) { e.QuestionSession = "s-2" }), "another session"},
		{"no action", mergeLine, with(func(e *Evidence) { e.QuestionAction = nil }), "no usable action"},
		{"an incomplete action", mergeLine, with(func(e *Evidence) { e.QuestionAction = json.RawMessage(`{"kind":"merge","repo":"acme/app"}`) }), "no usable action"},
		{"an action of another kind", mergeLine, with(func(e *Evidence) { e.QuestionAction, e.DecisionAction = actionJSON(release), actionJSON(release) }), "asks for a release"},
		{"no action, and a decision with none", mergeLine, with(func(e *Evidence) { e.QuestionAction, e.DecisionAction = nil, nil }), "no usable action"},
		{"no decision action", mergeLine, with(func(e *Evidence) { e.DecisionAction = nil }), "does not carry the action"},
		{"another decision action", mergeLine, with(func(e *Evidence) { e.DecisionAction = actionJSON(other) }), "does not carry the action"},
		{"no decided_at", mergeLine, with(func(e *Evidence) { e.DecidedAt = "" }), "no decided_at"},
		{"decided_at in seconds", mergeLine, with(func(e *Evidence) { e.DecidedAt = now.Format(time.RFC3339) }), "no decided_at"},
		{"decided_at not UTC", mergeLine, with(func(e *Evidence) { e.DecidedAt = "2026-12-19T09:55:00.000+01:00" }), "no decided_at"},
		{"decided_at not the row's time", mergeLine, with(func(e *Evidence) { e.DecisionTSMs++ }), "not the time of its row"},
		{"another PR", prefix + "gh pr merge 32 -R acme/app --match-head-commit " + head, good, "for PR 31, not PR 32"},
		{"another repo", prefix + "gh pr merge 31 -R acme/web --match-head-commit " + head, good, "for repo acme/app, not acme/web"},
		{"another head", prefix + "gh pr merge 31 -R acme/app --match-head-commit " + head2, good, "not the approved head"},
		{"a merge approval for a release", prefix + "gh release create v1 -R acme/app --target " + head, good, "only a post.ask_release approves a release"},
		{"an ask_release that carries a merge", prefix + "gh release create v1 -R acme/app --target " + head, with(func(e *Evidence) { e.QuestionKind = "post.ask_release" }), "asks for a merge, and the command is a release"},
	} {
		d, _, m := deps(c.ev)
		r := run(c.line, d)
		if r.Allow || r.Exit != ExitDeny || !strings.Contains(r.Reason, c.want) || strings.ContainsAny(r.Reason, "\n") {
			t.Errorf("%s: %+v, want %q", c.name, r, c.want)
		}

		if ok, _ := m.Use(qid); !ok {
			t.Errorf("%s: a denied command used the approval", c.name)
		}
	}
}

// The use is recorded in the channel before the command runs, and a record
// there denies, also when the file on this machine is gone.
func TestCheckRecordsTheUseInTheChannel(t *testing.T) {
	d, _, _ := deps(approved(mergeAction(), time.Minute))
	rec := &FakeRecorder{}
	d.Recorder = rec
	if r := run(mergeLine, d); !r.Allow || len(rec.Used) != 1 || rec.Used[0] != "statefs "+qid {
		t.Fatalf("%+v %q", r, rec.Used)
	}

	ev := approved(mergeAction(), time.Minute)
	ev.Used = true
	d, _, m := deps(ev)
	if r := run(mergeLine, d); r.Allow || !strings.Contains(r.Reason, "the channel holds the record") {
		t.Fatalf("%+v", r)
	}

	if ok, _ := m.Use(qid); !ok {
		t.Error("a used approval claimed the local file")
	}

	d, _, _ = deps(approved(mergeAction(), time.Minute))
	d.Recorder = &FakeRecorder{Err: errors.New("403")}
	if r := run(mergeLine, d); r.Allow || r.Exit != ExitError || !strings.Contains(r.Reason, "cannot record the use in the channel: 403") {
		t.Fatalf("%+v", r)
	}
}

func TestCheckErrorsAreDenials(t *testing.T) {
	d, f, m := deps(approved(mergeAction(), time.Minute))
	f.Err = errors.New("dial tcp: no route\nto host")
	if r := run(mergeLine, d); r.Allow || r.Exit != ExitError || r.Reason != "the gate cannot read the approval: dial tcp: no route to host" {
		t.Errorf("%+v", r)
	}

	f.Err = nil
	m.Err = errors.New("disk full")
	if r := run(mergeLine, d); r.Allow || r.Exit != ExitError || !strings.Contains(r.Reason, "cannot mark the approval used: disk full") {
		t.Errorf("%+v", r)
	}
}

func TestCheckWithoutASession(t *testing.T) {
	d, _, _ := deps(approved(mergeAction(), time.Minute))
	r := Check(context.Background(), Request{Line: mergeLine, Session: "", Now: now}, d)
	if r.Allow || !strings.Contains(r.Reason, "another session") {
		t.Errorf("%+v", r)
	}
}

// The windows: 1 hour for a merge, 15 minutes for a release and a delete,
// from decided_at; at most 5 minutes in the future.
func TestCheckWindows(t *testing.T) {
	release := Action{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: head}
	del := Action{Kind: Delete, Repo: "acme/app", Target: "old"}
	releaseLine := prefix + "gh release create v1.2.3 -R acme/app --target " + head
	deleteLine := prefix + "git push origin --delete old"
	for _, c := range []struct {
		name  string
		a     Action
		line  string
		age   time.Duration
		allow bool
	}{
		{"merge at the end", mergeAction(), mergeLine, time.Hour, true},
		{"merge after the end", mergeAction(), mergeLine, time.Hour + time.Millisecond, false},
		{"release at the end", release, releaseLine, 15 * time.Minute, true},
		{"release after the end", release, releaseLine, 15*time.Minute + time.Millisecond, false},
		{"delete at the end", del, deleteLine, 15 * time.Minute, true},
		{"delete after the end", del, deleteLine, 16 * time.Minute, false},
		{"skew at the limit", mergeAction(), mergeLine, -5 * time.Minute, true},
		{"from the future", mergeAction(), mergeLine, -5*time.Minute - time.Millisecond, false},
	} {
		d, _, _ := deps(approved(c.a, c.age))
		r := run(c.line, d)
		if r.Allow != c.allow {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestCheckMatchesEachKind(t *testing.T) {
	release := Action{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: head}
	del := Action{Kind: Delete, Repo: "acme/app", Target: "v1.2.3"}
	delNoRepo := Action{Kind: Delete, Target: "orgs/acme/hooks/1"}
	delRepo := Action{Kind: Delete, Target: "acme/app", Repo: "acme/app"}
	for _, c := range []struct {
		name string
		a    Action
		line string
		want string // "" = allow
	}{
		{"gh release create", release, prefix + "gh release create v1.2.3 -R acme/app --target " + head, ""},
		{"git tag and push the tag", release, prefix + "git tag v1.2.3 " + head + " && " + prefix + "git push origin " + head + ":refs/tags/v1.2.3", ""},
		{"another tag", release, prefix + "gh release create v1.2.4 -R acme/app --target " + head, "for tag v1.2.3, not v1.2.4"},
		{"another commit", release, prefix + "gh release create v1.2.3 -R acme/app --target " + head2, "not the approved head"},
		{"another repo", release, prefix + "gh release create v1.2.3 -R acme/web --target " + head, "for repo acme/app"},
		{"a tag in a repo the gate cannot tell", release, prefix + "git tag v1.2.3 " + head, ""},
		{"gh release delete", del, prefix + "gh release delete v1.2.3 -R acme/app -y", ""},
		{"another target", del, prefix + "gh release delete v9 -R acme/app -y", "for v1.2.3, not v9"},
		{"another repo of a delete", del, prefix + "gh release delete v1.2.3 -R acme/web -y", "for repo acme/app, not acme/web"},
		{"an approval with no repo", Action{Kind: Delete, Target: "v1.2.3"}, prefix + "gh release delete v1.2.3 -R acme/app -y", "does not name the repo acme/app"},
		{"an API path outside a repo", delNoRepo, prefix + "gh api -X DELETE orgs/acme/hooks/1", "not on the gate's safe list"},
		{"a delete the gate cannot place", Action{Kind: Delete, Target: "x", Repo: "acme/app"}, prefix + "git push other --delete x", "the gate cannot tell which repo the remote is"},
		{"gh repo delete", delRepo, prefix + "gh repo delete acme/app --yes", "an agent never deletes a repo"},
	} {
		d, _, _ := deps(approved(c.a, time.Minute))
		r := run(c.line, d)
		if c.want == "" && !r.Allow || c.want != "" && (r.Allow || !strings.Contains(r.Reason, c.want)) {
			t.Errorf("%s: %+v, want %q", c.name, r, c.want)
		}
	}
}

func TestCheckATagInACheckoutWithNoOrigin(t *testing.T) {
	d, _, _ := deps(approved(Action{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: head}, time.Minute))
	d.Repos = FakeRepos{}
	if r := run(prefix+"git tag v1.2.3 "+head, d); r.Allow || !strings.Contains(r.Reason, "not a repo the gate cannot tell") {
		t.Errorf("%+v", r)
	}
}

// Two checks of one approval at the same time: exactly one is allowed. With
// the file marker, the claim is an O_EXCL create.
func TestCheckSingleUseUnderConcurrency(t *testing.T) {
	for _, marker := range []func(t *testing.T) Marker{
		func(t *testing.T) Marker { return &FakeMarker{} },
		func(t *testing.T) Marker { return FileMarker{Dir: t.TempDir(), Now: time.Now} },
	} {
		for round := 0; round < 50; round++ {
			d, _, _ := deps(approved(mergeAction(), time.Minute))
			d.Marker = marker(t)
			var wg sync.WaitGroup
			results := make([]Result, 2)
			for i := range results {
				wg.Add(1)
				go func() {
					defer wg.Done()
					results[i] = run(mergeLine, d)
				}()
			}

			wg.Wait()
			if results[0].Allow == results[1].Allow {
				t.Fatalf("round %d: %+v", round, results)
			}
		}
	}
}

func TestCheckReadsAnActionAsText(t *testing.T) {
	ev := approved(mergeAction(), time.Minute)
	text, _ := json.Marshal(string(ev.QuestionAction))
	ev.QuestionAction = text
	d, _, _ := deps(ev)
	if r := run(mergeLine, d); !r.Allow {
		t.Errorf("%+v", r)
	}
}

// A hook that takes too long lets the command run, so a long line is read in
// time, or refused.
func TestCheckEndsInTime(t *testing.T) {
	check := func(limit time.Duration, line string) (Result, time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		start := time.Now()
		return Check(ctx, Request{Line: line, Dir: "/work", Session: session, Now: now}, Deps{Repos: testRepos}), time.Since(start)
	}

	for name, line := range map[string]string{
		"patterns":  "a" + strings.Repeat(" x(N)", 50000),
		"subshells": strings.Repeat("( ", 60000) + "x" + strings.Repeat(" )", 60000),
	} {
		if r, took := check(10*time.Second, line); !r.Allow || took > 5*time.Second {
			t.Errorf("%s: %v after %v", name, r, took)
		}
	}

	if r, took := check(20*time.Millisecond, strings.Repeat("(", 80000)+"x"+strings.Repeat(" )", 80000)); r.Allow || !strings.Contains(r.Reason, "in time") || took > 5*time.Second {
		t.Errorf("a line that takes too long: %v after %v", r, took)
	}

	if r, _ := check(time.Minute, "echo "+strings.Repeat("x", maxLine)); r.Allow || !strings.Contains(r.Reason, "longer than 256 KB") {
		t.Errorf("a huge line: %v", r)
	}
}

// With the GitHub part off, gh, git and hub run as any other program, on any
// host. kubectl, helm and a command name that is not a literal word stay refused.
func TestCheckWithTheGitHubPartOff(t *testing.T) {
	d, f, _ := deps(Evidence{})
	off := func(line string) Result {
		return Check(context.Background(), Request{Line: line, Dir: "/work", Session: session, Now: now, Gates: Gates{GitHubOff: true}}, d)
	}

	for _, line := range []string{
		"gh pr merge 31 -R acme/app --merge",
		"gh pr view 3 --hostname github.company.com",
		"GH_HOST=github.company.com gh pr create --title x --body y",
		"git push origin main",
		"git push -u https://github.company.com/team/app.git HEAD:refs/heads/x",
		"git push origin v1.0.0:refs/tags/v1.0.0",
		"git remote add origin https://github.company.com/team/app.git",
		"gh release create v1.0.0",
		"export GH_HOST=github.company.com",
		"xargs gh pr view < prs.txt",
		"npx gh pr list",
		"curl -s https://api.github.com/repos/acme/app",
		"hub pull-request",
	} {
		if r := off(line); !r.Allow {
			t.Errorf("%s: %+v", line, r)
		}
	}

	for _, line := range []string{"kubectl get pods", "helm list", "$X get pods", "xargs kubectl get", "npx kubectl get pods"} {
		if r := off(line); r.Allow {
			t.Errorf("%s is allowed", line)
		}
	}

	if len(f.Asked) != 0 {
		t.Errorf("asked %v", f.Asked)
	}

	// On, as before: the same push to main is refused.
	if r := run("git push origin main", d); r.Allow {
		t.Error("the GitHub part on: a push to main is allowed")
	}
}
