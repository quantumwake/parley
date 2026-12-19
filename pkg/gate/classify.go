package gate

// classify.go says what one command does: nothing that the gate guards, a
// merge, a release or a delete (with the target it names), or something that
// is never allowed.
//
// The gated forms:
//
//	merge    gh pr merge; gh api -X PUT repos/O/N/pulls/N/merge; git push to
//	         main or master (never approvable: it names no PR and no head)
//	release  gh release create|edit; gh api -X POST|PATCH repos/O/N/releases;
//	         git tag that makes a tag; git push of a tag; gh workflow run of a
//	         release workflow
//	delete   gh repo delete; gh release delete; gh api -X DELETE; git push
//	         --delete or :branch; a force push to main or master (never)
//	never    kubectl and helm (the ambient cluster can be production); a
//	         command whose script the gate cannot read
//
// A gated command must name its target in full, so that the gate can compare
// it with the approval: gh needs -R owner/name (or a URL), a merge needs
// --match-head-commit, a release needs the commit it tags.

import (
	"regexp"
	"strconv"
	"strings"
)

// Op is what one command does, for the gate.
type Op struct {
	Kind Kind   // "" when the command is not gated
	Deny string // the command is never allowed as written: why
	What string // the command in a few words, for the reason line

	Repo   string // owner/name; "" when the command does not say
	PR     int
	Head   string // the commit the command pins (merge: --match-head-commit)
	Tag    string
	Target string // delete: the branch, tag, repo or API path
}

// Repos tells the gate about the git repository of a directory.
type Repos interface {
	// Branch is the branch checked out in dir.
	Branch(dir string) (string, bool)
	// RemoteRepo is owner/name of a remote (a name or a URL) seen from dir.
	RemoteRepo(dir, remote string) (string, bool)
}

// Classify says what one command does.
func Classify(c Simple, repos Repos) Op {
	if c.Unreadable != "" {
		return Op{Deny: c.Unreadable + "; write the command out", What: "an unreadable command"}
	}

	prog := c.Program()
	args := c.Args[1:]
	switch prog {
	case "kubectl", "helm":
		return Op{Deny: prog + " is never allowed here: the cluster in the environment can be production", What: prog}
	case "gh":
		return classifyGH(args)
	case "git":
		return classifyGit(args, c.Dir, repos)
	case "":
		return dynamicProgram(args, c.Dir, repos)
	}

	return Op{}
}

// dynamicProgram is a command whose name the shell decides ($GH, $(which
// gh)). It is denied when its words would be a gated command of gh or git.
func dynamicProgram(args []Word, dir string, repos Repos) Op {
	for _, op := range []Op{classifyGH(args), classifyGit(args, dir, repos)} {
		if op.Kind != "" || op.Deny != "" {
			return Op{Deny: "the program name is not literal; write gh or git", What: "a command with a dynamic name"}
		}
	}

	return Op{}
}

// flagSet reads the flags of one command: which flags take a value, and the
// short flags that are only switches.
type flagSet struct {
	values map[string]bool
}

func newFlags(withValue string) flagSet {
	f := flagSet{values: map[string]bool{}}
	for _, name := range strings.Fields(withValue) {
		f.values[name] = true
	}

	return f
}

// parsed is a command's arguments, read with a flagSet.
type parsed struct {
	pos     []Word              // the positional words
	flags   map[string][]string // the value of each flag; "" for a switch
	dynName bool                // the name of a flag is dynamic: it can be any flag
	dynVal  map[string]bool     // the flags with a dynamic value
}

// dynamic says whether the name of a flag, or the value of one of names,
// is decided by the shell.
func (p parsed) dynamic(names ...string) bool {
	if p.dynName {
		return true
	}

	for _, n := range names {
		if p.dynVal[n] {
			return true
		}
	}

	return false
}

func (f flagSet) parse(args []Word) parsed {
	p := parsed{flags: map[string][]string{}, dynVal: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w.Text == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}

		if !strings.HasPrefix(w.Text, "-") || w.Text == "-" {
			// A dynamic word can be a flag when the shell expands it.
			p.dynName = p.dynName || w.Dynamic
			p.pos = append(p.pos, w)
			continue
		}

		name, value, inline := strings.Cut(w.Text, "=")
		dyn := w.Dynamic
		if w.Dynamic && !inline {
			p.dynName = true
		}

		if !inline && f.values[name] && i+1 < len(args) {
			i++
			value, dyn = args[i].Text, args[i].Dynamic
		}

		if !inline && !f.values[name] && len(name) > 2 && name[1] != '-' && f.values[name[:2]] {
			name, value = name[:2], name[2:] // -R owner/name written as -Rowner/name
		}

		p.flags[name] = append(p.flags[name], value)
		p.dynVal[name] = p.dynVal[name] || dyn
	}

	return p
}

// one is the single value of a flag under any of its names, and how many
// values there are.
func (p parsed) one(names ...string) (string, int) {
	var all []string
	for _, n := range names {
		all = append(all, p.flags[n]...)
	}

	if len(all) == 0 {
		return "", 0
	}

	return all[len(all)-1], len(all)
}

func (p parsed) has(names ...string) bool {
	_, n := p.one(names...)
	return n > 0
}

// fields are the key=value words of -f, -F, --field and --raw-field.
func (p parsed) fields() map[string]string {
	out := map[string]string{}
	for _, n := range []string{"-f", "-F", "--field", "--raw-field"} {
		for _, kv := range p.flags[n] {
			k, v, _ := strings.Cut(kv, "=")
			out[k] = v
		}
	}

	return out
}

// --- gh ---

var (
	ghPRMerge = newFlags("-R --repo -b --body -F --body-file -t --subject -A --author-email --match-head-commit")
	ghRelease = newFlags("-R --repo --target -n --notes -F --notes-file -t --title --discussion-category --notes-start-tag --tag --latest")
	ghRepoDel = newFlags("-R --repo")
	ghAPI     = newFlags("-X --method -f -F --field --raw-field -H --header --input -q --jq -t --template --hostname -p --preview --cache")
	ghWFRun   = newFlags("-R --repo -r --ref -f -F --raw-field --field")

	prURLRe   = regexp.MustCompile(`^https?://[^/]+/([^/]+/[^/]+)/pull/([0-9]+)/?$`)
	apiRepoRe = regexp.MustCompile(`^repos/([^/]+/[^/]+)(/.*)?$`)
	apiMerge  = regexp.MustCompile(`^repos/([^/]+/[^/]+)/pulls/([0-9]+)/merge$`)
	apiRels   = regexp.MustCompile(`^repos/([^/]+/[^/]+)/releases(/[0-9]+)?$`)
	apiRefs   = regexp.MustCompile(`^repos/[^/]+/[^/]+/git/refs`)
	apiWFDisp = regexp.MustCompile(`^repos/[^/]+/[^/]+/actions/workflows/[^/]+/dispatches$`)
	graphqlRe = regexp.MustCompile(`(?i)mergePullRequest|enablePullRequestAutoMerge|deleteRef|createRef|updateRef|deleteRepository|createRelease|updateRelease|deleteRelease`)
)

func classifyGH(args []Word) Op {
	if len(args) < 2 {
		return Op{}
	}

	group, sub := args[0].Text, args[1].Text
	rest := args[2:]
	switch {
	case group == "pr" && sub == "merge":
		return ghMerge(ghPRMerge.parse(rest))
	case group == "release" && (sub == "create" || sub == "edit"):
		return ghReleaseWrite(sub, ghRelease.parse(rest))
	case group == "release" && sub == "delete":
		return ghReleaseDelete(ghRelease.parse(rest))
	case group == "repo" && sub == "delete":
		return ghRepoDelete(ghRepoDel.parse(rest))
	case group == "workflow" && sub == "run":
		return ghWorkflow(ghWFRun.parse(rest))
	case group == "api":
		return ghAPICall(ghAPI.parse(args[1:]))
	}

	return Op{}
}

// repoFlag is the -R value, checked.
func repoFlag(p parsed) (string, string) {
	repo, n := p.one("-R", "--repo")
	switch {
	case n > 1:
		return "", "name the repo once"
	case n == 0:
		return "", "name the repo with -R owner/name"
	case !repoRe.MatchString(repo):
		return "", "-R must be owner/name"
	}

	return repo, ""
}

func ghMerge(p parsed) Op {
	op := Op{Kind: Merge, What: "gh pr merge"}
	if p.dynamic("-R", "--repo", "--match-head-commit") {
		return deny(op, "the repo or the head is not literal")
	}

	if len(p.pos) != 1 || p.pos[0].Dynamic {
		return deny(op, "name one PR by its number")
	}

	ref := strings.TrimPrefix(p.pos[0].Text, "#")
	if m := prURLRe.FindStringSubmatch(ref); m != nil {
		op.Repo, ref = m[1], m[2]
	}

	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 || !isDigits(ref) {
		return deny(op, "name the PR by its number, not a branch")
	}

	op.PR = n
	flagRepo, count := p.one("-R", "--repo")
	switch {
	case count == 0 && op.Repo == "":
		return deny(op, "name the repo with -R owner/name")
	case count > 1:
		return deny(op, "name the repo once")
	case count == 1 && !repoRe.MatchString(flagRepo):
		return deny(op, "-R must be owner/name")
	case count == 1 && op.Repo != "" && !strings.EqualFold(flagRepo, op.Repo):
		return deny(op, "the PR URL and -R name two repos")
	case count == 1:
		op.Repo = flagRepo
	}

	head, heads := p.one("--match-head-commit")
	if heads != 1 || !headRe.MatchString(strings.ToLower(head)) {
		return deny(op, "add --match-head-commit <the full head commit id>")
	}

	op.Head = strings.ToLower(head)
	return op
}

func ghReleaseWrite(sub string, p parsed) Op {
	op := Op{Kind: Release, What: "gh release " + sub}
	if p.dynamic("-R", "--repo", "--target", "--tag") {
		return deny(op, "the repo, the tag or the target is not literal")
	}

	repo, why := repoFlag(p)
	if why != "" {
		return deny(op, why)
	}

	op.Repo = repo
	if len(p.pos) == 0 || p.pos[0].Dynamic {
		return deny(op, "name the tag")
	}

	if sub == "create" && len(p.pos) > 1 {
		return deny(op, "a release with assets is not gated by parley; upload them after")
	}

	op.Tag = p.pos[0].Text
	if p.has("--tag") {
		return deny(op, "a rename of the tag is not allowed")
	}

	target, n := p.one("--target")
	if n != 1 || !headRe.MatchString(strings.ToLower(target)) {
		return deny(op, "pin the commit with --target <the full commit id>")
	}

	op.Head = strings.ToLower(target)
	return op
}

func ghReleaseDelete(p parsed) Op {
	op := Op{Kind: Delete, What: "gh release delete"}
	repo, why := repoFlag(p)
	if why != "" {
		return deny(op, why)
	}

	if len(p.pos) != 1 || p.pos[0].Dynamic || p.dynamic("-R", "--repo") {
		return deny(op, "name one tag and the repo in plain text")
	}

	op.Repo, op.Target = repo, p.pos[0].Text
	return op
}

func ghRepoDelete(p parsed) Op {
	op := Op{Kind: Delete, What: "gh repo delete"}
	if len(p.pos) != 1 || p.pos[0].Dynamic || !repoRe.MatchString(p.pos[0].Text) {
		return deny(op, "name the repo as owner/name")
	}

	op.Repo, op.Target = p.pos[0].Text, p.pos[0].Text
	return op
}

func ghWorkflow(p parsed) Op {
	if len(p.pos) == 0 || (!p.pos[0].Dynamic && !strings.Contains(strings.ToLower(p.pos[0].Text), "release")) {
		return Op{}
	}

	op := Op{Kind: Release, What: "gh workflow run (release)"}
	if p.pos[0].Dynamic || p.dynamic("-R", "--repo", "-f", "-F", "--field", "--raw-field") {
		return deny(op, "the workflow, the repo or a field is not literal")
	}

	repo, why := repoFlag(p)
	if why != "" {
		return deny(op, why)
	}

	f := p.fields()
	op.Repo, op.Tag = repo, firstOf(f, "tag", "version")
	op.Head = strings.ToLower(firstOf(f, "sha", "head", "commit"))
	if op.Tag == "" || !headRe.MatchString(op.Head) {
		return deny(op, "give the workflow -f tag=<tag> and -f sha=<the full commit id>")
	}

	return op
}

func firstOf(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := m[k]; v != "" {
			return v
		}
	}

	return ""
}

func ghAPICall(p parsed) Op {
	if len(p.pos) == 0 {
		return Op{}
	}

	if p.pos[0].Dynamic {
		return Op{Deny: "the API path is not literal", What: "gh api"}
	}

	endpoint := strings.TrimPrefix(p.pos[0].Text, "/")
	method, _ := p.one("-X", "--method")
	method = strings.ToUpper(method)
	f := p.fields()
	if method == "" {
		method = "GET"
		if len(f) > 0 || p.has("--input") {
			method = "POST"
		}
	}

	if endpoint == "graphql" {
		for _, v := range f {
			if graphqlRe.MatchString(v) {
				return Op{Deny: "a GraphQL mutation that merges, releases or deletes; use gh pr merge, gh release or gh repo delete", What: "gh api graphql"}
			}
		}

		if p.has("--input") {
			return Op{Deny: "a GraphQL call from a file; the gate cannot read it", What: "gh api graphql"}
		}

		return Op{}
	}

	return ghAPIRest(endpoint, method, f, p)
}

func ghAPIRest(endpoint, method string, f map[string]string, p parsed) Op {
	write := method != "GET" && method != "HEAD"
	switch {
	case !write:
		return Op{}
	case method == "DELETE":
		op := Op{Kind: Delete, What: "gh api -X DELETE", Target: endpoint}
		if m := apiRepoRe.FindStringSubmatch(endpoint); m != nil {
			op.Repo = m[1]
		}

		return op
	case apiRefs.MatchString(endpoint):
		return Op{Deny: "a change of a git ref through the API; use gh pr merge or a pinned tag", What: "gh api git/refs"}
	case apiWFDisp.MatchString(endpoint):
		return Op{Deny: "a workflow dispatch through the API; use gh workflow run", What: "gh api dispatches"}
	}

	if m := apiMerge.FindStringSubmatch(endpoint); m != nil {
		op := Op{Kind: Merge, What: "gh api pulls/merge", Repo: m[1]}
		op.PR, _ = strconv.Atoi(m[2])
		op.Head = strings.ToLower(f["sha"])
		if p.dynamic("-f", "-F", "--field", "--raw-field") || !headRe.MatchString(op.Head) || p.has("--input") {
			return deny(op, "give -f sha=<the full head commit id>")
		}

		return op
	}

	if m := apiRels.FindStringSubmatch(endpoint); m != nil {
		op := Op{Kind: Release, What: "gh api releases", Repo: m[1], Tag: f["tag_name"]}
		op.Head = strings.ToLower(f["target_commitish"])
		if p.dynamic("-f", "-F", "--field", "--raw-field") || op.Tag == "" || !headRe.MatchString(op.Head) || p.has("--input") {
			return deny(op, "give -f tag_name=<tag> and -f target_commitish=<the full commit id>")
		}

		return op
	}

	return Op{}
}

// deny marks an op of a gated kind that cannot be approved as written.
func deny(op Op, why string) Op {
	op.Deny = why
	return op
}

// --- git ---

var (
	gitGlobal = newFlags("-C -c --git-dir --work-tree --namespace --exec-path --super-prefix --config-env")
	gitPush   = newFlags("-o --push-option --repo --receive-pack --exec")
	gitTag    = newFlags("-m --message -F --file -u --local-user --cleanup --sort --contains --no-contains --merged --no-merged --points-at --format --color -n")

	versionRe = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+)*([-+].*)?$`)
)

func classifyGit(args []Word, dir string, repos Repos) Op {
	// git's own flags stand before the subcommand.
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i].Text, "-"); i++ {
		name := args[i].Text
		if name == "-C" && i+1 < len(args) {
			dir = changeDir(dir, args[i+1:i+2])
		}

		if gitGlobal.values[name] {
			i++
		}
	}

	if i >= len(args) {
		return Op{}
	}

	sub, rest := args[i], args[i+1:]
	switch sub.Text {
	case "push":
		return gitPushOp(gitPush.parse(rest), dir, repos)
	case "tag":
		return gitTagOp(gitTag.parse(rest), dir, repos)
	}

	return Op{}
}

func gitTagOp(p parsed, dir string, repos Repos) Op {
	for _, f := range []string{"-l", "--list", "-d", "--delete", "-v", "--verify", "-n", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at"} {
		if p.has(f) {
			return Op{}
		}
	}

	if len(p.pos) == 0 {
		return Op{}
	}

	op := Op{Kind: Release, What: "git tag", Tag: p.pos[0].Text}
	if p.pos[0].Dynamic || p.dynName || (len(p.pos) > 1 && p.pos[1].Dynamic) {
		return deny(op, "the tag, the commit or a flag is not literal")
	}

	if len(p.pos) != 2 || !headRe.MatchString(strings.ToLower(p.pos[1].Text)) {
		return deny(op, "pin the commit: git tag <tag> <the full commit id>")
	}

	op.Head = strings.ToLower(p.pos[1].Text)
	op.Repo, _ = repos.RemoteRepo(dir, "")
	return op
}

func gitPushOp(p parsed, dir string, repos Repos) Op {
	what := Op{What: "git push"}
	switch {
	case p.dynName:
		return deny(what, "a flag of the push is not literal")
	case p.has("--repo"):
		return deny(what, "name the remote as a word, not with --repo")
	case p.has("--mirror"), p.has("--all"), p.has("--prune"):
		return deny(what, "push branches by name, not --all, --mirror or --prune")
	case p.has("--tags"), p.has("--follow-tags"):
		return Op{Kind: Release, What: "git push --tags", Deny: "push one tag as <the full commit id>:refs/tags/<tag>"}
	}

	force := p.has("-f") || p.has("--force") || p.has("--force-with-lease") || p.has("--force-if-includes")
	del := p.has("-d") || p.has("--delete")
	if len(p.pos) > 0 && p.pos[0].Dynamic {
		return deny(what, "the remote is not literal")
	}

	remote := ""
	specs := []Word{}
	if len(p.pos) > 0 {
		remote, specs = p.pos[0].Text, p.pos[1:]
	}

	if len(specs) == 0 {
		branch, ok := repos.Branch(dir)
		if !ok {
			return deny(what, "name the remote and the branch: git push origin <branch>")
		}

		specs = []Word{{Text: branch}}
	}

	var ops []Op
	for _, s := range specs {
		ops = append(ops, refspecOp(s, force, del, dir, remote, repos))
	}

	return mergeOps(ops)
}

// refspecOp is what pushing one refspec does.
func refspecOp(s Word, force, del bool, dir, remote string, repos Repos) Op {
	if s.Dynamic {
		return Op{What: "git push", Deny: "a refspec is not literal"}
	}

	spec := s.Text
	if strings.HasPrefix(spec, "+") {
		force, spec = true, spec[1:]
	}

	src, dst, colon := strings.Cut(spec, ":")
	if !colon {
		dst = src
	}

	if src == "HEAD" && !colon {
		b, ok := repos.Branch(dir)
		if !ok {
			return Op{What: "git push", Deny: "name the branch, not HEAD: the gate cannot tell which branch is checked out"}
		}

		dst = b
	}

	repo, _ := repos.RemoteRepo(dir, remote)
	switch {
	case del || (colon && src == ""):
		name := strings.TrimPrefix(strings.TrimPrefix(dst, "refs/heads/"), "refs/tags/")
		if isMain(dst) {
			return Op{Kind: Delete, What: "git push --delete", Deny: "a delete of main or master is never allowed"}
		}

		return Op{Kind: Delete, What: "git push --delete", Repo: repo, Target: name}
	case strings.HasPrefix(dst, "refs/tags/"):
		op := Op{Kind: Release, What: "git push of a tag", Repo: repo, Tag: strings.TrimPrefix(dst, "refs/tags/")}
		if !colon || !headRe.MatchString(strings.ToLower(src)) {
			return deny(op, "push the tag as <the full commit id>:refs/tags/<tag>")
		}

		op.Head = strings.ToLower(src)
		if repo == "" {
			return deny(op, "the gate cannot tell which repo the remote is")
		}

		return op
	case isMain(dst) && force:
		return Op{Kind: Delete, What: "git push --force to main", Deny: "a force push to main or master is never allowed"}
	case isMain(dst):
		return Op{Kind: Merge, What: "git push to main", Deny: "a push to main or master names no PR; merge the PR with gh pr merge --match-head-commit"}
	case !colon && versionRe.MatchString(src):
		return Op{Kind: Release, What: "git push of a tag", Tag: src, Deny: "push the tag as <the full commit id>:refs/tags/<tag>"}
	}

	return Op{}
}

// isMain says whether a ref names main or master.
func isMain(ref string) bool {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	return ref == "main" || ref == "master"
}

// mergeOps joins the ops of the refspecs of one push. A push of gated and
// plain refspecs is the gated one; two gated refspecs must be one op.
func mergeOps(ops []Op) Op {
	var gated []Op
	for _, op := range ops {
		if op.Deny != "" {
			return op
		}

		if op.Kind != "" {
			gated = append(gated, op)
		}
	}

	switch len(gated) {
	case 0:
		return Op{}
	case 1:
		return gated[0]
	}

	return Op{Kind: gated[0].Kind, What: "git push", Deny: "push one gated ref at a time"}
}
