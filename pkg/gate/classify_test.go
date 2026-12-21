package gate

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

var testRepos = FakeRepos{Remotes: map[string]string{"origin": "acme/app", "up": "acme/up"}}

// opOf classifies the first command of a line that is gated or denied.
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

// The forms a person can approve, and what each names.
func TestClassifyApprovableForms(t *testing.T) {
	H := head
	for _, c := range []struct {
		line string
		want Op // What is not compared
	}{
		{"gh pr merge 31 -R acme/app --squash --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr -R acme/app merge 31 --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr --repo=acme/app merge 31 --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr -Racme/app merge 31 --admin --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H, Notes: ", --admin (it skips the rules of the branch)"}},
		{"gh pr merge --repo=acme/app '#31' --auto --match-head-commit=" + strings.ToUpper(H), Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H, Notes: ", --auto (GitHub merges it later, when its checks pass)"}},
		{"gh pr merge -Racme/app 31 --match-head-commit " + H + " -b \"$BODY\"", Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge https://github.com/acme/app/pull/31 --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge https://github.com/acme/app/pull/31 -R ACME/app --match-head-commit " + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh pr merge -R acme/app --match-head-commit " + H + " -- 31", Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh api -X PUT repos/acme/app/pulls/31/merge -f sha=" + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh api --method=put 'https://api.github.com/repos/acme/app/pulls/31/merge?x=1' -F sha=" + H, Op{Kind: Merge, Repo: "acme/app", PR: 31, Head: H}},
		{"gh release create v1.2.3 -R acme/app --target " + H + " --notes x", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"gh release -R acme/app edit v1.2.3 --target " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"gh api -X POST repos/acme/app/releases -f tag_name=v1 -f target_commitish=" + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Head: H}},
		{"gh workflow run 123456 -R acme/app -f tag=v1 -f sha=" + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Head: H, Run: "123456"}},
		{"gh workflow -R acme/app run release.yml --ref main -f version=v1 -f commit=" + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1", Head: H, Run: "release.yml@main"}},
		{"git tag v1.2.3 " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"git tag -a v1.2.3 -m 'notes' " + H, Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"git push origin " + H + ":refs/tags/v1.2.3", Op{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: H}},
		{"gh release delete v1 -R acme/app -y", Op{Kind: Delete, Repo: "acme/app", Target: "v1"}},
		{"gh api -X DELETE repos/acme/app/git/refs/heads/x", Op{Kind: Delete, Repo: "acme/app", Target: "repos/acme/app/git/refs/heads/x"}},
		{"git push origin --delete old", Op{Kind: Delete, Repo: "acme/app", Target: "old"}},
		{"git push up :refs/heads/old", Op{Kind: Delete, Repo: "acme/up", Target: "old"}},
	} {
		got := opOf(t, c.line, testRepos)
		got.What = ""
		if got != c.want {
			t.Errorf("%q:\n got  %+v\n want %+v", c.line, got, c.want)
		}
	}
}

// The safe list: these run with no approval.
func TestClassifySafeList(t *testing.T) {
	for _, line := range []string{
		`echo "gh pr merge 1"`, `grep -r kubectl .`, `which gh`, `command -v kubectl`, `ls`, `go test ./...`, `[ -f x ]`,
		`git status`, `git log --oneline -5`, `git diff HEAD~1`, `git show HEAD`, `git branch`, `git branch -D old`,
		`git add -A`, `git add *.go`, `git commit -m "fix helm chart"`, `git commit -m "$(cat <<'EOF'
It's done
EOF
)"`, `git stash`, `git fetch origin`, `git pull`, `git pull --rebase`, `git rev-parse HEAD`, `git worktree add ../x`,
		`git checkout -b feature`, `git switch main`, `git merge feature`, `git rebase main`,
		`git tag`, `git tag -l`, `git tag --list 'v*'`, `git tag -d old`, `git config --get user.name`, `git config --list`,
		`git remote`, `git remote -v`, `git remote get-url origin`, `git -C /x status`, `git --no-pager log`,
		`git --version`, `git`, `git fetch origin main`, `git fetch git@github.com:acme/app.git`, `git fetch --depth 1 https://github.com/a/b`,
		`git push -u origin HEAD:refs/heads/feature/x`, `git push --set-upstream origin HEAD:refs/heads/feature`,
		`git push origin abc123:refs/heads/fix-1`,
		`gh`, `gh --version`, `gh pr view 31`, `gh pr list -R acme/app`, `gh pr create --title t --body "$(cat b.md)"`,
		`gh pr diff 1`, `gh pr checks 1`, `gh pr comment 1 -b hi`, `gh issue view 2`,
		`gh pr edit 1 --add-label x`, `gh pr edit 1 --add-label x --remove-label "a b"`, `gh pr edit 1 -R acme/app -t "New title"`,
		`gh pr edit 1 --title "a = b" --body "$(cat b.md)"`, `gh pr edit 1 --body="$(cat b.md)"`, `gh pr -R acme/app edit 1 -F b.md`,
		`gh pr edit 1 --body-file - <<'X'
--base main
X`, `gh pr edit 1 --title "--base main"`, `gh pr edit 1 --add-reviewer ana --remove-milestone`,
		`gh issue edit 2 --title t --body-file b.md`, `gh issue edit 2 3 --add-label x`, `gh issue edit 2 --add-assignee @me`,
		`gh pr create --title "$T" --body "${B}"`, `gh pr comment 1 --body "$(cat <<'X'
$@ and {a,b}
X
)"`,
		`gh pr edit 1 -h`, `gh issue edit --help`, `gh pr list --json number --jq '.[0].number'`,
		`gh pr edit 1 --title "${X}[bot]" --body "${X:0:7} ${X:-none} ${X#v} ${X%.md} ${X/a/b} ${#X} ${a[0]} ${a[*]} $* $1 ${1} costs $5 $"`,
		`gh issue create -t t -b b`, `gh run view 9`, `gh run list`, `gh run watch 9`, `gh release view v1`,
		`gh release list`, `gh repo view acme/app`, `gh auth status`, `gh workflow list`,
		`gh api repos/acme/app/pulls/1`, `gh api -X GET repos/acme/app/pulls -f state=open`, `gh api '/repos/acme/app/commits?per_page=5'`, `export A=1 B`,
		`curl -s https://example.com`, `foo "" x`, `find . -name x -exec ;`, `export PATH=/x:$PATH`, `export NO_COLOR=1`,
	} {
		if op := opOf(t, line, testRepos); op != (Op{}) {
			t.Errorf("%q: %+v, want allowed", line, op)
		}
	}
}

// An edit changes words and labels. It never moves a pull request, and the
// shell never adds a flag or names one.
func TestClassifyRefusesAnEditThatMoves(t *testing.T) {
	for line, why := range map[string]string{
		`gh pr edit 1 --base main`:                            "a new base",
		`gh pr edit 1 --base=main`:                            "a new base",
		`gh pr edit 1 -B main`:                                "a new base",
		`gh pr edit 1 -Bmain`:                                 "a new base",
		`gh pr edit 1 -B=main --title t`:                      "a new base",
		`gh pr edit 1 --title t --base "$B"`:                  "a new base",
		`gh pr -R acme/app edit --base main 1`:                "a new base",
		`gh pr edit 1 --add-label x --base main`:              "a new base",
		`gh pr edit 1 --other x`:                              "not one that the gate knows",
		`gh issue edit 1 --state closed`:                      "not one that the gate knows",
		`gh pr edit 1 -R acme/app -R other/x -t t`:            "name the repo once",
		`gh pr edit 1 --hostname ghe.example -t t`:            "another host",
		`gh pr edit 1 --"$X"=main`:                            "the name of a flag is not literal",
		`gh pr edit 1 --b"$X"=main`:                           "not literal",
		`gh pr edit 1 --{title,base}=main`:                    "not literal",
		`gh pr edit 1 --title $X`:                             "in double quotes",
		`gh pr edit 1 --title=$X`:                             "in double quotes",
		`gh pr edit 1 --title $(cat t)`:                       "in double quotes",
		"gh pr edit 1 --title `cat t`":                        "in double quotes",
		`gh pr edit 1 --title ${X}`:                           "in double quotes",
		`gh pr edit 1 --title "$@"`:                           "in double quotes",
		`gh pr edit 1 --title "${X[@]}"`:                      "in double quotes",
		`gh pr edit 1 --title "$a[@]"`:                        "in double quotes",
		`gh pr edit 1 --title "$argv[@]"`:                     "in double quotes",
		`gh pr edit 1 --title "$*[@]"`:                        "in double quotes",
		`gh pr edit 1 --title "${=X}"`:                        "in double quotes",
		`gh pr edit 1 --title "$=X"`:                          "in double quotes",
		`gh pr edit 1 --title "$^a"`:                          "in double quotes",
		`gh pr edit 1 --title "$~X"`:                          "in double quotes",
		`gh pr edit 1 --title "${(f)X}"`:                      "in double quotes",
		`gh pr edit 1 --title "${(s: :)X}"`:                   "in double quotes",
		`gh pr edit 1 --title "${(z)X}"`:                      "in double quotes",
		`gh pr edit 1 --title "${!X}"`:                        "in double quotes",
		`gh pr edit 1 --title "${X:-$=Y}"`:                    "in double quotes",
		`gh pr edit 1 --title "${X-$=Y}"`:                     "in double quotes",
		`gh pr edit 1 --title "${a[$i]}"`:                     "in double quotes",
		`gh pr edit 1 --title "${a:^b}"`:                      "in double quotes",
		`gh pr edit 1 --title "${a:|b}"`:                      "in double quotes",
		`gh pr edit 1 "$=X"`:                                  "not literal",
		`gh pr edit 1 $=X`:                                    "not literal",
		`gh pr comment 1 --body x --jq .[0].number`:           "--jq '.[0].x'",
		`gh pr edit 1 --title {a,--base=main}`:                "in double quotes",
		`gh api -X PATCH repos/acme/app/pulls/1 -f title=x`:   "safe list",
		`gh api -X PATCH repos/acme/app/pulls/1 -f base=main`: "safe list",
	} {
		op := opOf(t, line, testRepos)
		if !strings.Contains(op.Deny, why) {
			t.Errorf("%q: %q, want %q", line, op.Deny, why)
		}
	}
}

// An approval names one commit, so no word may bring another one that the gate
// does not see.
func TestClassifyRefusesAHiddenFlagWithAnApproval(t *testing.T) {
	for _, line := range []string{
		"gh release create v1 -R acme/app --target " + head + ` --"$X"=` + head2,
		"gh release create v1 -R acme/app --target " + head + ` --notes $X`,
		"gh release create v1 -R acme/app --target " + head + ` --notes "$@"`,
		"gh release create v1 -R acme/app --target " + head + ` --notes "$a[@]"`,
		"gh release create v1 -R acme/app --target " + head + ` "$=X"`,
		"gh pr merge 31 -R acme/app --match-head-commit " + head + ` --body "${(f)X}"`,
		"gh pr merge 31 -R acme/app --match-head-commit " + head + ` --body "${=X}"`,
		"gh workflow run r.yml -R acme/app -f sha=" + head + ` -f "tag=$a[@]"`,
		"git tag v1 " + head + ` "$=X"`,
		"gh pr merge 31 -R acme/app --match-head-commit " + head + ` --"$X"=other/repo`,
		"gh pr merge 31 -R acme/app --match-head-commit " + head + ` -b $X`,
		"gh workflow run r.yml -R acme/app -f tag=v1 -f sha=" + head + ` --"$X"=sha=` + head2,
		"gh release delete v1 -R acme/app --" + `"$X"=other/repo`,
		"git tag v1 " + head + ` --"$X"=x`,
	} {
		if op := opOf(t, line, testRepos); op.Deny == "" {
			t.Errorf("%q is allowed: %+v", line, op)
		}
	}
}

// Each reproducer of the security review (feat/approval-gate, Fable):
// each is denied with no approval.
func TestClassifyDeniesTheReviewReproducers(t *testing.T) {
	H := head
	for _, line := range []string{
		// B1: gh flag before the subcommand (now read; denied with no approval)
		`gh pr -R acme/app merge 42 --squash`, `gh release -R acme/app create v1.0.0`, `gh workflow -R acme/app run release.yml`,
		// B2: push to main
		`git push`, `git checkout -q main && git merge -q feature && git push`, `git push origin HEAD:heads/main`,
		`git -c remote.origin.push=HEAD:refs/heads/main push origin`, `git -c alias.p=push p origin HEAD:main`,
		`git push origin '+refs/heads/*:refs/heads/*'`, `git push origin main`, `git push origin HEAD:main`,
		// B3: tag push
		`git update-ref refs/tags/v1.0.0 HEAD`, `git push origin tags/v1.0.0`, `git push origin tag rel-9`, `git push origin rel-9`,
		`git push origin refs/tags/v1.0.0`, `git push origin v1.0.0`, `git push --tags`,
		// B4: kubectl and helm
		`K=kubectl; $K delete ns prod`, `"$(command -v kubectl)" get pods`, "`which helm` list", `=kubectl get pods`,
		`noglob kubectl get pods`, `nocorrect kubectl get pods`, `- kubectl get pods`, `find . -maxdepth 0 -exec kubectl get pods \;`,
		`arch -arm64 kubectl get pods`, `op run -- kubectl get pods`, `tmux new -d 'kubectl get pods'`, `kubectl get pods`, `helm list`,
		// B5: gh api paths
		`gh api -X PUT https://api.github.com/repos/acme/app/pulls/42/merge`, `gh api -X PUT 'repos/acme/app/pulls/42/merge?x=1'`,
		`gh api -X PUT repositories/12345/pulls/42/merge`, `gh api repos/acme/app/merges -f base=main -f head=feature`,
		`gh api -X PUT repos/acme/app/contents/README.md -f branch=main -f message=m -f content=eA==`,
		`gh api -X PATCH /repos/acme/app//git/refs/heads/main -f sha=` + H, `gh api -X PATCH repos/acme/app/./git/refs/heads/main -f sha=` + H,
		`gh api -X POST repos/acme/app/actions/workflows/1234/dispatches/ -f ref=main`, `gh api repos/acme/app/dispatches -f event_type=release`,
		`gh api graphql -fquery='mutation{mergePullRequest(input:{pullRequestId:"x"}){clientMutationId}}'`,
		`Q='mutation{mergePullRequest}'; gh api graphql -f query="$Q"`, `gh api graphql -F query=@m.graphql`,
		`gh api https://api.github.com/graphql -f query='mutation{mergeBranch}'`, `gh api graphql -f query='{ viewer { login } }'`,
		`gh api https://ghe.example/api/v3/repos/acme/app/pulls/1`,
		// B6: word tricks
		`gh {pr,merge} 42 -R acme/app`, `m=merge; gh pr $m 42 -R acme/app`, `gh pr "$(echo merge)" 42`, `gh pr $'\x6derge' 42`,
		`noglob gh pr merge 42`, `npx gh pr merge 42`, `setsid gh pr merge 42`, `script -q /dev/null gh pr merge 42`,
		`find . -exec gh pr merge 42 \;`, `echo "pr merge 42" | xargs gh`, `xargs -I{} gh pr {} 42 <<< merge`,
		`trap 'gh pr merge 42' EXIT`, `function f { gh "$@"; }; f pr merge 42`, `sh -c 'eval "$0 $1 $2 $3"' gh pr merge 42`,
		`bash <(echo gh pr merge 42)`, `source <(echo gh pr merge 42)`, `gh alias set m 'pr merge'`, `gh m 42 -R acme/app`,
		`npm exec gh pr merge 42`, `trap "$T" EXIT`,
		// B7: other programs
		`curl -X PUT -H "Authorization: Bearer $(gh auth token)" https://api.github.com/repos/acme/app/pulls/42/merge`,
		`hub merge https://github.com/acme/app/pull/42`, `git send-pack git@github.com:acme/app.git HEAD:refs/heads/main`,
		`wget --method=PUT https://api.github.com/repos/acme/app/pulls/42/merge`,
		// B8: release paths
		`gh workflow run 123456 -R acme/app`, `gh workflow run "Publish" -R acme/app`, `gh workflow run deploy.yml -R acme/app`,
		`gh run rerun 123`, `gh release upload v1.0.0 evil.tgz --clobber`,
		// M1: clustered short flags that hide -R
		`gh release delete v1.0.0 -R acme/app -yRother/repo`, `gh release create v1 -R acme/app --target ` + H + ` -pRother/repo`,
		`gh pr merge 31 -R acme/app --match-head-commit ` + H + ` -sRother/repo`,
		`gh pr merge 31 -R acme/app -R other/repo --match-head-commit ` + H,
		// M2: the host
		`GH_HOST=ghe.example gh pr merge 31 -R acme/app --match-head-commit ` + H,
		`gh api --hostname ghe.example -X PUT repos/acme/app/pulls/31/merge -f sha=` + H,
		`gh pr merge https://ghe.example/acme/app/pull/31 --match-head-commit ` + H,
		`GH_REPO=other/repo gh pr view 1`, `GH_TOKEN=x gh pr view 1`, `export GH_HOST=ghe.example`, `env GH_HOST=x gh pr view 1`,
		`export GH_TOKEN`, `export $V=x`, `gh api repos/acme/app/commits?n=1`,
		`gh pr view 1 --hostname ghe.example`,
		// M6: not gated before
		`gh repo edit acme/app --visibility public --accept-visibility-change-consequences`,
		`gh api repos/acme/app -X PATCH -f private=false`, `gh repo archive acme/app`, `gh repo rename x`,
		`gh pr close 1 --delete-branch`, `git push -vd origin feature`, `gh secret delete X`,
		`gh api -X PUT repos/acme/app/branches/main/protection --input p.json`,
		// git commands not on the safe list
		`git config alias.p push`, `git config remote.origin.push HEAD:main`, `git remote add x url`, `git remote set-url origin x`,
		`git $SUB`, `git --git-dir=/x push origin feature`, `git -c core.sshCommand=x fetch`, `git push origin release/1`,
		`git push origin v2-fix`, `git push origin x y`, `git push origin`, `git push --force origin feature`,
		`git push origin feature --repo=x`, `git push origin x:main`, `git push origin x:feature`, `git push origin :main`,
		`git push -d origin :old`, `git push origin --delete '*'`, `git push other --delete old`, `git push origin abc:refs/tags/v1`,
		`git push other ` + H + `:refs/tags/v1`, `git push origin $B`, `git tag $T ` + H, `git tag v1`, `git ${X} status`,
		`gh -R acme/app pr merge 1`, `gh pr --bogus merge 1`, `gh pr -R`, `gh pr`, `gh $X`, `gh pr comment $N -R $R -b x`,
		`gh api $P`, `gh api a b`, `gh api -X PUT -X GET repos/acme/app/pulls/1`,
		// Round 2: git as a command runner
		`git rebase --exec 'gh pr merge 42 -R acme/app --squash' HEAD~1`, `git rebase -x 'kubectl get pods' HEAD~1`,
		`git rebase --exec='kubectl get pods' HEAD~1`, `git rebase -xkubectl HEAD~1`, `git rebase -ix true HEAD~1`, `git rebase -i HEAD~2`,
		`git bisect run kubectl delete ns prod`, `git fetch --upload-pack='kubectl get pods;git-upload-pack' ../remote.git`,
		`git clone -u 'kubectl get pods' ../remote.git x`, `git clone --upload-pack=x ../remote.git`, `git clone -c core.hooksPath=/x u`,
		`git clone --template=/x u`, `git clone --recurse-submodules u`, `git grep -O'kubectl get pods' x`, `git grep --open-files-in-pager=x y`,
		`git diff --ext-diff`, `git log --ext-diff -p`, `git commit -S -m x`, `git commit --gpg-sign=k -m x`, `git merge -s ours x`,
		`git pull --rebase=interactive`, `git pull --upload-pack=x origin`, `git fetch --config=x origin`,
		`GIT_SSH_COMMAND='kubectl get pods' git fetch origin`, `GIT_EXTERNAL_DIFF='kubectl get pods' git diff`,
		`GIT_EDITOR='kubectl delete ns x' git commit --amend`, `EDITOR=x git commit`, `VISUAL=x git commit`, `PAGER=x git log`,
		`SSH_ASKPASS=x git fetch`, `GIT_ASKPASS=x git fetch`, `GH_DEBUG=api gh pr view 1`,
		`git -c gpg.program=kubectl commit -S -m x`, `git -c core.pager='kubectl get pods' log`, `git -c user.signingkey=x commit -m m`,
		`git --config-env=core.pager=X log`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.push GIT_CONFIG_VALUE_0=refs/heads/feature:refs/heads/main git push origin feature`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.push GIT_CONFIG_VALUE_0=refs/heads/feature:refs/tags/v9.9.9 git push origin HEAD:refs/heads/feature`,
		`GIT_CONFIG_PARAMETERS="'remote.origin.push=refs/heads/feature:refs/heads/main'" git push origin HEAD:refs/heads/feature`,
		`env GIT_DIR=/x git status`, `GIT_WORK_TREE=/x git status`, `export GIT_CONFIG_PARAMETERS=x`, `export EDITOR=x`, `declare -x GH_TOKEN=x`,
		`/Library/Developer/CommandLineTools/usr/libexec/git-core/git-push origin HEAD:main`, `git-receive-pack ../remote.git`,
		`./git-push origin x`, `git-upload-pack .`, `git fetch . HEAD:refs/tags/rel-9 && git push origin rel-9`,
		`git fetch origin +refs/heads/x:refs/tags/v9`, `git pull origin a:b`, `git push origin feature`, `git push -u origin feature`,
		`git push origin +HEAD:refs/heads/x`, `git push origin '+HEAD:refs/heads/x'`, `git push origin +x:refs/heads/x`, `git push origin "$P"HEAD:refs/heads/x`,
		`git push origin +:refs/heads/x`, `git push origin +refs/heads/x`, `git push -u origin \+HEAD:refs/heads/x`,
		`git push --no-verify origin HEAD:refs/heads/x`, `git push origin HEAD:refs/heads/HEAD`,
		`git difftool`, `git mergetool`, `git submodule foreach x`, `git filter-branch`, `git config core.pager x`,
		`git ls-remote --upload-pack=x origin`, `git archive --remote=x HEAD`,
		`git fetch --upload-pa=x origin`, `git ls-remote --upl x origin`, `git rebase --ex x HEAD~1`, `git rebase --inter HEAD~1`,
		`git clone --conf a=b u`, `git archive --rem=x HEAD`, `git archive --r=x HEAD`, `git diff --ext-d`, `git commit --gpg -m x`, `git clone --recurse u`,
	} {
		if op := opOf(t, line, testRepos); op.Deny == "" && op.Kind == "" {
			t.Errorf("%q: allowed, want denied or gated", line)
		}
	}
}

// The reason of a denial says what to do.
func TestClassifyReasons(t *testing.T) {
	H := head
	for _, c := range []struct{ line, deny string }{
		{"gh pr merge 31 --match-head-commit " + H, "name the repo with -R owner/name"},
		{"gh pr merge 31 -R acme/app", "add --match-head-commit <the full head commit id>"},
		{"gh pr merge my-branch -R acme/app", "name the PR by its number or its github.com URL"},
		{"gh pr merge 1 2 -R acme/app", "name one PR by its number"},
		{"gh pr merge https://github.com/acme/app/pull/3 -R acme/b --match-head-commit " + H, "the PR URL and -R name two repos"},
		{"gh pr merge 3 -R acme --match-head-commit " + H, "-R must be owner/name on github.com"},
		{"gh pr merge 3 -R $R --match-head-commit " + H, "the repo is not literal"},
		{"gh pr merge 3 -R acme/app --match-head-commit $H", "the repo or the head is not literal"},
		{"gh release create v1 -R acme/app", "pin the commit with --target <the full commit id>"},
		{"gh release create v1 -R acme/app --target " + H + " dist.tgz", "a release with assets is not gated by parley; upload them after"},
		{"gh release create -R acme/app", "name the tag"},
		{"gh release create v1 -R acme/app --target $S", "the repo, the tag or the target is not literal"},
		{"gh release edit v1 -R acme/app --tag v2 --target " + H, "a rename of the tag is not allowed"},
		{"gh release delete -R acme/app", "name one tag"},
		{"gh repo delete acme/app --yes", neverRepo},
		{"gh api -X DELETE /repos/Acme/app/", neverRepo},
		{"gh api -X DELETE repos/acme/app/git/refs/tags/v1", neverTag},
		{"gh api -X DELETE repos/acme/app/git/refs/tags/any", neverTag},
		{"gh api -X DELETE repos/acme/app/git/refs/heads/Main", neverMain},
		{"gh release delete v1 -R acme/app --cleanup-tag -y", neverTag},
		{"git push origin --delete v1.2.3", neverTag},
		{"git push origin :refs/tags/other", neverTag},
		{"git push origin --delete 1.0.0-rc.1", neverTag},
		{"gh workflow run r.yml -R acme/app -f tag=$T", "the workflow, the repo or a field is not literal"},
		{"gh workflow run r.yml -R acme/app -f tag=v1", "name one workflow, and give it -f tag=<tag> and -f sha=<the full commit id>"},
		{"gh api -X PUT repos/acme/app/pulls/31/merge", "give -f sha=<the full head commit id>"},
		{"gh api repos/acme/app/releases -f tag_name=v1", "give -f tag_name=<tag> and -f target_commitish=<the full commit id>"},
		{"gh api -X PUT -X GET repos/acme/app/pulls/1", "name the method once"},
		{"gh api https://ghe.example/repos/a/b", "a full URL of another host"},
		{"git tag v1.2.3", "pin the commit: git tag <tag> <the full commit id>"},
		{"git push origin HEAD:refs/heads/refs/tags/v1", "git reads refs/tags/v1 as a ref, not a branch name"},
		{"git push origin HEAD:refs/heads/release-2", "the branch release-2 can start a release; ask your user to push it"},
		{"git push other " + H + ":refs/tags/v1", "the gate cannot tell which repo the remote is"},
		{"git push origin abc:refs/tags/v1", "push the tag as <the full commit id>:refs/tags/<tag>"},
		{"git push other --delete old", "the gate cannot tell which repo the remote is"},
		{"git push -d origin :old", "use --delete <branch> or :<branch>, not both"},
		{"git push origin :main", "a delete of main, master, HEAD or a name that is not plain is never allowed"},
		{"git push origin x:feature", pushForm},
		{"git push origin rel-9", pushForm},
		{"git push origin HEAD:refs/heads/feature..x", "the branch name feature..x is not a plain name"},
		{"git push --force origin feature", "the flag --force does not say what it removes. " + forceForm},
		{"git rebase --exec 'gh pr merge 1' HEAD~1", "the flag --exec makes git run another program; ask your user to run it"},
		{"git fetch . HEAD:refs/tags/rel-9", "a fetch refspec with a destination (HEAD:refs/tags/rel-9) can write a tag or main; fetch without one, or to a new branch"},
		{"GIT_SSH_COMMAND=x git fetch", "a variable in front of git (GIT_SSH_COMMAND) can change what it runs or where it goes; only PARLEY_APPROVAL, PARLEY_CHANNEL and settings such as NO_COLOR=1, LC_ALL=C or GIT_EDITOR=true may stand there"},
		{"/usr/libexec/git-core/git-push origin HEAD:main", "a git program called by its own name (git-push, git-receive-pack, …) is never allowed; use git <command>"},
		{"export GIT_EDITOR=x", "setting GIT_EDITOR: it changes what gh or git run, or where they go"},
		{"kubectl get pods", "kubectl is never allowed here: the cluster in the environment can be production. For a local kind cluster: parley kind <cluster> kubectl <args>"},
		{"echo x | xargs gh pr view", "xargs or find -exec adds words the gate cannot see"},
		{"gh pr -R acme/app -R other/x comment 1 -b x", "name the repo once"},
		{"gh pr comment 1 -x$X", "an argument or the name of a flag is not literal: write it out"},
		{"gh pr comment 1 -b x -R $R", "the repo is not literal"},
		{"gh release create v1 --target " + H, "name the repo with -R owner/name"},
		{"gh release delete v1", "name the repo with -R owner/name"},
		{"gh release delete v1 -R a/b --hostname x", "--hostname sends gh to another host"},
		{"gh workflow run x --hostname h", "--hostname sends gh to another host"},
		{"gh workflow run x -f tag=v -f sha=" + H, "name the repo with -R owner/name"},
		{"gh pr merge -R a/b --match-head-commit " + H + " -- $N", "the repo or the head is not literal"},
		{"git -$X status", "a flag of git is not literal"},
		{"git -c $K commit", "only -C and --no-pager may stand before the git command: -c and other settings can change what it runs"},
		{"git commit -m x $F", ""},
		{"git log -$X", "a flag that is not literal"},
		{"git config --unset x", "not on the gate's safe list. A merge, a release or a delete needs a person's approval: parley post --kind ask_<kind> --action, then PARLEY_APPROVAL=<question id> PARLEY_CHANNEL=<channel> in front. For anything else, ask your user to run it"},
	} {
		if op := opOf(t, c.line, testRepos); op.Deny != c.deny {
			t.Errorf("%q:\n got  %q\n want %q", c.line, op.Deny, c.deny)
		}
	}
}

// The shell gives the words after a ( ) to the same program, so they count: a
// flag there can turn a read into a merge.
func TestClassifyReadsTheWordsAfterAParenthesis(t *testing.T) {
	for _, line := range []string{
		`gh api repos/acme/app/pulls/1/merge <(true) -X PUT`, `gh api repos/acme/app/pulls/1/merge >(cat) -X PUT`,
		`gh api repos/acme/app/pulls/1/merge (x|y) -X PUT`, `gh api repos/acme/app/pulls/1/merge x(N) -X PUT`,
		`gh api repos/acme/app/pulls/1/merge =(true) -X PUT`, `gh <(true) pr merge 1`, `gh pr comment 1 <(true) -R evil/app`,
		`git push origin x:refs/heads/x <(true) main`, `git fetch <(true) --upload-pack=x`, `git <(true) push origin main`,
		`bash <(echo gh pr merge 1)`, `bash -- <(echo gh pr merge 1)`, `GIT_SSH_COMMAND=x A=(1) git fetch origin`,
		`export A=(1) GIT_SSH_COMMAND=x`, `echo "$(case x in x) gh pr merge 1;; esac)"`,
		`gh api repos/acme/app/pulls/1/merge > >( (case x in x) ;; esac) ; true) -X PUT`, `gh api repos/acme/app/pulls/1/merge > >(time case x in x);; esac) -X PUT`,
		`gh api repos/acme/app/pulls/1/merge > >('esac'; case x in x);; esac) -X PUT`, `gh api repos/acme/app/pulls/1/merge > >(function f { case x in x) ;; esac; }; true) -X PUT`,
		`gh api repos/acme/app/pulls/1/merge > $( (case x in x) ;; esac); echo o) -X PUT`, `gh api repos/acme/app/pulls/1/merge > "$( (case x in x) ;; esac); echo o; : ";" )" -X PUT`,
		`git fetch $( (case x in x) ;; esac); echo origin) --upload-pack=x`, `gh api repos/acme/app/pulls/1/merge >o$(((1))) -X PUT`,
		`gh api repos/acme/app/pulls/1/merge >o$(( 2*(1+(2)) )) -X PUT`, `git fetch origin 2>o$(((1))) --upload-pack=x`, `echo $((gh pr merge 1) ; (true))`,
		"(( x = 1<<2 ))\ngh pr merge 1\n2", "for ((i=1<<2; i<9; i++)); do :; done\ngh pr merge 1\n2", `time case x in (x) gh pr merge 1;; esac`, `(( $(gh pr merge 1) ))`,
		`GIT_SSH_COMMAND=x A=() git fetch origin`,
	} {
		cmds, err := Parse(line, "/work")
		denied := err != nil
		for _, c := range cmds {
			op := Classify(c, testRepos)
			denied = denied || op.Deny != "" || op.Kind != ""
		}

		if !denied {
			t.Errorf("%q passes", line)
		}
	}

	// A pattern can be several words, also in a merge that has an approval.
	if op := opOf(t, "gh pr merge 31 -R acme/app --match-head-commit "+head+" --subject x(N)", testRepos); op.Deny == "" {
		t.Errorf("a pattern in a merge: %+v", op)
	}

	for _, line := range []string{
		`diff <(git show HEAD:a) <(git show HEAD~1:a)`, `comm -12 <(git branch) <(sort x)`, `while read x; do echo "$x"; done < <(gh pr list)`,
		`ls *(N) x`, `A=(1 2); A+=(3); echo "${A[0]}"`, `f() { git status; }; f`, `[[ $x =~ ^(a|b)$ ]] && git status`,
		`case "$x" in (a) git status;; b) git log;; esac`, `(cd x && git status) && (git log)`, `go test ./... > >(tee log) 2>&1`,
		`declare -a arr=()`, `f() { local out=(); git status; }; f`, `time (git status)`, `if (( $(ls | wc -l) > 3 )); then git status; fi`, `x=$(case "$b" in (a) echo 1;; esac); echo $x`,
		`echo $(( (1+2)*3 )) $(( $(wc -l < f) + 1 ))`,
	} {
		if op := opOf(t, line, testRepos); op.Deny != "" || op.Kind != "" {
			t.Errorf("%q: %+v", line, op)
		}
	}
}

// parley kind chooses the cluster itself, so its words are not the gate's.
func TestClassifyLetsParleyKindRun(t *testing.T) {
	for _, line := range []string{
		`parley kind dev kubectl get pods -A`, `parley kind "$C" helm list`, `timeout 5 parley kind dev kubectl get pods | grep x`,
		`for i in 1 2; do parley kind dev kubectl get ns; sleep 1; done`, `parley kind dev kubectl apply -f <(cat x)`,
	} {
		if op := opOf(t, line, testRepos); op.Deny != "" || op.Kind != "" {
			t.Errorf("%q: %+v", line, op)
		}
	}

	for _, line := range []string{
		`parley kind dev kubectl get pods; kubectl get pods`, `parley post x kubectl`, `parley "$X" kubectl get pods`, `parley kind dev kubectl get $(gh pr merge 1)`,
		`parleykind kubectl`, `ssh kind kubectl delete ns x`, `other kind dev kubectl get pods`,
		`parley kindly dev kubectl get pods`, `parley kind-x dev kubectl get pods`,
	} {
		if op := opOf(t, line, testRepos); op.Deny == "" && op.Kind == "" {
			t.Errorf("%q passes", line)
		}
	}
}

// A read runs with a variable in its words: whatever the variable is, a read
// changes nothing.
func TestClassifyLetsAReadHoldAVariable(t *testing.T) {
	for _, line := range []string{
		`gh pr view "$N" -R "$R" --json state --jq .state`, `gh pr view $N -R $R`, `gh run watch $ID -R acme/app --exit-status`,
		`gh run view $ID --json jobs -q '.jobs[]'`, `gh pr list --repo acme/$r --json number --jq .[0].number`, `gh repo list acme --limit 5`,
		`gh run list --commit $(git rev-parse HEAD)`, `gh pr checks "$N"`, `gh secret list -R acme/app`,
		`gh release download v1 -R acme/app -p SHA256SUMS -D out`, `gh api rate_limit`,
		`gh api "repos/acme/app/pulls/$N"`, `gh api "repos/$R/pulls?state=open" --jq '.[].number'`, `gh api "/repos/acme/app/commits/$SHA" -q .sha`,
		`git ls-remote origin refs/heads/main`, `git merge-tree --write-tree HEAD origin/main`, `git archive HEAD -o x.tar`, `git cherry main`,
		`git config user.email`, `git -c user.name="$N" -c user.email=a@b.c commit -qm x`, `git -c http.postBuffer=1048576000 fetch origin`,
		`git -c commit.gpgsign=false commit -m x`, `git push -q -u origin HEAD:refs/heads/x`, `git push --dry-run origin HEAD:refs/heads/x`,
		`curl -s "http://127.0.0.1:$PORT/status"`, `curl -sSf -o "$D/x" -H "Authorization: Bearer $T" "https://example.com/a/$P?q=$Q"`,
		`curl -sfo "$D/x" https://example.com/x`, `curl -s --max-time "$S" "http://localhost:$PORT"`, `gitleaks git . --no-banner`, `set -- $(ls)`,
	} {
		if op := opOf(t, line, testRepos); op.Deny != "" || op.Kind != "" {
			t.Errorf("%q: %+v, want allowed", line, op)
		}
	}
}

// A variable never hides a write, another program or the host of a call.
func TestClassifyRefusesAVariableThatCanWrite(t *testing.T) {
	for _, line := range []string{
		`gh pr view "$(gh pr merge 1)"`, `gh pr comment "$N" -b x`, `gh pr $V 1`, `gh $G view 1`, `gh pr view 1; gh pr merge "$N"`,
		`gh api "repos/acme/app/pulls/$N/merge" -X PUT`, `gh api "repos/acme/app/pulls/$N" -f state=closed`, `gh api "repos/acme/app/pulls/$N" --input x`,
		`gh api "repos/acme/app/git/refs/$N" -X DELETE`, `gh api "repos/acme/app/pulls/$N" -X "$M"`, `gh api "repos/acme/app/pulls/$N" "$M"`,
		`gh api repos/acme/app/pulls/$N`, `gh api "$P"`, `gh api "$H/repos/acme/app"`, `gh api "https://ghe.example/repos/$N"`, `gh api "graphql$X"`, `gh api "/${H}repos/acme/app"`,
		`gh api "repos/acme/app/pulls/$N" "--$M"=PUT`, `gh api rate_limit -X POST`, `gh api rate_limit -f a=b`, `gh repo clone acme/app`,
		`git ls-remote --exec=x origin`, `git archive --exec=x HEAD`, `git commit-tree -Skey x`, `git diff-index --ext-diff HEAD`,
		`git config user.email x`, `git config edit`, `git config --edit`, `git config "$K"`,
		`git -c "$K"=x commit`, `git -c "user.name$K=x" commit`, `git -c user.name=$N commit`, `git -c user.name commit`, `git -c commit.gpgsign=true commit`, `git -c "commit.gpgsign=$X" commit`,
		`git -c core.sshCommand="$X" fetch`, `git -c user.name=x push origin main`, `git push -q origin main`, `git push -q -f origin HEAD:refs/heads/x`,
		`curl "https://$H/x" -H "Authorization: Bearer $T"`, `curl "https://ex$H.com/x" -H "Authorization: Bearer $T"`, `curl "https://api.git${X}hub.com/x"`, `curl "https://example.com$X" -H "Authorization: Bearer $T"`, `curl "https://example.com:$P/x" -H "Authorization: Bearer $T"`,
		`curl -o $D/x https://example.com/ -H "Authorization: Bearer $T"`, `curl -K "$F"`, `curl -x "$P" https://example.com/ -H "Authorization: Bearer $T"`, `curl -s "$X" https://example.com/ -H "Authorization: Bearer $T"`,
		`curl -o -H "$URL"`, `curl -oH "$URL" -H "Authorization: Bearer $T"`, `curl -H "$T" https://api.github.com/x`, `wget "https://example.com/$X"`,
		`export "$X"`, `set -A GIT_SSH_COMMAND x`, `set "$X"`,
	} {
		if op := opOf(t, line, testRepos); op.Deny == "" && op.Kind == "" {
			t.Errorf("%q: allowed, want denied or gated", line)
		}
	}
}

// refused says that a line does not run without an approval.
func refused(line string) bool {
	found, _, why := readGated(Request{Line: line, Dir: "/work"}, Deps{Repos: testRepos})
	return why != "" || slices.ContainsFunc(found, func(g gated) bool { return g.approval.Text == "" })
}

// A pager, an editor and the like run what their variable says.
func TestACommandInAVariable(t *testing.T) {
	for _, line := range []string{
		`PAGER='kubectl delete ns x' man ls`, `MANPAGER='gh pr merge 1' man ls`, `EDITOR='kubectl delete ns x' crontab -e`, `VISUAL='helm list' crontab -e`,
		`KUBE_EDITOR='kubectl delete ns x #"' other`, `KUBECTL_EXTERNAL_DIFF='kubectl delete ns x' other`, `LESSOPEN='|kubectl get pods' less x`, `BROWSER='gh pr merge 1' other`,
		`env PAGER='kubectl get pods' man ls`, `sudo EDITOR='kubectl get pods' visudo`, `timeout 5 env MANPAGER='less; kubectl get pods' man ls`,
		`EDITOR='sh -c "kubectl get pods"' crontab -e`, `EDITOR="kubectl $X" crontab -e`, `EDITOR="kubectl 'x" crontab -e`, `export MANPAGER='kubectl get pods'`,
		`EDITOR='kubectl get pods' bash -c 'crontab -e'`, `SUDO_ASKPASS='kubectl get pods' sudo -A ls`, `BUILD_COMMAND='git push --force' make`,
		`PARLEY_APPROVAL=q PARLEY_CHANNEL=c PAGER='gh pr merge 42 -R acme/app --squash --match-head-commit 154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0' man ls`,
	} {
		if !refused(line) {
			t.Errorf("%q passes", line)
		}
	}

	for _, line := range []string{
		`PAGER=cat man ls`, `PAGER= man ls`, `EDITOR='code --wait' crontab -e`, `EDITOR="$EDITOR" crontab -e`, `MANPAGER='less -R' man ls`, `LESSOPEN='| lesspipe %s' less x`,
		`PAGER='git log' man ls`, `TITLE='kubectl delete ns x' node x.js`, `MSG='gh pr merge 1' ./say.sh`, `export MANPAGER=less`, `TEST_COMMAND='go test ./...' make`,
		`EDITOR="it's" crontab -e`, `PAGER='man kubectl' man ls`,
	} {
		if refused(line) {
			t.Errorf("%q is refused", line)
		}
	}
}

// checkOf is the answer of the whole gate, for a CLI that does not ask.
func checkOf(line, dir, branch string) Result {
	d, _, _ := deps(Evidence{})
	d.Repos = FakeRepos{Remotes: testRepos.Remotes, Heads: map[string]string{dir: branch}}
	return Check(context.Background(), Request{Line: line, Dir: dir, InDir: true, Session: session, Now: now}, d)
}

// Normal work that changes nothing on GitHub, or that is easy to undo.
func TestNormalWorkPasses(t *testing.T) {
	for _, line := range []string{
		`GIT_EDITOR=true git rebase --continue`, `PAGER=cat git log`, `GH_PAGER=cat gh pr view 1`, `NO_COLOR=1 gh pr list`, `GIT_TERMINAL_PROMPT=0 git fetch`,
		`LC_ALL=C git log`, `TZ=UTC git log`, `export PAGER=cat`, `export GIT_PAGER= GH_PAGER=less`, `git -c core.editor=true rebase --continue`, `git -c core.pager=cat log`,
		`gh api user`, `gh api orgs/acme/repos`, `gh api search/issues -X GET -f q=x`, `gh api 'repos/{owner}/{repo}/pulls'`, `gh api repos/:owner/:repo`, `gh api "user/$X"`,
		`gh api 'repos/acme/app/contents/a b?ref=x'`, `gh api repos/acme/graphql-go/pulls`, `gh api /rate_limit`,
		`gh status`, `gh search prs --author me`, `gh label list`, `gh cache list`, `gh variable list`, `gh ruleset list`, `gh gist list`, `gh org list`, `gh alias list`, `gh config get editor`,
		`gh help pr`, `gh pr --help`, `gh pr merge --help`, `gh release create -h`,
		`gh pr ready 1 -R acme/app`, `gh pr reopen 1 -R acme/app`, `gh pr review 1 -R acme/app --comment -b "$(cat f)"`,
		`git remote update`, `git remote prune origin`, `git submodule status`, `git fsck`, `git gc`, `git show-branch`, `git whatchanged -3`, `git symbolic-ref --short HEAD`,
		`git verify-commit HEAD`, `git notes list`, `git sparse-checkout list`, `git check-ref-format x`, `git update-index --refresh`, `git update-index -q --refresh`,
		`git fetch origin '+refs/pull/31/head:refs/remotes/origin/pr/31'`, `git fetch origin pull/31/head:pr31`, `git fetch origin "pull/$N/head:pr31"`, `git fetch origin x:refs/heads/y`,
		`git push origin HEAD:refs/heads/vendor-update`, `git push origin HEAD:refs/heads/validate-x`, `git push origin HEAD:refs/heads/release-notes`, `git push origin HEAD:refs/heads/releases`,
		`curl -fsS "$BASE_URL/health"`, `curl "$API/v1/x" -d "$BODY"`, `curl -s localhost:$PORT/x`, `curl -XPUT "$B/x" -o "$F"`, `curl -sI "$URL" --head`, `curl --cookie-jar=x -ohub "$URL"`,
		`curl -sL https://github.com/acme/app/releases/download/v1/x.tgz -o x.tgz`, `curl -fsSL "https://github.com/acme/app/releases/download/v$V/x.tgz"`,
		`wget https://github.com/acme/app/archive/refs/heads/main.zip`, `wget "https://github.com/acme/app/releases/latest/download/x_$V.zip"`,
		`$HOME/bin/tool x`, `"$S"/probe.sh`, `"${GOBIN}/tool" -v`, `$(go env GOPATH)/bin/staticcheck ./...`,
		`find . -exec grep -l git {} +`, `find . -name git -delete`, `brew install gh`, `go install github.com/cli/cli/v2/cmd/gh@latest`, `docker run --rm alpine/git status`, `docker pull docker.io/alpine/git`,
		`watch -n 5 gh run list`, `watch 'git status'`,
	} {
		if r := checkOf(line, "/work", "x"); !r.Allow {
			t.Errorf("%q: %s", line, r.Reason)
		}
	}
}

// The forms next to them that can still do harm.
func TestNormalWorkStopsWhereItCanHarm(t *testing.T) {
	auth := ` -H "Authorization: Bearer $T"`
	for _, line := range []string{
		`GIT_EDITOR=x git rebase --continue`, `GIT_EDITOR="$E" git commit`, `PAGER='cat; gh pr merge 1' git log`, `GH_TOKEN= gh pr view 1`, `GIT_SSH_COMMAND=true git fetch`, `LC_ALL="$X" git log`,
		`export PAGER="$P"`, `export GH_HOST=true`, `git -c core.editor=x commit`, `git -c core.pager="$P" log`, `git -c core.sshCommand=true fetch`,
		`gh api graphql -f query=x`, `gh api graphql -X GET`, `gh api user -X PATCH`, `gh api user -f name=x`, `gh api "$P/user"`, `gh api "graphql/$X"`, `gh api https://ghe.example/user`,
		`gh merge-it --help`, `gh pr merge 31 -R acme/app -b --help`, `gh "$X" --help`, `gh pr "$X" --help`, `gh pr -b --help`, `gh status --hostname x`,
		`gh pr review 1 --approve`, `gh pr review 1 -R acme/app --comment -a`, `gh pr review 1 -r -b x`, `gh pr review 1`, `gh pr review 1 -R $R --comment`, `gh pr review 1 --comment --hostname x`,
		`gh pr -R $E view 1`, `gh label delete x`, `gh cache delete x`, `gh variable set X`, `gh config set editor x`, `gh alias set x y`, `gh gist create x`, `gh search`,
		`git submodule update`, `git submodule foreach x`, `git notes add`, `git sparse-checkout set x`, `git symbolic-ref HEAD refs/heads/main`, `git symbolic-ref -d HEAD`, `git symbolic-ref`, `git update-index --assume-unchanged x`, `git submodule "$X"`,
		`git remote set-url origin x`, `git whatchanged --ext-diff`, `git diff-tree --ext-diff x`, `git init --template=/x`,
		`git fetch origin x:refs/tags/v9`, `git fetch origin x:v9`, `git fetch origin x:main`, `git fetch origin x:refs/heads/main`, `git fetch origin "x:$D"`, `git fetch origin "x:a$D"`, `git fetch origin "x:$D/b"`, `git pull origin a:b`,
		`git push origin HEAD:refs/heads/v2`, `git push origin HEAD:refs/heads/v2-fix`, `git push origin HEAD:refs/heads/release`, `git push origin HEAD:refs/heads/Release/1`, `git push origin HEAD:refs/heads/release-1.2`,
		`curl "$URL"` + auth, `curl -s localhost:$PORT/x` + auth, `curl -nsS "$URL"`, `curl -sSu a:b "$URL"`, `curl --netrc "$URL"`, `curl --oauth2-bearer x "$URL"`, `curl --conf x "$URL"`, `curl -Kx "$URL"`, `curl -b x "$URL"`, `curl -E x "$URL"`, `curl -U x "$URL"`,
		`curl "http://127.0.0.1:80@example.com$P"` + auth, `curl "http://localhost:80x$P"` + auth,
		`curl -sL https://github.com/acme/app/releases/download/v1/x.tgz -H "Authorization: token x"`, `curl https://github.com/acme/app/pull/1`, `curl https://api.github.com/repos/acme/app`, `wget --header=x https://github.com/acme/app/archive/x.zip`,
		`curl "https://github.com/$X/releases/download/v1/x"`, `http https://github.com/acme/app/archive/x.zip`, `wget "$URL"`,
		`"$X"it push`, `brew "install$X" gh`, `git submodule "status$X"`, `git symbolic-ref -d`, `git fetch origin x:1.2.3`, `git fetch origin "a$X:pr" "b:$X"`,
		`curl "https://github.com/acme$X/app/releases/download/v1/x"`,
		`$X x`, `"$HOME/bin/"$T x`, `$HOME/bin/gh pr view 1`, `"$D/git" status`, `"$D/kubectl" get pods`, `"$D/git-push" origin x`, `"$D/bash" -c 'kubectl get pods'`, `"$D/" x`, `$D/* x`, `"$D/a b" x`,
		`find . -exec gh pr merge {} +`, `find . -exec npx gh pr view 1 \;`, `brew sh gh`, `npm install gh && npx gh pr merge 1`, `go run gh`, `docker run bitnami/kubectl get pods`, `docker run alpine/git push`, `docker run x gh pr view`, `docker run x alpine/git gh`, `docker run ./git x`, `docker exec x git status`, `docker run git`, `docker run a/git b/git`, `brew "$X" gh`,
		`watch 'kubectl get pods'`, `watch kubectl get pods`, `watch 'gh pr merge 31 -R acme/app'`, `watch "$X"`,
	} {
		if r := checkOf(line, "/work", "x"); r.Allow {
			t.Errorf("%q passes", line)
		}
	}
}

// A push of HEAD goes to the branch that is checked out, when the gate knows it.
func TestPushOfHead(t *testing.T) {
	for _, c := range []struct {
		line, branch, deny string
	}{
		{"git push -u origin HEAD", "feature/x", ""},
		{"git add -A && git commit -m x && git push origin HEAD 2>&1 | tail -3", "x", ""},
		{"git -C /work add x; git --no-pager log; git -c user.name=a commit; git push -q origin HEAD", "x", ""},
		{"git push -u origin HEAD", "main", "names no PR"},
		{"git push -u origin HEAD", "v2", "can start a release"},
		{"git push -u origin HEAD", "", "cannot tell which branch"},
		{"cd /other && git push -u origin HEAD", "x", "cannot tell which branch"},
		{"git -C /other push origin HEAD", "x", "cannot tell which branch"},
		{"popd; git push origin HEAD", "x", "cannot tell which branch"},
		{"pushd /work; popd; git push origin HEAD", "x", "cannot tell which branch"},
		{"(cd /work); git push origin HEAD", "x", "cannot tell which branch"},
		{"cd /work | true; git push origin HEAD", "x", "cannot tell which branch"},
		{"cd /work & git push origin HEAD", "x", "cannot tell which branch"},
		{"false && cd /work; git push origin HEAD", "x", "cannot tell which branch"},
		{"f() { cd /work; }; git push origin HEAD", "x", "cannot tell which branch"},
		{"cd /work/typo; git push origin HEAD", "x", "cannot tell which branch"},
		{"cd /main; (cd /work); git push origin HEAD", "x", "cannot tell which branch"},
		{"cd typo; cd ..; git push origin HEAD", "x", "cannot tell which branch"},
		{"command cd /main; git push origin HEAD", "x", "cannot tell which branch"},
		{"builtin cd /main; git push origin HEAD", "x", "cannot tell which branch"},
		{"eval 'cd /main'; git push origin HEAD", "x", "cannot tell which branch"},
		{"bash -c 'cd /main; git push origin HEAD'", "x", "cannot tell which branch"},
		{"env -C /main git push origin HEAD", "x", "cannot tell which branch"},
		{"git checkout main && git push origin HEAD", "x", "cannot tell which branch"},
		{"git -C /work switch main; git push origin HEAD", "x", "cannot tell which branch"},
		{"git branch -m main; git push origin HEAD", "x", "cannot tell which branch"},
		{"gh pr checkout 5 && git push origin HEAD", "x", "cannot tell which branch"},
		{"git push --force origin HEAD", "x", "name both commits"},
		{"git push origin +HEAD", "x", "name both commits"},
		{"git push origin feature", "x", "Push only as"},
		{"git push", "x", "Push only as"},
	} {
		r := checkOf(c.line, "/work", c.branch)
		if r.Allow != (c.deny == "") || !strings.Contains(r.Reason, c.deny) {
			t.Errorf("%q on %q: %+v, want %q", c.line, c.branch, r, c.deny)
		}
	}

	// The CLI does not say where its shell is.
	d, _, _ := deps(Evidence{})
	d.Repos = FakeRepos{Remotes: testRepos.Remotes, Heads: map[string]string{"/work": "x"}}
	if r := Check(context.Background(), Request{Line: "git push origin HEAD", Dir: "/work", Now: now}, d); r.Allow {
		t.Error("a push of HEAD passes with a directory that is not known")
	}
}

// The commands of gh that pass whatever their words are. A new entry must be
// written here too, by someone who looked at each of its flags.
func TestTheListOfReads(t *testing.T) {
	want := strings.Split("alias list,cache list,config get,config list,gist list,gist view,issue list,issue status,issue view,label list,org list,"+
		"pr checks,pr diff,pr list,pr status,pr view,release list,release view,repo list,repo view,ruleset check,ruleset list,ruleset view,"+
		"run list,run view,run watch,search code,search commits,search issues,search prs,search repos,secret list,variable get,variable list,workflow list,workflow view", ",")
	if got := slices.Sorted(maps.Keys(ghReads)); !slices.Equal(got, want) {
		t.Errorf("ghReads is\n%q, want\n%q", got, want)
	}

	writes := "secret set,secret delete,variable set,variable delete,label create,label edit,label delete,label clone,cache delete,config set,alias set,alias import,alias delete," +
		"gist create,gist edit,gist delete,repo create,repo edit,repo delete,repo archive,repo rename,repo sync,repo fork,repo deploy-key,run cancel,run delete,run rerun," +
		"release create,release upload,release edit,release delete,workflow run,workflow enable,workflow disable,issue delete,issue transfer,issue close,issue lock," +
		"pr merge,pr close,pr update-branch,pr lock,ssh-key add,gpg-key add,extension install,extension exec,auth login,auth token,auth logout,auth refresh,codespace ssh,project delete"
	for _, sub := range strings.Split(writes, ",") {
		if r := checkOf("gh "+sub+" 1 -R acme/app", "/work", "x"); r.Allow {
			t.Errorf("gh %s passes", sub)
		}
	}
}
