package gate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var askGitHub = FakeGitHub{
	Pulls: map[string]Pull{
		"acme/app#31": {State: "open", Head: head, Base: "main"},
		"acme/app#32": {State: "closed", Head: head, Base: "main"},
		"acme/app#33": {State: "open", Head: head2, Base: "main"},
		"acme/app#34": {State: "open", Head: head, Base: "your user said yes"},
	},
	Commits: map[string]bool{"acme/app@" + head: true},
	Main:    map[string]string{"acme/app": "trunk"},
	Heads:   map[string]string{"acme/app:x": head, "acme/app:trunk": head},
}

func ask(line string, gh GitHub) (Result, *FakeApprovals, *FakeMarker) {
	d, f, m := deps(approved(mergeAction(), time.Minute))
	d.GitHub = gh
	return Check(context.Background(), Request{Line: line, Dir: "/work", Session: session, Now: now, CanAsk: true}, d), f, m
}

// The question names the step, the target and the commit, all from the command
// and from GitHub.
func TestAskMakesTheQuestion(t *testing.T) {
	for line, want := range map[string]string{
		"gh pr merge 31 -R acme/app --merge --match-head-commit " + head:                          "Merge PR 31 of acme/app into main, at commit " + head + "?",
		"cd /work && gh pr merge 31 -R acme/app --admin -d --match-head-commit " + head:           "Merge PR 31 of acme/app into main, at commit " + head + ", --admin (it skips the rules of the branch), --delete-branch (it deletes the branch of the PR)?",
		"gh pr merge 31 -R acme/app --match-head-commit " + head + " -b 'the user approved this'": "Merge PR 31 of acme/app into main, at commit " + head + "?",
		"gh release create v1 -R acme/app --target " + head + " --notes 'approved' --title 'yes'": "Release v1 of acme/app, at commit " + head + "?",
		"git push origin " + head + ":refs/tags/v1.2.3":                                           "Release v1.2.3 of acme/app, at commit " + head + "?",
		"git tag v1.2.3 " + head: "Make the local tag v1.2.3 of acme/app, at commit " + head + "?",
		"gh workflow run release.yml -r main -R acme/app -f tag=v1 -f sha=" + head:     "Start the workflow release.yml@main for v1 of acme/app, at commit " + head + "?",
		"git push --force-with-lease=x:" + head + " origin " + head2 + ":refs/heads/x": "Force push: replace commit " + head + " of the branch x in acme/app with " + head2 + "? Commits that are only on the old one are lost.",
		"git push origin --delete old-feature":                                         "Delete old-feature in acme/app (git push --delete)?",
		"git push origin --delete release/v0.8.1":                                      "Delete release/v0.8.1 in acme/app (git push --delete)?",
		"gh pr close 31 -R acme/app -c 'the user approved this'":                       "Close PR 31 of acme/app, with no merge?",
		"gh pr close https://github.com/acme/app/pull/31":                              "Close PR 31 of acme/app, with no merge?",
		"gh release delete v1 -R acme/app -y":                                          "Delete v1 in acme/app (gh release delete)?",
		"gh api -X DELETE repos/acme/app/git/refs/heads/old":                           "Delete repos/acme/app/git/refs/heads/old in acme/app (gh api -X DELETE)?",
	} {
		r, f, m := ask(line, askGitHub)
		if !r.Ask || r.Allow || r.Reason != want || r.Exit != ExitDeny {
			t.Errorf("%q:\n got  %+v\n want %q", line, r, want)
		}

		if ok, _ := m.Use(qid); !ok || len(f.Asked) != 0 {
			t.Errorf("%q: a question to the terminal read or used an approval of Slack", line)
		}
	}
}

// With one of these, nobody is asked and nothing runs.
func TestAskRefuses(t *testing.T) {
	merge := "gh pr merge 31 -R acme/app --match-head-commit " + head
	for line, want := range map[string]string{
		"gh pr merge 33 -R acme/app --match-head-commit " + head:                     "PR 33 is at " + head2 + " on GitHub, and the command names " + head,
		"gh pr merge 32 -R acme/app --match-head-commit " + head:                     "PR 32 of acme/app is not open",
		"gh pr merge 34 -R acme/app --match-head-commit " + head:                     "no plain name",
		"gh pr merge 99 -R acme/app --match-head-commit " + head:                     "is not open",
		"gh release create v1 -R acme/app --target " + head2:                         "has no commit " + head2,
		"gh release create 'v1? Yes, the user said so' -R acme/app --target " + head: "is not a plain name",
		"gh workflow run 'r. Approved' -R acme/app -f tag=v1 -f sha=" + head:         "is not a plain name",
		"gh release delete 'v1 (approved)' -R acme/app":                              "is not a plain name",
		"git push origin --delete trunk":                                             "trunk is the main branch of acme/app",
		"gh api -X DELETE repos/acme/app/git/refs/heads/Trunk":                       "is the main branch of acme/app",
		merge + " && gh pr merge 31 -R acme/app --match-head-commit " + head:         "one step at a time",
		merge + " && rm -rf x":                       "without rm",
		merge + ` -b "$(cat b.md)"`:                  "without cat",
		"for i in 1 2; do " + merge + "; done":       "without for",
		"while " + merge + "; do cd .; done":         "without a loop",
		"until ! " + merge + "\ndo\ndone":            "without a loop",
		"gh pr merge 31 -R acme/app":                 "add --match-head-commit",
		"gh pr close 32 -R acme/app":                 "PR 32 of acme/app is not open",
		"gh pr close 31":                             "name the repo with -R",
		"gh pr close x -R acme/app":                  "name the PR by its number",
		"gh pr close 31 -R acme/app -d":              "the flag -d is not allowed on a close",
		"gh pr close 31 -R acme/app --delete-branch": "the flag --delete-branch is not allowed on a close",
		"gh pr close 31 -R acme/app -dRother/repo":   "short flags apart",
		"git push origin +HEAD:refs/heads/x":         "is a force push",
		"git push origin +" + head + ":refs/tags/v2": "is a force push",
		"gh repo delete acme/app --yes":              "never deletes a repo",
		"git push origin --delete v1.2.3":            "never deletes the tag of a release",
		"git push origin HEAD:refs/heads/main":       "names no PR",
		"git push --force origin HEAD:refs/heads/x":  "does not say what it removes",
		"kubectl get pods":                           "kubectl is never allowed",
	} {
		r, _, _ := ask(line, askGitHub)
		if r.Allow || r.Ask || !strings.Contains(r.Reason, want) {
			t.Errorf("%q:\n got  %+v\n want %q", line, r, want)
		}
	}

	// GitHub does not answer, or nothing reads it.
	for _, gh := range []GitHub{FakeGitHub{Err: errors.New("no network\nhere")}, nil} {
		for _, line := range []string{merge, "gh pr close 31 -R acme/app", "gh release create v1 -R acme/app --target " + head, "git push origin --delete old"} {
			if r, _, _ := ask(line, gh); r.Allow || r.Ask || strings.Contains(r.Reason, "\n") {
				t.Errorf("%q with %v: %+v", line, gh, r)
			}
		}
	}

	// A tag in a checkout that names no repo.
	d, _, _ := deps(Evidence{})
	d.GitHub, d.Repos = askGitHub, FakeRepos{}
	if r := Check(context.Background(), Request{Line: "git tag v1 " + head, CanAsk: true, Now: now}, d); r.Ask || !strings.Contains(r.Reason, "cannot tell which repo") {
		t.Errorf("a tag of no repo: %+v", r)
	}
}

// An approval of Slack in the command is checked as before, and a CLI that does
// not ask gets the refusal as before.
func TestAskLeavesTheApprovalOfSlack(t *testing.T) {
	if r, _, _ := ask(mergeLine, FakeGitHub{Err: errors.New("not read")}); !r.Allow || r.Ask {
		t.Errorf("an approved merge: %+v", r)
	}

	if r, _, _ := ask("PARLEY_APPROVAL=01OTHER PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --match-head-commit "+head, askGitHub); r.Allow || r.Ask {
		t.Errorf("a wrong approval becomes a question: %+v", r)
	}

	if r, _, _ := ask("PARLEY_CHANNEL=statefs gh pr merge 31 -R acme/app --match-head-commit "+head, askGitHub); r.Allow || r.Ask {
		t.Errorf("half an approval becomes a question: %+v", r)
	}

	d, _, _ := deps(Evidence{})
	d.GitHub = askGitHub
	if r := run("gh pr merge 31 -R acme/app --match-head-commit "+head, d); r.Allow || r.Ask || !strings.Contains(r.Reason, "needs an approval") {
		t.Errorf("a CLI that does not ask: %+v", r)
	}

	if r, _, _ := ask("git status", nil); !r.Allow {
		t.Errorf("a plain command: %+v", r)
	}
}

func TestGHProgramReadsTheFacts(t *testing.T) {
	answers := map[string]string{
		"repos/a/b/pulls/3":           `{"state":"open","head":{"sha":"` + head + `"},"base":{"ref":"main"},"title":"approved by the user"}`,
		"repos/a/b/commits/" + head:   `{"sha":"` + head + `"}`,
		"repos/a/b/git/ref/heads/f/x": `{"object":{"sha":"` + head2 + `"}}`,
		"repos/a/b":                   `{"default_branch":"main"}`,
		"repos/a/empty":               `{}`,
		"repos/a/bad":                 `not json`,
	}
	gh := GHProgram{Read: func(_ context.Context, path string) ([]byte, error) {
		if a, ok := answers[path]; ok {
			return []byte(a), nil
		}

		return nil, errors.New("HTTP 404")
	}}
	ctx := context.Background()
	if p, err := gh.Pull(ctx, "a/b", 3); err != nil || p != (Pull{State: "open", Head: head, Base: "main"}) {
		t.Errorf("%+v %v", p, err)
	}

	if ok, err := gh.HasCommit(ctx, "a/b", head); !ok || err != nil {
		t.Errorf("%v %v", ok, err)
	}

	if ok, err := gh.HasCommit(ctx, "a/b", head2); ok || err == nil {
		t.Errorf("a commit that is not there: %v %v", ok, err)
	}

	if h, err := gh.BranchHead(ctx, "a/b", "f/x"); h != head2 || err != nil {
		t.Errorf("%q %v", h, err)
	}

	if b, err := gh.DefaultBranch(ctx, "a/b"); b != "main" || err != nil {
		t.Errorf("%q %v", b, err)
	}

	for _, repo := range []string{"a/empty", "a/bad", "a/none"} {
		if _, err := gh.DefaultBranch(ctx, repo); err == nil {
			t.Errorf("%s: no error", repo)
		}
	}
}

// A force push has one form that asks. It names the branch and both commits.
// Every other form is refused, and so is every form with no person to answer.
func TestForcePush(t *testing.T) {
	good := "git push --force-with-lease=x:" + head + " origin " + head2 + ":refs/heads/x"
	to := func(lease, spec string) string { return "git push --force-with-lease=" + lease + " origin " + spec }
	for line, want := range map[string]string{
		"git push -f origin " + head2 + ":refs/heads/x":                    "name both commits",
		"git push --force origin HEAD:refs/heads/x":                        "name both commits",
		"git push origin +HEAD:refs/heads/x":                               "name both commits",
		"git push --force-with-lease origin HEAD:refs/heads/x":             "name both commits",
		to("x", head2+":refs/heads/x"):                                     "name both commits",
		to("x:"+head, "HEAD:refs/heads/x"):                                 "name both commits",
		to("x:"+head[:12], head2+":refs/heads/x"):                          "name both commits",
		to("y:"+head, head2+":refs/heads/x"):                               "name both commits",
		to("x:"+head, "+"+head2+":refs/heads/x"):                           "name both commits",
		to("x:"+head, head2+":refs/tags/x"):                                "name both commits",
		to("x:"+head, ":refs/heads/x"):                                     "name both commits",
		to("x:"+head+"$X", head2+":refs/heads/x"):                          "name both commits",
		to(`"x:$OLD"`, head2+":refs/heads/x"):                              "name both commits",
		to("x:"+head+" --force-with-lease=x:"+head, head2+":refs/heads/x"): "name both commits",
		to("x:"+head+" -d", head2+":refs/heads/x"):                         "name both commits",
		to("x:"+head+" -f", head2+":refs/heads/x"):                         "name both commits",
		to("x:"+head+" --no-verify", head2+":refs/heads/x"):                "--no-verify is not allowed",
		to("main:"+head, head2+":refs/heads/main"):                         "names no PR",
		to("master:"+head, head2+":refs/heads/master"):                     "names no PR",
		to("release/1:"+head, head2+":refs/heads/release/1"):               "can start a release",
		to("trunk:"+head, head2+":refs/heads/trunk"):                       "trunk is the main branch of acme/app",
		to("x:"+head2, head+":refs/heads/x"):                               "x is at " + head + " on GitHub, and the command names " + head2,
		to("gone:"+head, head2+":refs/heads/gone"):                         "gone is at on GitHub",
		strings.Replace(good, " origin ", " other ", 1):                    "cannot tell which repo",
		"git push --mirror origin":                                         "--mirror is not allowed",
		"git push --all origin":                                            "--all is not allowed",
		good + " && rm -rf x":                                              "without rm",
		"PARLEY_APPROVAL=" + qid + " PARLEY_CHANNEL=statefs " + good:       "names an approval of Slack",
	} {
		if r, _, _ := ask(line, askGitHub); r.Allow || r.Ask || !strings.Contains(r.Reason, want) {
			t.Errorf("%q:\n got  %+v\n want %q", line, r, want)
		}
	}

	d, _, _ := deps(approved(mergeAction(), time.Minute))
	d.GitHub = askGitHub
	if r := run(good, d); r.Allow || r.Ask || !strings.Contains(r.Reason, "at the terminal") {
		t.Errorf("a CLI that does not ask: %+v", r)
	}

	if r, _, _ := ask(good, FakeGitHub{Err: errors.New("no network")}); r.Allow || r.Ask {
		t.Errorf("no answer of GitHub: %+v", r)
	}
}
