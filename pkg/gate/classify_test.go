package gate

import (
	"strings"
	"testing"
)

var testRepos = FakeRepos{BranchName: "feature", Remotes: map[string]string{"origin": "acme/app", "up": "acme/up"}}

// opOf classifies the one gated command of a line (or the first command).
func opOf(t *testing.T, line string, repos Repos) Op {
	t.Helper()
	cmds, err := Parse(line, "/work")
	if err != nil {
		t.Fatalf("%q: %v", line, err)
	}

	for _, c := range cmds {
		if op := Classify(c, repos); op.Kind != "" || op.Deny != "" {
			return op
		}
	}

	return Op{}
}

func TestClassifyGatedForms(t *testing.T) {
	H := head
	for _, c := range []struct {
		line string
		want Op // What is not compared
	}{
		// merge
		{"gh pr merge 31 -R acme/app --squash --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge --repo=acme/app '#31' --match-head-commit=" + strings.ToUpper(H), Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge -Racme/app 31 --match-head-commit " + H + " -b \"$BODY\"", Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge https://github.com/acme/app/pull/31 --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge https://github.com/acme/app/pull/31 -R ACME/app --match-head-commit " + H, Op{Kind: Merge, Repo: "ACME/app", PR: 31, Head: H}},
		{"gh pr merge 31 -R acme/app --match-head-commit " + H + " -- ", Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge 31 --match-head-commit " + H, Op{Kind: Merge, PR: 31, Deny: "name the repo with -R owner/name"}},
		{"gh pr merge 31 -R acme/app", Op{Kind: Merge, Repo: "acme/app", PR: 31, Deny: "add --match-head-commit <the full head commit id>"}},
		{"gh pr merge 31 -R acme/app --match-head-commit 154bec2", Op{Kind: Merge, Repo: "acme/app", PR: 31, Deny: "add --match-head-commit <the full head commit id>"}},
		{"gh pr merge -R acme/app", Op{Kind: Merge, Deny: "name one PR by its number"}},
		{"gh pr merge 1 2 -R acme/app", Op{Kind: Merge, Deny: "name one PR by its number"}},
		{"gh pr merge $N -R acme/app", Op{Kind: Merge, Deny: "the repo or the head is not literal"}},
		{"gh pr merge my-branch -R acme/app", Op{Kind: Merge, Deny: "name the PR by its number, not a branch"}},
		{"gh pr merge 0 -R acme/app", Op{Kind: Merge, Deny: "name the PR by its number, not a branch"}},
		{"gh pr merge 3 -R acme/app -R acme/b", Op{Kind: Merge, PR: 3, Deny: "name the repo once"}},
		{"gh pr merge 3 -R acme", Op{Kind: Merge, PR: 3, Deny: "-R must be owner/name"}},
		{"gh pr merge https://github.com/acme/app/pull/3 -R acme/b", Op{Kind: Merge, Repo: "acme/app", PR: 3, Deny: "the PR URL and -R name two repos"}},
		{"gh pr merge 3 -R $R", Op{Kind: Merge, Deny: "the repo or the head is not literal"}},
		{"gh pr merge 3 $FLAG", Op{Kind: Merge, Deny: "the repo or the head is not literal"}},
		{"gh api -X PUT repos/acme/app/pulls/31/merge -f sha=" + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh api --method=put /repos/acme/app/pulls/31/merge -F sha=" + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh api -X PUT repos/acme/app/pulls/31/merge", Op{Kind: Merge, Repo: "acme/app", PR: 31, Deny: "give -f sha=<the full head commit id>"}},
		{"git push origin main", Op{Kind: Merge, Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}},
		{"git push origin HEAD:main", Op{Kind: Merge, Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}},
		{"git push origin feature:refs/heads/master", Op{Kind: Merge, Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}},
		{"git -C /x -c a=b --no-pager push up main", Op{Kind: Merge, Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}},

		// release
		{"gh release create v1.2.3 -R acme/app --target " + H + " --notes x", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"gh release edit v1.2.3 -R acme/app --target " + H + " --draft=false", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"gh release create v1.2.3 -R acme/app", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Deny: "pin the commit with --target <the full commit id>"}},
		{"gh release create v1 -R acme/app --target " + H + " dist.tgz", Op{Kind: Release, Repo: "acme/app", Deny: "a release with assets is not gated by parley; upload them after"}},
		{"gh release create -R acme/app", Op{Kind: Release, Repo: "acme/app", Deny: "name the tag"}},
		{"gh release create v1 --target " + H, Op{Kind: Release, Deny: "name the repo with -R owner/name"}},
		{"gh release edit v1 -R acme/app --tag v2 --target " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Deny: "a rename of the tag is not allowed"}},
		{"gh release create v1 -R acme/app --target $SHA", Op{Kind: Release, Deny: "the repo, the tag or the target is not literal"}},
		{"gh api -X POST repos/acme/app/releases -f tag_name=v1 -f target_commitish=" + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Head: H}},
		{"gh api repos/acme/app/releases -f tag_name=v1", Op{Kind: Release, Repo: "acme/app", Tag: "v1", Deny: "give -f tag_name=<tag> and -f target_commitish=<the full commit id>"}},
		{"gh api -X PATCH repos/acme/app/releases/9 --input r.json", Op{Kind: Release, Repo: "acme/app", Deny: "give -f tag_name=<tag> and -f target_commitish=<the full commit id>"}},
		{"git tag v1.2.3 " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"git tag -a v1.2.3 -m 'notes' " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"git tag v1.2.3", Op{Kind: Release, Tag: "v1.2.3", Deny: "pin the commit: git tag <tag> <the full commit id>"}},
		{"git tag $T " + H, Op{Kind: Release, Deny: "the tag, the commit or a flag is not literal"}},
		{"git push origin " + H + ":refs/tags/v1.2.3", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"git push origin refs/tags/v1.2.3", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Deny: "push the tag as <the full commit id>:refs/tags/<tag>"}},
		{"git push origin v1.2.3", Op{Kind: Release, Tag: "v1.2.3", Deny: "push the tag as <the full commit id>:refs/tags/<tag>"}},
		{"git push --tags", Op{Kind: Release, Deny: "push one tag as <the full commit id>:refs/tags/<tag>"}},
		{"git push --follow-tags origin feature", Op{Kind: Release, Deny: "push one tag as <the full commit id>:refs/tags/<tag>"}},
		{"git push other " + H + ":refs/tags/v1", Op{Kind: Release, Tag: "v1", Head: H, Deny: "the gate cannot tell which repo the remote is"}},
		{"gh workflow run release.yml -R acme/app -f tag=v1 -f sha=" + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Head: H}},
		{"gh workflow run Release -R acme/app -f version=v1", Op{Kind: Release, Repo: "acme/app", Tag: "v1", Deny: "give the workflow -f tag=<tag> and -f sha=<the full commit id>"}},
		{"gh workflow run release.yml -f tag=v1", Op{Kind: Release, Deny: "name the repo with -R owner/name"}},
		{"gh workflow run $WF -R acme/app", Op{Kind: Release, Deny: "the workflow, the repo or a field is not literal"}},

		// delete
		{"gh repo delete acme/app --yes", Op{Kind: Delete, Repo: "acme/app", Target: "acme/app"}},
		{"gh repo delete --yes", Op{Kind: Delete, Deny: "name the repo as owner/name"}},
		{"gh release delete v1 -R acme/app -y", Op{Kind: Delete, Repo: "acme/app", Target: "v1"}},
		{"gh release delete v1", Op{Kind: Delete, Deny: "name the repo with -R owner/name"}},
		{"gh release delete -R acme/app", Op{Kind: Delete, Deny: "name one tag and the repo in plain text"}},
		{"gh api -X DELETE repos/acme/app/git/refs/heads/x", Op{Kind: Delete, Repo: "acme/app", Target: "repos/acme/app/git/refs/heads/x"}},
		{"gh api --method delete orgs/acme/hooks/1", Op{Kind: Delete, Target: "orgs/acme/hooks/1"}},
		{"git push origin --delete old", Op{Kind: Delete, Repo: "acme/app", Target: "old"}},
		{"git push origin :refs/heads/old", Op{Kind: Delete, Repo: "acme/app", Target: "old"}},
		{"git push -d origin main", Op{Kind: Delete, Deny: "a delete of main or master is never allowed"}},
		{"git push -f origin main", Op{Kind: Delete, Deny: "a force push to main or master is never allowed"}},
		{"git push origin +HEAD:main", Op{Kind: Delete, Deny: "a force push to main or master is never allowed"}},
		{"git push --force-with-lease origin master", Op{Kind: Delete, Deny: "a force push to main or master is never allowed"}},

		// never
		{"kubectl get pods", Op{Deny: "kubectl is never allowed here: the cluster in the environment can be production"}},
		{"KUBECONFIG=x helm list", Op{Deny: "helm is never allowed here: the cluster in the environment can be production"}},
		{"git push --all", Op{Deny: "push branches by name, not --all, --mirror or --prune"}},
		{"git push --mirror x", Op{Deny: "push branches by name, not --all, --mirror or --prune"}},
		{"git push --repo=origin", Op{Deny: "name the remote as a word, not with --repo"}},
		{"git push $F origin", Op{Deny: "a flag of the push is not literal"}},
		{"git push $R main", Op{Deny: "a flag of the push is not literal"}},
		{"git push origin $B", Op{Deny: "a flag of the push is not literal"}},
		{"git push origin a:main b:master", Op{Kind: Merge, Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}},
		{"git push origin x:refs/tags/a " + H + ":refs/tags/b", Op{Kind: Release, Repo: "acme/app", Tag: "a", Deny: "push the tag as <the full commit id>:refs/tags/<tag>"}},
		{"git push origin " + H + ":refs/tags/a " + H + ":refs/tags/b", Op{Kind: Release, Deny: "push one gated ref at a time"}},
		{"gh api -X PATCH repos/acme/app/git/refs/heads/main -f sha=" + H, Op{Deny: "a change of a git ref through the API; use gh pr merge or a pinned tag"}},
		{"gh api repos/acme/app/actions/workflows/r.yml/dispatches -f ref=main", Op{Deny: "a workflow dispatch through the API; use gh workflow run"}},
		{"gh api graphql -f query='mutation { mergePullRequest(input:{}) { clientMutationId } }'", Op{Deny: "a GraphQL mutation that merges, releases or deletes; use gh pr merge, gh release or gh repo delete"}},
		{"gh api graphql --input q.json", Op{Deny: "a GraphQL call from a file; the gate cannot read it"}},
		{"gh api $P -X DELETE", Op{Deny: "the API path is not literal"}},
		{"$GH pr merge 1", Op{Deny: "the program name is not literal; write gh or git"}},
		{"$(which git) push origin main", Op{Deny: "the program name is not literal; write gh or git"}},
		{"echo gh pr merge 1 | sh", Op{Deny: "sh reads its script from a pipe; write the command out"}},
	} {
		got := opOf(t, c.line, testRepos)
		got.What = ""
		if got != c.want {
			t.Errorf("%q:\n got  %+v\n want %+v", c.line, got, c.want)
		}
	}
}

func TestClassifyPlainCommands(t *testing.T) {
	for _, line := range []string{
		`echo "gh pr merge 1"`,
		`gh pr view 1`, `gh pr list`, `gh`, `gh pr`, `gh release list`, `gh release view v1`,
		`gh api repos/acme/app/pulls`, `gh api -X GET repos/acme/app/pulls/1/merge`, `gh api`,
		`gh api -X POST repos/acme/app/issues -f title=x`, `gh api graphql -f query='{ viewer { login } }'`,
		`gh workflow run ci.yml`, `gh workflow run`, `gh repo view`,
		`git status`, `git`, `git -C`, `git push origin feature`, `git push`, `git push origin HEAD`,
		`git push -u origin feature:feature`, `git tag`, `git tag -l`, `git tag -d v1`, `git tag --points-at HEAD`,
		`git commit -m "git push origin main"`, `grep kubectl notes.md`, `$EDITOR file`, `"$(git rev-parse --show-toplevel)/run.sh" x`,
	} {
		if op := opOf(t, line, testRepos); op != (Op{}) {
			t.Errorf("%q: %+v, want not gated", line, op)
		}
	}
}

// A push that names no branch pushes the branch checked out. When the gate
// cannot tell which branch that is, it denies.
func TestClassifyPushOfTheCheckedOutBranch(t *testing.T) {
	onMain := FakeRepos{BranchName: "main", Remotes: testRepos.Remotes}
	unknown := FakeRepos{}
	for _, c := range []struct {
		line  string
		repos Repos
		deny  string
	}{
		{"git push", onMain, "a push to main or master"},
		{"git push origin HEAD", onMain, "a push to main or master"},
		{"git push", unknown, "name the remote and the branch"},
		{"git push origin HEAD", unknown, "name the branch, not HEAD"},
		{"git push origin feature", unknown, ""},
	} {
		op := opOf(t, c.line, c.repos)
		if c.deny == "" && op.Deny != "" || !strings.Contains(op.Deny, c.deny) {
			t.Errorf("%q: %+v, want %q", c.line, op, c.deny)
		}
	}
}

func TestClassifyMoreForms(t *testing.T) {
	for _, c := range []struct{ line, deny string }{
		{"gh pr merge 3 -R a/b --match-head-commit " + head + " -x$X", "the repo or the head is not literal"},
		{"gh release create v1 -R a/b -R c/d --target " + head, "name the repo once"},
		{"gh release create v1 -R abc --target " + head, "-R must be owner/name"},
	} {
		if op := opOf(t, c.line, testRepos); op.Deny != c.deny {
			t.Errorf("%q: %+v, want %q", c.line, op, c.deny)
		}
	}

	if op := opOf(t, "gh api -X PUT", testRepos); op != (Op{}) {
		t.Errorf("gh api with no path: %+v", op)
	}

	if op := opOf(t, "A-B=1 gh pr merge 1", testRepos); op.Kind != "" {
		t.Errorf("A-B=1 is the program, not an env prefix: %+v", op)
	}
}
