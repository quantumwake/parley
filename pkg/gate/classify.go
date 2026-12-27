package gate

// classify.go says what one command does. It is an allow-list: a command of
// gh or git runs with no approval only when it is on the safe list below. A
// merge, a release or a delete can run with an approval. Anything else of
// those tools is denied. hub never runs. kubectl and helm run only with a context
// that a person allowed (gates.go), or through parley kind; curl, wget, http,
// https and xh never run with a word that names github.com or is not
// literal.
//
// The lists are ghReads, ghSafe, gitSafe and gitSafeSubs, and what a person can
// approve is a merge, a release, a delete, a close, a force push and a run that
// starts again (docs/design/12_approval-gate.md has the forms).
//
// Each gate can be off (gates.go): then its tools run as any other program.
//
// Never: a command name that is not a literal word; a
// gated tool inside another command (find -exec, xargs, npx, trap, a quoted
// script of another program); gh with GH_HOST, GH_REPO, a token in the env,
// --hostname or a host other than github.com; a delete of a repo, of its main
// branch, of a tag, or of the protection of a branch.

import (
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Op is what one command does, for the gate.
type Op struct {
	Kind Kind   // "" when the command needs no approval
	Deny string // the command is never allowed as written: why
	What string // the command in a few words, for the reason line

	Repo   string // owner/name; "" when the command does not say
	PR     int
	Head   string // the commit the command pins (merge: --match-head-commit)
	Tag    string
	Target string // delete: the branch, tag, repo or API path
	Run    string // release: the workflow it starts
	Notes  string // what a question adds: a flag that changes what the step does
	Old    string // force: the commit that the branch leaves
	reads  bool   // it only reads, whatever its words are
	gate   string // the gate that refuses it; "" when each one that is on does

	pushesHead bool   // a push of the branch that is checked out in dir
	dir        string // where it runs
}

// Repos tells the gate about the git repository of a directory.
type Repos interface {
	// RemoteRepo is owner/name of a remote (a name or a URL) seen from dir.
	RemoteRepo(dir, remote string) (string, bool)
	// Branch is the branch that is checked out in dir; "" when there is none.
	Branch(dir string) string
}

// gatedTools are the programs the gate reads. A word that names one of
// them in another command is a gated tool inside that command.
var gatedTools = map[string]bool{"gh": true, "git": true, "kubectl": true, "helm": true, "hub": true}

// readers only read their arguments: a gated tool's name as their argument
// runs nothing.
var readers = map[string]bool{
	"echo": true, "printf": true, "grep": true, "egrep": true, "fgrep": true, "rg": true, "ag": true,
	"man": true, "which": true, "whereis": true, "type": true, "cat": true, "ls": true, "head": true,
	"tail": true, "wc": true, "sort": true, "uniq": true, "jq": true, "test": true, "[": true, "[[": true,
	"gitleaks": true, // "gitleaks git" is its own command
	"find":     true, // expand.go reads the command of its -exec apart
}

// installers are programs whose words after these commands are names of
// packages.
var installers = map[string]map[string]bool{
	"brew": words("install reinstall upgrade info search list outdated deps home"),
	"apt":  words("install show search list"), "apt-get": words("install"),
	"go": words("install"),
}

// namesPackage says whether a gated tool's name in these words is a package or
// the image of a container, and not a command.
func namesPackage(prog string, args []Word) bool {
	if len(args) == 0 || args[0].Dynamic {
		return false
	}

	if installers[prog][args[0].Text] {
		return true
	}

	if prog != "docker" && prog != "podman" || args[0].Text != "run" && args[0].Text != "pull" {
		return false
	}

	// Only git: an image of kubectl or helm reaches a cluster. A push is refused.
	image := false
	for _, a := range args {
		fields := strings.Fields(a.Text)
		if len(fields) > 0 && gatedTools[path.Base(fields[0])] {
			if image || !gitImage.MatchString(a.Text) {
				return false
			}

			image = true
		}

		if strings.Contains(a.Text, "push") {
			return false
		}
	}

	return image
}

var gitImage = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*(/[a-z0-9._-]+)*/git$`)

// notSafe is the reason of a command that is not on the safe list.
func notSafe(what string) Op {
	return Op{What: what, Deny: "not on the gate's safe list. A merge, a release or a delete needs a person's approval: parley post --kind ask_<kind> --action, then PARLEY_APPROVAL=<question id> PARLEY_CHANNEL=<channel> in front. For anything else, ask your user to run it"}
}

// Classify says what one command does.
func Classify(c Simple, repos Repos) Op { return classify(c, repos, Gates{}) }

// githubTools are the programs that only the GitHub part of the gate reads:
// with that part off, they run as any other program.
var githubTools = map[string]bool{"gh": true, "git": true, "hub": true, "curl": true, "wget": true, "http": true, "https": true, "xh": true}

// classify is Classify with the rules of the gates that are on. A command name
// that is not a literal word can be a tool of any of them.
func classify(c Simple, repos Repos, on Gates) Op {
	if on.AllOff() || len(c.Gives) > 0 && !slices.ContainsFunc(c.Gives, on.reads) {
		return Op{}
	}

	if c.Unreadable != "" {
		return Op{Deny: c.Unreadable + "; write the command out", What: "an unreadable command"}
	}

	prog := c.Program()
	args := c.Args[1:]
	if c.Renames && on.reads(prog) {
		return Op{Deny: "an alias gives " + prog + " another name, and the gate cannot see what runs by it; use its own name", What: "alias", gate: gateOfTool(prog)}
	}

	if prog == "export" || prog == "declare" || prog == "typeset" || prog == "local" || prog == "readonly" {
		for _, a := range args {
			if arrayElement(a) {
				return Op{Deny: "it sets an element of an array, which can be an alias; write the command out", What: "an unreadable command"}
			}
		}
	}

	if tool := kubeInGit(args); (prog == "git" || prog == "gh") && tool != "" && on.reads(tool) {
		return Op{Deny: "a gated tool (" + tool + ") inside another command; run it as a command of its own", What: prog, gate: KubernetesGate}
	}

	if on.GitHubOff && (githubTools[prog] || strings.HasPrefix(prog, "git-") || prog == "export" || prog == "declare" || prog == "typeset" || prog == "set") {
		return Op{}
	}

	switch {
	case prog == "":
		return Op{Deny: "the command name is not a literal word", What: "a command with a dynamic name"}
	case (prog == "kubectl" || prog == "helm") && on.reads(prog):
		op := Op{Deny: prog + " does not run here: the cluster in the environment can be production. For a local kind cluster: parley kind <cluster> " + prog + " <args>", What: prog}
		if len(on.Contexts) > 0 {
			op = classifyKube(prog, c, on.Contexts)
		}

		op.gate = KubernetesGate
		return op
	case strings.HasPrefix(prog, "git-"):
		return Op{Deny: "a git program called by its own name (git-push, git-receive-pack, …) is never allowed; use git <command>", What: prog}
	case gatedTools[prog] && on.reads(prog) && c.Args[0].Dynamic:
		return Op{Deny: "the gate cannot tell which " + prog + " this is; run it by its name", What: prog}
	case gatedTools[prog] && on.reads(prog) && c.Added:
		return Op{Deny: "xargs or find -exec adds words the gate cannot see", What: prog}
	case (prog == "gh" || prog == "git") && foreignEnv(c.Env) != "":
		return Op{Deny: "a variable in front of " + prog + " (" + foreignEnv(c.Env) + ") can change what it runs or where it goes; only PARLEY_APPROVAL, PARLEY_CHANNEL and settings such as NO_COLOR=1, LC_ALL=C or GIT_EDITOR=true may stand there", What: prog}
	case prog == "gh":
		return classifyGH(args)
	case prog == "git":
		return classifyGit(args, c.Dir, repos)
	case prog == "hub":
		return notSafe("hub")
	case prog == "curl" || prog == "wget" || prog == "http" || prog == "https" || prog == "xh":
		return classifyHTTP(prog, args)
	case prog == "export" || prog == "declare" || prog == "typeset" || prog == "set":
		return classifyExport(prog, args)
	case readers[prog]:
		return Op{}
	case prog == "parley" && len(args) > 0 && args[0].Text == "kind" && !args[0].Dynamic:
		return Op{} // it runs kubectl and helm on a kind cluster only (pkg/kindrun), whatever its words are
	}

	if namesPackage(prog, args) {
		return Op{}
	}

	return insideOther(prog, args, on)
}

// insideOther denies a gated tool named in the words of another program:
// `npx gh …`, `setsid kubectl …`, `tmux new 'kubectl …'`, `script -q f gh …`.
// Only the tools of a gate that is on count.
func insideOther(prog string, args []Word, on Gates) Op {
	for _, a := range args {
		fields := strings.Fields(a.Text)
		if len(fields) == 0 {
			continue
		}

		first := strings.TrimSuffix(strings.ToLower(path.Base(fields[0])), ".exe")
		if gatedTools[first] && on.reads(first) {
			return Op{Deny: "a gated tool (" + first + ") inside another command; run it as a command of its own", What: prog, gate: gateOfTool(first)}
		}
	}

	return Op{}
}

// foreignEnv is the first variable of an env prefix other than the
// approval, or "".
func foreignEnv(env map[string]Word) string {
	var names []string
	for k, v := range env {
		if k != EnvApproval && k != EnvChannel && !harmlessVar(k, v) {
			names = append(names, k)
		}
	}

	if len(names) == 0 {
		return ""
	}

	sort.Strings(names)
	return names[0]
}

// harmlessNames are variables that start no program and name no place.
var harmlessNames = words("NO_COLOR CLICOLOR CLICOLOR_FORCE FORCE_COLOR GIT_TERMINAL_PROMPT GIT_OPTIONAL_LOCKS LANG LANGUAGE TZ TERM COLUMNS LINES " +
	"GH_NO_UPDATE_NOTIFIER GH_PROMPT_DISABLED GH_FORCE_TTY")

// programNames are variables that name an editor or a pager, and
// harmlessPrograms are values of them that change nothing.
var (
	programNames     = words("GIT_EDITOR GIT_SEQUENCE_EDITOR GH_EDITOR EDITOR VISUAL PAGER GIT_PAGER GH_PAGER")
	harmlessPrograms = map[string]bool{"": true, "true": true, ":": true, "cat": true, "less": true}
)

// harmlessVar says whether a variable with this value cannot change what a
// program runs or where it goes.
func harmlessVar(name string, value Word) bool {
	if value.Dynamic {
		return false
	}

	return harmlessNames[name] || strings.HasPrefix(name, "LC_") || programNames[name] && harmlessPrograms[value.Text]
}

// steering says whether a variable changes where gh or git goes or what
// they run: GIT_* (GIT_SSH_COMMAND, GIT_CONFIG_*, GIT_EXTERNAL_DIFF, …),
// GH_* and GITHUB_*, the editors and pagers, and the askpass programs.
func steering(name string) bool {
	switch name {
	case "EDITOR", "VISUAL", "PAGER", "SSH_ASKPASS", "LESSOPEN", "LESSCLOSE":
		return true
	}

	return strings.HasPrefix(name, "GIT_") || strings.HasPrefix(name, "GH_") || strings.HasPrefix(name, "GITHUB_")
}

func classifyExport(prog string, args []Word) Op {
	if prog == "set" && len(args) > 0 && args[0].Text == "--" && !args[0].Dynamic {
		return Op{} // the words after -- are $1, $2, …: they name no variable
	}

	for _, a := range args {
		name, value, sets := strings.Cut(a.Text, "=")
		if sets && harmlessVar(name, Word{Text: value, Dynamic: a.Dynamic}) {
			continue
		}

		if a.Dynamic && !isName(name) {
			return Op{Deny: "a variable with a dynamic name: it can change what gh or git run", What: prog}
		}

		if steering(name) {
			return Op{Deny: "setting " + name + ": it changes what gh or git run, or where they go", What: prog}
		}
	}

	return Op{}
}

// flagSet reads the flags of one command: which flags take a value.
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
	dynName bool                // a word that can be a flag is dynamic
	dynFlag bool                // the name of a flag is dynamic
	dynVal  map[string]bool     // the flags with a dynamic value
	cluster bool                // short switches written together (-yR…): pflag reads each
}

// dynamic says whether a flag name, or the value of one of names, is
// decided by the shell.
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
		if w.Text == "--" && !w.Dynamic {
			p.pos = append(p.pos, args[i+1:]...)
			for _, a := range args[i+1:] {
				p.dynName = p.dynName || a.Dynamic
			}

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
		if w.DynName || (w.Dynamic && !inline) {
			p.dynName, p.dynFlag = true, true
		}

		short := len(name) > 2 && name[1] != '-'
		switch {
		case !inline && f.values[name] && i+1 < len(args):
			i++
			value, dyn = args[i].Text, args[i].Dynamic
		case short && f.values[name[:2]]:
			name, value = name[:2], w.Text[2:] // -Racme/app: the value is attached
		case short:
			p.cluster = true // -yd, -sR…: switches together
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

// ghSafe are the gh commands that run with no approval, and write something:
// the gate must read their words.
var ghSafe = map[string]bool{
	"pr create": true, "pr comment": true, "pr checkout": true, "issue create": true, "issue comment": true,
	"release download": true, "run download": true, "auth status": true, "pr ready": true, "pr reopen": true,
}

// ghReads are the gh commands that only read. None of their flags writes or
// starts a program that the caller names, so their words may be variables:
// gh pr view "$N" -R "$R".
var ghReads = map[string]bool{
	"pr view": true, "pr list": true, "pr diff": true, "pr checks": true, "pr status": true,
	"issue view": true, "issue list": true, "issue status": true,
	"run view": true, "run list": true, "run watch": true,
	"release view": true, "release list": true, "repo view": true, "repo list": true,
	"workflow view": true, "workflow list": true, "secret list": true,
	"search code": true, "search commits": true, "search issues": true, "search prs": true, "search repos": true,
	"label list": true, "cache list": true, "variable list": true, "variable get": true, "gist list": true, "gist view": true,
	"ruleset list": true, "ruleset view": true, "ruleset check": true, "org list": true, "alias list": true,
	"config get": true, "config list": true,
}

// ghGroups are the groups of gh whose --help the gate lets through. The name of
// an extension is not one: it would start the extension.
var ghGroups = words("pr issue run release repo workflow secret api auth search label cache variable gist ruleset org alias config status project browse")

// ghHelp says whether gh only prints its help: gh help …, gh pr --help,
// gh pr merge --help.
func ghHelp(args []Word) bool {
	if args[0].Text == "help" {
		return true
	}

	last := args[len(args)-1].Text
	return len(args) <= 3 && (last == "--help" || last == "-h") && ghGroups[args[0].Text] &&
		(len(args) == 2 || !args[1].Dynamic && !strings.HasPrefix(args[1].Text, "-"))
}

var (
	ghPRMerge = newFlags("-R --repo -b --body -F --body-file -t --subject -A --author-email --match-head-commit")
	ghClosing = newFlags("-R --repo -c --comment -r --reason")
	ghReview  = newFlags("-R --repo -b --body -F --body-file")
	ghRerun   = newFlags("-R --repo -j --job")
	ghRelease = newFlags("-R --repo --target -n --notes -F --notes-file -t --title --discussion-category --notes-start-tag --tag")
	ghAPI     = newFlags("-X --method -f -F --field --raw-field -H --header --input -q --jq -t --template --hostname -p --preview --cache")
	ghWFRun   = newFlags("-R --repo -r --ref -f -F --raw-field --field")
	ghEdit    = newFlags("-R --repo -b --body -F --body-file -t --title -B --base -m --milestone --add-label --remove-label --add-assignee --remove-assignee --add-reviewer --remove-reviewer --add-project --remove-project")
	ghOther   = newFlags("-R --repo -b --body -F --body-file -t --title -B --base -H --head -a --assignee -l --label -m --milestone -L --limit -s --state -S --search -q --jq -T --template --json -A --author -i --interval")

	prURLRe   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/(?:pull|issues)/([0-9]+)/?$`)
	apiRepoRe = regexp.MustCompile(`^repos/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)(/.*)?$`)
	apiLead   = regexp.MustCompile(`^/?(repos|user|users|orgs|search|gists|notifications)[/?]`)
	apiGuards = regexp.MustCompile(`^/(branches/.+/protection|rulesets|tags/protection)(/|$)`)
	apiMerge  = regexp.MustCompile(`^repos/([^/]+/[^/]+)/pulls/([0-9]+)/merge$`)
	apiRels   = regexp.MustCompile(`^repos/([^/]+/[^/]+)/releases(/[0-9]+)?$`)
	pathSeg   = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// ghEditFlags are the flags of gh pr edit and gh issue edit that run with no
// approval: they change words and labels. --base is not one: it can point an
// approved pull request at main.
var ghEditFlags = map[string]bool{
	"-R": true, "--repo": true, "-b": true, "--body": true, "-F": true, "--body-file": true, "-t": true, "--title": true,
	"--add-label": true, "--remove-label": true, "--add-assignee": true, "--remove-assignee": true,
	"--add-reviewer": true, "--remove-reviewer": true, "-m": true, "--milestone": true, "--remove-milestone": true,
	"--add-project": true, "--remove-project": true, "--help": true, "-h": true,
}

// splitsWhy says how to write a value that stays one word. An unquoted jq path
// (--jq .[0].x) is the one that agents write most.
const splitsWhy = "the shell can make more words of a value here, or change it. Quote it: a fixed text in single quotes (--jq '.[0].x'), a variable in double quotes as \"${X}\", a command as \"$(cat f)\""

// classifyGH reads gh, and refuses what it would allow or ask about when the
// shell can add words to it that the gate cannot see.
func classifyGH(args []Word) Op {
	op := ghWords(args)
	if op.Deny != "" || op.reads {
		return op
	}

	for _, a := range args {
		if a.Splits {
			return deny(Op{Kind: op.Kind, What: "gh"}, splitsWhy)
		}
	}

	return op
}

// ghWords reads gh [group] [-R repo] [sub] [args]. gh takes -R between
// the group and the subcommand too.
func ghWords(args []Word) Op {
	if len(args) == 0 {
		return Op{}
	}

	if args[0].Dynamic {
		return Op{What: "gh", Deny: "the gh command is not a literal word"}
	}

	if strings.HasPrefix(args[0].Text, "-") {
		if len(args) == 1 && (args[0].Text == "--version" || args[0].Text == "--help" || args[0].Text == "-h") {
			return Op{}
		}

		return notSafe("gh " + args[0].Text)
	}

	if ghHelp(args) {
		return Op{}
	}

	group := args[0].Text
	if group == "status" {
		return ghNoHost(Op{What: "gh status"}, ghOther.parse(args[1:]))
	}

	if group == "api" {
		return ghAPICall(ghAPI.parse(args[1:]))
	}

	var repoWords, rest []Word
	i := 1
	for ; i < len(args) && strings.HasPrefix(args[i].Text, "-"); i++ {
		t := args[i].Text
		switch {
		case (t == "-R" || t == "--repo") && i+1 < len(args):
			if args[i+1].Splits {
				return Op{What: "gh " + group, Deny: splitsWhy}
			}

			repoWords = append(repoWords, args[i], args[i+1])
			i++
		case strings.HasPrefix(t, "-R") || strings.HasPrefix(t, "--repo="):
			repoWords = append(repoWords, args[i])
		default:
			return notSafe("gh " + group + " " + t)
		}
	}

	if i >= len(args) {
		return notSafe("gh " + group)
	}

	if args[i].Dynamic {
		return Op{What: "gh " + group, Deny: "the gh command is not a literal word"}
	}

	sub := args[i].Text
	rest = append(append(rest, repoWords...), args[i+1:]...)
	return ghCommand(group, sub, rest)
}

func ghCommand(group, sub string, rest []Word) Op {
	what := "gh " + group + " " + sub
	switch what {
	case "gh pr merge":
		return ghMerge(ghPRMerge.parse(rest))
	case "gh pr close":
		return ghClose(what, ghClosing.parse(rest))
	case "gh issue close":
		return ghClose(what, ghClosing.parse(rest))
	case "gh pr review":
		return ghComment(ghReview.parse(rest))
	case "gh run rerun":
		return ghRunAgain(ghRerun.parse(rest))
	case "gh release create", "gh release edit":
		return ghReleaseWrite(sub, ghRelease.parse(rest))
	case "gh release delete":
		return ghReleaseDelete(ghRelease.parse(rest))
	case "gh repo delete":
		return Op{What: what, Deny: neverRepo}
	case "gh workflow run":
		return ghWorkflow(ghWFRun.parse(rest))
	case "gh pr edit", "gh issue edit":
		return ghEditWords(what, ghEdit.parse(rest))
	}

	p := ghOther.parse(rest)
	if ghReads[group+" "+sub] {
		op := ghNoHost(Op{What: what}, p)
		op.reads = true
		return op
	}

	if !ghSafe[group+" "+sub] {
		return notSafe(what)
	}

	if _, why := repoFlag(p, false); why != "" {
		return Op{What: what, Deny: why}
	}

	return ghNoHost(Op{What: what}, p)
}

// ghEditWords is an edit of the words or the labels of a pull request or an
// issue.
func ghEditWords(what string, p parsed) Op {
	op := ghNoHost(Op{What: what}, p)
	if op.Deny != "" {
		return op
	}

	if _, why := repoFlag(p, false); why != "" {
		return deny(op, why)
	}

	if p.has("-B", "--base") {
		return deny(op, "a new base can point the pull request at main; ask your user to change it")
	}

	for name := range p.flags {
		if !ghEditFlags[name] {
			return deny(op, "the flag "+name+" is not one that the gate knows for an edit")
		}
	}

	return op
}

// ghNoHost denies --hostname and a cluster of short switches, which can
// hide a -R.
func ghNoHost(op Op, p parsed) Op {
	switch {
	case p.has("--hostname"):
		return deny(op, "--hostname sends gh to another host")
	case p.cluster:
		return deny(op, "write short flags apart (-y -R …, not -yR…)")
	}

	return op
}

// repoFlag is the one -R value, checked. need says that the command must
// name it.
func repoFlag(p parsed, need bool) (string, string) {
	repo, n := p.one("-R", "--repo")
	switch {
	case p.dynVal["-R"] || p.dynVal["--repo"]:
		return "", "the repo is not literal"
	case p.dynName:
		return "", "an argument or the name of a flag is not literal: write it out"
	case n > 1:
		return "", "name the repo once"
	case n == 0 && need:
		return "", "name the repo with -R owner/name"
	case n == 1 && !repoRe.MatchString(repo):
		return "", "-R must be owner/name on github.com"
	}

	return repo, ""
}

func ghMerge(p parsed) Op {
	op := ghNoHost(Op{Kind: Merge, What: "gh pr merge"}, p)
	if op.Deny != "" {
		return op
	}

	if p.has("--disable-auto") {
		return deny(op, "--disable-auto merges nothing; ask your user to do it")
	}

	if p.dynamic("--match-head-commit") {
		return deny(op, "the repo or the head is not literal")
	}

	if op = namePR(op, p); op.Deny != "" {
		return op
	}

	head, heads := p.one("--match-head-commit")
	if heads != 1 || !headRe.MatchString(strings.ToLower(head)) {
		return deny(op, "add --match-head-commit <the full head commit id>")
	}

	op.Head = strings.ToLower(head)
	for _, f := range [][3]string{
		{"--auto", "", "GitHub merges it later, when its checks pass"},
		{"--admin", "", "it skips the rules of the branch"},
		{"--delete-branch", "-d", "it deletes the branch of the PR"},
	} {
		if p.has(f[0], f[1]) {
			op.Notes += ", " + f[0] + " (" + f[2] + ")"
		}
	}

	return op
}

// namePR reads the one pull request that a command names, and its repo.
func namePR(op Op, p parsed) Op {
	if len(p.pos) != 1 {
		return deny(op, "name one PR by its number")
	}

	ref := strings.TrimPrefix(p.pos[0].Text, "#")
	urlRepo := ""
	if m := prURLRe.FindStringSubmatch(ref); m != nil {
		urlRepo, ref = m[1], m[2]
	}

	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 || !isDigits(ref) {
		return deny(op, "name the PR by its number or its github.com URL")
	}

	op.PR = n
	flagRepo, why := repoFlag(p, urlRepo == "")
	switch {
	case why != "":
		return deny(op, why)
	case flagRepo != "" && urlRepo != "" && !strings.EqualFold(flagRepo, urlRepo):
		return deny(op, "the PR URL and -R name two repos")
	}

	op.Repo = urlRepo
	if op.Repo == "" {
		op.Repo = flagRepo
	}

	return op
}

// ghClose closes a pull request or an issue. A person approves it as a delete
// of "PR <n>" or "issue <n>": no branch and no tag can have such a name.
func ghClose(what string, p parsed) Op {
	op := ghNoHost(Op{Kind: Delete, What: what}, p)
	if op.Deny != "" {
		return op
	}

	if op = namePR(op, p); op.Deny != "" {
		return op
	}

	for name := range p.flags {
		if !ghCloseFlags[name] {
			return deny(op, "the flag "+name+" is not allowed on a close: delete the branch in a step of its own")
		}
	}

	op.Target = "PR " + strconv.Itoa(op.PR)
	if what == "gh issue close" {
		op.Target = "issue " + strconv.Itoa(op.PR)
	}

	return op
}

// ghComment is a review that only comments. An approval of a pull request and a
// request for changes are for a person.
func ghComment(p parsed) Op {
	op := ghNoHost(Op{What: "gh pr review"}, p)
	if op.Deny != "" {
		return op
	}

	if _, why := repoFlag(p, false); why != "" {
		return deny(op, why)
	}

	if !p.has("-c", "--comment") {
		return deny(op, "an agent reviews only with --comment; an approval is for a person")
	}

	for name := range p.flags {
		if !ghReviewFlags[name] {
			return deny(op, "the flag "+name+" is not allowed on a review: an agent only comments")
		}
	}

	return op
}

// ghRunAgain starts a run again. A run can release or deploy, so a person
// decides, and sees which workflow it is.
func ghRunAgain(p parsed) Op {
	op := ghNoHost(Op{Kind: Rerun, What: "gh run rerun"}, p)
	if op.Deny != "" {
		return op
	}

	repo, why := repoFlag(p, true)
	if why != "" {
		return deny(op, why)
	}

	for name := range p.flags {
		if !ghRerunFlags[name] {
			return deny(op, "the flag "+name+" is not allowed here; start the run again, or its failed jobs with --failed")
		}
	}

	if len(p.pos) != 1 || !isDigits(p.pos[0].Text) {
		return deny(op, "name the run by its number")
	}

	op.PR, _ = strconv.Atoi(p.pos[0].Text)
	op.Repo = repo
	return op
}

func ghReleaseWrite(sub string, p parsed) Op {
	op := ghNoHost(Op{Kind: Release, What: "gh release " + sub}, p)
	if op.Deny != "" {
		return op
	}

	if p.dynamic("--target", "--tag") {
		return deny(op, "the repo, the tag or the target is not literal")
	}

	repo, why := repoFlag(p, true)
	if why != "" {
		return deny(op, why)
	}

	op.Repo = repo
	if len(p.pos) == 0 {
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
	op := ghNoHost(Op{Kind: Delete, What: "gh release delete"}, p)
	if op.Deny != "" {
		return op
	}

	repo, why := repoFlag(p, true)
	if why != "" {
		return deny(op, why)
	}

	if len(p.pos) != 1 {
		return deny(op, "name one tag")
	}

	if p.has("--cleanup-tag") {
		return deny(op, neverTag)
	}

	op.Repo, op.Target = repo, p.pos[0].Text
	return op
}

// The steps that no yes allows: they cannot be undone.
const (
	neverRepo = "an agent never deletes a repo, also with an approval; ask your user to do it on GitHub"
	neverTag  = "an agent never deletes the tag of a release, also with an approval; ask your user to do it"
	neverMain = "a delete of main or master is never allowed"

	neverGuard = "an agent never removes the protection of a branch or a tag, also with an approval; ask your user to do it on GitHub"
)

// releaseTag is a tag such as v1.2.3, or a ref below refs/tags.
var releaseTag = regexp.MustCompile(`^(refs/tags/.*|tags/.*|[vV]?[0-9]+(\.[0-9]+)+([-+].*)?|[vV][0-9]+)$`)

// ghWorkflow is any `gh workflow run`: a workflow can release or deploy,
// whatever its name, so each run needs a release approval with the tag and
// the commit.
func ghWorkflow(p parsed) Op {
	op := ghNoHost(Op{Kind: Release, What: "gh workflow run"}, p)
	if op.Deny != "" {
		return op
	}

	if p.dynamic("-f", "-F", "--field", "--raw-field") {
		return deny(op, "the workflow, the repo or a field is not literal")
	}

	repo, why := repoFlag(p, true)
	if why != "" {
		return deny(op, why)
	}

	f := p.fields()
	op.Repo, op.Tag = repo, firstOf(f, "tag", "version")
	if len(p.pos) == 1 {
		op.Run = p.pos[0].Text
	}

	if ref, n := p.one("-r", "--ref"); n > 0 {
		op.Run += "@" + ref
	}

	op.Head = strings.ToLower(firstOf(f, "sha", "head", "commit"))
	if op.Tag == "" || !headRe.MatchString(op.Head) || len(p.pos) != 1 {
		return deny(op, "name one workflow, and give it -f tag=<tag> and -f sha=<the full commit id>")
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

// apiPath is the path of a gh api call, made plain, or why it cannot be.
// Only api.github.com counts as a full URL; the path must be clean.
func apiPath(raw string) (string, string) {
	p := raw
	if strings.Contains(p, "://") {
		rest, ok := strings.CutPrefix(p, "https://api.github.com/")
		if !ok {
			return "", "a full URL of another host"
		}

		p = rest
	}

	p, _, _ = strings.Cut(strings.TrimPrefix(p, "/"), "?")
	p = strings.TrimSuffix(p, "/")
	for _, seg := range strings.Split(p, "/") {
		if !pathSeg.MatchString(seg) || seg == "." || seg == ".." {
			return "", "a path with an empty, . or .. part, or another character"
		}
	}

	return p, ""
}

func ghAPICall(p parsed) Op {
	what := Op{What: "gh api"}
	if op := ghNoHost(what, p); op.Deny != "" {
		return op
	}

	// A path is the one word that may be a variable (below).
	names := ghAPINames(p)
	if len(p.pos) != 1 || names || p.dynVal["-X"] || p.dynVal["--method"] || p.dynVal["--input"] {
		return deny(what, "one literal API path and method")
	}

	method, methods := p.one("-X", "--method")
	method = strings.ToUpper(method)
	f := p.fields()
	switch {
	case methods > 1:
		return deny(what, "name the method once")
	case methods == 0 && (len(f) > 0 || p.has("--input")):
		method = "POST"
	case methods == 0:
		method = "GET"
	}

	if path := p.pos[0]; path.Dynamic && method == "GET" && apiLead.MatchString(path.Lead) {
		return Op{} // a read, wherever the variable points
	} else if path.Dynamic {
		return deny(what, "write the API path out. A read may hold a variable after its first part, in double quotes: gh api \"repos/acme/app/pulls/$N\"")
	}

	// A GET reads, whatever its path is. Only a graphql call can write.
	if raw := strings.ToLower(p.pos[0].Text); method == "GET" && !strings.Contains(raw, "://") && !strings.Contains(raw, "graphql") {
		return Op{}
	}

	endpoint, why := apiPath(p.pos[0].Text)
	if why != "" {
		return deny(what, why)
	}

	if endpoint == "graphql" {
		return notSafe("gh api graphql")
	}

	m := apiRepoRe.FindStringSubmatch(endpoint)
	switch {
	case m == nil:
		return notSafe("gh api " + endpoint)
	case method == "GET":
		return Op{}
	case method == "DELETE":
		return ghAPIDelete(endpoint, m[1])
	}

	return ghAPIWrite(endpoint, method, f, p)
}

// ghAPINames says whether the name of a flag is decided by the shell.
func ghAPINames(p parsed) bool {
	return p.dynFlag || len(p.pos) == 1 && p.pos[0].Dynamic && p.pos[0].Lead == ""
}

func ghAPIDelete(endpoint, repo string) Op {
	op := Op{Kind: Delete, What: "gh api -X DELETE", Target: endpoint, Repo: repo}
	rest := strings.TrimPrefix(strings.ToLower(endpoint), "repos/"+strings.ToLower(repo))
	ref, isRef := strings.CutPrefix(rest, "/git/refs/")
	switch {
	case rest == "":
		return deny(op, neverRepo)
	case isRef && strings.HasPrefix(ref, "tags"):
		return deny(op, neverTag)
	case isRef && (ref == "heads/main" || ref == "heads/master"):
		return deny(op, neverMain)
	case apiGuards.MatchString(rest):
		return deny(op, neverGuard)
	}

	return op
}

// ghAPIWrite is a write of gh api that a person can approve: a merge or a
// release. Every other write is denied.
func ghAPIWrite(endpoint, method string, f map[string]string, p parsed) Op {
	fieldsLiteral := !p.dynamic("-f", "-F", "--field", "--raw-field") && !p.has("--input")
	if m := apiMerge.FindStringSubmatch(endpoint); m != nil && method == "PUT" {
		op := Op{Kind: Merge, What: "gh api pulls/merge", Repo: m[1]}
		op.PR, _ = strconv.Atoi(m[2])
		op.Head = strings.ToLower(f["sha"])
		if !fieldsLiteral || !headRe.MatchString(op.Head) {
			return deny(op, "give -f sha=<the full head commit id>")
		}

		return op
	}

	if m := apiRels.FindStringSubmatch(endpoint); m != nil && (method == "POST" || method == "PATCH") {
		op := Op{Kind: Release, What: "gh api releases", Repo: m[1], Tag: f["tag_name"]}
		op.Head = strings.ToLower(f["target_commitish"])
		if !fieldsLiteral || op.Tag == "" || !headRe.MatchString(op.Head) {
			return deny(op, "give -f tag_name=<tag> and -f target_commitish=<the full commit id>")
		}

		return op
	}

	return notSafe("gh api -X " + method + " " + endpoint)
}

// deny marks an op of a gated kind that cannot be approved as written.
func deny(op Op, why string) Op {
	op.Deny = why
	return op
}

// --- git ---

// gitSafe are the git commands that read, or change only this checkout.
var gitSafe = map[string]bool{
	"status": true, "log": true, "diff": true, "show": true, "branch": true, "add": true, "commit": true,
	"stash": true, "fetch": true, "pull": true, "rev-parse": true, "worktree": true, "checkout": true,
	"switch": true, "merge": true, "rebase": true, "restore": true, "reset": true, "blame": true,
	"grep": true, "ls-files": true, "ls-tree": true, "cat-file": true, "describe": true, "shortlog": true,
	"reflog": true, "cherry-pick": true, "revert": true, "apply": true, "mv": true, "rm": true,
	"init": true, "clone": true, "merge-base": true, "for-each-ref": true, "show-ref": true,
	"check-ignore": true, "bisect": true, "version": true, "help": true, "clean": true,
	"format-patch": true, "am": true, "rev-list": true, "name-rev": true, "diff-tree": true,
	"ls-remote": true, "merge-tree": true, "archive": true, "commit-tree": true, "write-tree": true, "diff-index": true,
	"diff-files": true, "range-diff": true, "cherry": true, "count-objects": true, "patch-id": true, "stripspace": true,
	"fsck": true, "gc": true, "show-branch": true, "whatchanged": true, "verify-commit": true, "verify-tag": true, "check-ref-format": true,
}

// gitSafeSubs are the git commands of which only some subcommands are safe.
var gitSafeSubs = map[string]map[string]bool{
	"submodule": words("status summary"), "notes": words("list show"), "sparse-checkout": words("list"),
	"update-index": words("--refresh --really-refresh"),
}

// gitSafeSub says whether git sub rest is a safe form of a command that is not
// safe in each form.
func gitSafeSub(sub string, rest []Word) bool {
	for len(rest) > 0 && (rest[0].Text == "-q" || rest[0].Text == "--quiet" || rest[0].Text == "--short") {
		rest = rest[1:]
	}

	if len(rest) == 0 || rest[0].Dynamic {
		return false
	}

	if sub == "symbolic-ref" { // with one name it reads, with two it writes
		return len(rest) == 1 && !strings.HasPrefix(rest[0].Text, "-")
	}

	return gitSafeSubs[sub][rest[0].Text]
}

// gitSettings are the settings that -c may give: none of them names a program,
// an address or a ref. The gate does not read the value.
var gitSettings = words("user.name user.email http.postbuffer core.quotepath color.ui advice.detachedhead init.defaultbranch")

// plainSetting says whether the word after -c is one of gitSettings, or turns
// signing off.
func plainSetting(w Word) bool {
	name, value, ok := strings.Cut(w.Text, "=")
	name = strings.ToLower(name)
	if !ok || w.DynName || w.Splits {
		return false
	}

	if name == "core.editor" || name == "sequence.editor" || name == "core.pager" {
		return !w.Dynamic && harmlessPrograms[value]
	}

	return gitSettings[name] || !w.Dynamic && value == "false" && (name == "commit.gpgsign" || name == "tag.gpgsign")
}

var (
	gitPush = newFlags("-o --push-option --repo --receive-pack --exec")
	gitTag  = newFlags("-m --message -F --file -u --local-user --cleanup --sort --contains --no-contains --merged --no-merged --points-at --format --color")

	branchRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)
)

func classifyGit(args []Word, dir string, repos Repos) Op {
	i := 0
	for ; i < len(args) && strings.HasPrefix(args[i].Text, "-"); i++ {
		t := args[i].Text
		switch {
		case args[i].Dynamic:
			return Op{What: "git", Deny: "a flag of git is not literal"}
		case t == "-C" && i+1 < len(args):
			dir = changeDir(dir, args[i+1:i+2])
			i++
		case t == "-c" && i+1 < len(args) && plainSetting(args[i+1]):
			i++
		case t == "--no-pager" || t == "-P" || t == "--no-optional-locks" || t == "--version" || t == "--help":
		default:
			return Op{What: "git " + t, Deny: "only -C and --no-pager may stand before the git command: -c and other settings can change what it runs"}
		}
	}

	if i >= len(args) {
		return Op{}
	}

	sub, rest := args[i], args[i+1:]
	if sub.Dynamic {
		return Op{What: "git", Deny: "the git command is not a literal word"}
	}

	switch sub.Text {
	case "push":
		return gitPushOp(gitPush.parse(rest), dir, repos)
	case "tag":
		return gitTagOp(gitTag.parse(rest), dir, repos)
	case "config":
		if len(rest) == 1 && !rest[0].Dynamic && strings.Contains(rest[0].Text, ".") && !strings.HasPrefix(rest[0].Text, "-") {
			return Op{} // git config user.email prints it
		}

		return gitReadOnly("git config", rest, "--get", "--get-all", "--get-regexp", "--list", "-l", "--show-origin", "--show-scope", "--name-only", "--global", "--local", "-z", "--null", "--includes")
	case "remote":
		return gitRemote(rest)
	}

	if gitSafeSub(sub.Text, rest) {
		return Op{}
	}

	if !gitSafe[sub.Text] {
		return notSafe("git " + sub.Text)
	}

	return gitRunsNothing(sub.Text, rest)
}

// gitExecFlags are the flags of a safe git command that make git run
// another program, or write the refs of a fetch: "-x" matches -x and -xcmd.
var gitExecFlags = map[string][]string{
	"rebase": {"-x", "--exec", "-i", "--interactive"},
	"fetch":  {"--upload-pack", "--config", "--refmap"},
	"pull":   {"--upload-pack", "--config", "--refmap", "--rebase=interactive", "--rebase=i"},
	"clone":  {"-u", "--upload-pack", "-c", "--config", "--template", "--recurse-submodules", "--recursive"},
	"grep":   {"-O", "--open-files-in-pager"},
	"diff":   {"--ext-diff"},
	"log":    {"--ext-diff"},
	"show":   {"--ext-diff"},
	"commit": {"-S", "--gpg-sign"},
	"merge":  {"-S", "--gpg-sign", "-s", "--strategy"},
	"bisect": {"run"},
	"init":   {"--template"},

	"ls-remote":   {"--upload-pack", "--exec"},
	"archive":     {"--remote", "--exec"},
	"commit-tree": {"-S", "--gpg-sign"},
	"diff-index":  {"--ext-diff"},
	"diff-files":  {"--ext-diff"},
	"range-diff":  {"--ext-diff"},
	"diff-tree":   {"--ext-diff"},
	"whatchanged": {"--ext-diff"},
}

// gitRunsNothing denies a safe git command whose words would make git run
// another program, or that the gate cannot read.
func gitRunsNothing(sub string, rest []Word) Op {
	what := "git " + sub
	for i, w := range rest {
		if w.Dynamic && strings.HasPrefix(w.Text, "-") {
			return Op{What: what, Deny: "a flag that is not literal"}
		}

		for _, f := range gitExecFlags[sub] {
			if w.Text == f || strings.HasPrefix(w.Text, f+"=") || shortened(w.Text, f) || (len(f) == 2 && f[1] != '-' && strings.HasPrefix(w.Text, f)) ||
				(sub == "rebase" && len(w.Text) > 2 && w.Text[0] == '-' && w.Text[1] != '-' && strings.ContainsAny(w.Text, "xi")) {
				return Op{What: what, Deny: "the flag " + w.Text + " makes git run another program; ask your user to run it"}
			}
		}

		url := strings.Contains(w.Text, "://") || strings.Contains(w.Text, "@")
		if (sub == "fetch" || sub == "pull") && i > 0 && strings.Contains(w.Text, ":") && !strings.HasPrefix(w.Text, "-") && !url && !(sub == "fetch" && fetchesToBranch(w)) {
			return Op{What: what, Deny: "a " + sub + " refspec with a destination (" + w.Text + ") can write a tag or main; fetch without one, or to a new branch"}
		}
	}

	return Op{}
}

// fetchesToBranch says whether a refspec writes a branch of a remote, or a
// local branch that is not protected: pull/31/head:pr31.
func fetchesToBranch(w Word) bool {
	_, dst, _ := strings.Cut(w.Text, ":")
	if w.Dynamic && !strings.HasSuffix(w.Tail, ":"+dst) {
		return false
	}

	return strings.HasPrefix(dst, "refs/remotes/") || plainBranch(strings.TrimPrefix(dst, "refs/heads/")) == "" && !releaseTag.MatchString(dst)
}

// shortened says whether word is the flag written with fewer letters: git reads
// --upload-pa as --upload-pack. A flag with a = in the list is one value of a
// flag that is safe without it.
func shortened(word, flag string) bool {
	name, _, _ := strings.Cut(word, "=")
	return len(name) > 2 && strings.HasPrefix(name, "--") && strings.HasPrefix(flag, name) && !strings.Contains(flag, "=")
}

// gitReadOnly allows a command whose flags all read; a value with a read
// flag is the key.
func gitReadOnly(what string, rest []Word, readFlags ...string) Op {
	read := false
	for _, w := range rest {
		if !strings.HasPrefix(w.Text, "-") {
			continue
		}

		ok := false
		for _, f := range readFlags {
			ok = ok || w.Text == f
		}

		if !ok {
			return notSafe(what + " " + w.Text)
		}

		read = read || (w.Text != "--global" && w.Text != "--local" && w.Text != "-z" && w.Text != "--null" && w.Text != "--includes" && w.Text != "--show-origin" && w.Text != "--show-scope" && w.Text != "--name-only")
	}

	if !read {
		return notSafe(what + " that writes")
	}

	return Op{}
}

func gitRemote(rest []Word) Op {
	switch {
	case len(rest) == 0:
		return Op{}
	case len(rest) == 1 && (rest[0].Text == "-v" || rest[0].Text == "--verbose"):
		return Op{}
	case rest[0].Text == "get-url" || rest[0].Text == "show" || rest[0].Text == "update" || rest[0].Text == "prune":
		return Op{}
	}

	return notSafe("git remote " + rest[0].Text)
}

func gitTagOp(p parsed, dir string, repos Repos) Op {
	if p.dynName {
		return Op{Kind: Release, What: "git tag", Deny: "the tag, the commit or a flag is not literal"}
	}

	for _, f := range []string{"-l", "--list", "-d", "--delete", "-v", "--verify", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at"} {
		if p.has(f) {
			return Op{}
		}
	}

	if len(p.pos) == 0 {
		return Op{}
	}

	op := Op{Kind: Release, What: "git tag", Tag: p.pos[0].Text}
	if len(p.pos) != 2 || !headRe.MatchString(strings.ToLower(p.pos[1].Text)) {
		return deny(op, "pin the commit: git tag <tag> <the full commit id>")
	}

	op.Head = strings.ToLower(p.pos[1].Text)
	op.Repo, _ = repos.RemoteRepo(dir, "")
	return op
}

// ghCloseFlags are the flags of a close.
var ghCloseFlags = words("-R --repo -c --comment -r --reason")

// ghReviewFlags are the flags of a review that only comments, and ghRerunFlags
// those of a run that starts again.
var (
	ghReviewFlags = words("-R --repo -c --comment -b --body -F --body-file")
	ghRerunFlags  = words("-R --repo --failed -d --debug")
)

// pushFlags are the flags of a safe or an approved push.
var pushFlags = words("-u --set-upstream -d --delete -q --quiet -v --verbose -n --dry-run --progress --no-progress --porcelain")

// gitPushOp allows one form with no approval:
// `git push [-u] <remote> <src>:refs/heads/<branch>`, the target written in
// full, for a branch that is not main, master, HEAD or one of startsRelease,
// or HEAD alone, when gate.go finds that such a branch is checked out. With an
// explicit target, git does not use the remote's configured push refspecs.
// A tag push and a delete can be approved. Everything else is denied.
func gitPushOp(p parsed, dir string, repos Repos) Op {
	what := Op{What: "git push"}
	if p.dynName || p.cluster {
		return deny(what, "write the push with literal words and its flags apart")
	}

	for name := range p.flags {
		switch {
		case name == "--force-with-lease":
		case name == "-f" || name == "--force":
			return deny(what, "the flag "+name+" does not say what it removes. "+forceForm)
		case !pushFlags[name]:
			return deny(what, "the flag "+name+" is not allowed on a push (a mirror, --all, --tags and a push option are never allowed)")
		}
	}

	if len(p.pos) != 2 {
		return deny(what, "name the remote and one refspec. "+pushForm)
	}

	remote, spec := p.pos[0].Text, p.pos[1].Text
	repo, _ := repos.RemoteRepo(dir, remote)
	if p.has("--force-with-lease") {
		return pushForce(p, spec, repo)
	}

	if p.has("-d", "--delete") || strings.HasPrefix(spec, ":") {
		return pushDelete(strings.TrimPrefix(spec, ":"), repo, p.has("-d", "--delete") && strings.HasPrefix(spec, ":"))
	}

	// A + in front of the refspec is a --force for it.
	if strings.HasPrefix(spec, "+") {
		return deny(what, "a + in front of the refspec is a force push that does not say what it removes. "+forceForm)
	}

	src, dst, colon := strings.Cut(spec, ":")
	if colon && strings.HasPrefix(dst, "refs/tags/") {
		return pushTag(src, strings.TrimPrefix(dst, "refs/tags/"), repo)
	}

	if spec == "HEAD" { // git pushes it to the branch of the same name
		what.pushesHead, what.dir = true, dir
		return what
	}

	branch, full := strings.CutPrefix(dst, "refs/heads/")
	if !colon || !full || src == "" {
		return deny(what, pushForm)
	}

	if why := plainBranch(branch); why != "" {
		return deny(what, why)
	}

	return Op{}
}

// pushForm is how to write a push that needs no approval.
const pushForm = "Push only as git push -u <remote> HEAD, or git push -u <remote> HEAD:refs/heads/<branch>, the target written in full"

// startsRelease is a branch that a workflow of a release can listen to.
var startsRelease = regexp.MustCompile(`^(v[0-9].*|release|release/.*|release-[0-9].*)$`)

// forceForm is the one form of a force push that the person can approve. It
// names both commits, and git refuses it when the branch is at another one.
const forceForm = "Push a new commit, or name both commits: git push --force-with-lease=<branch>:<the old full commit id> <remote> <the new full commit id>:refs/heads/<branch>"

func pushForce(p parsed, spec, repo string) Op {
	op := Op{Kind: Force, What: "git push --force-with-lease", Repo: repo}
	lease, n := p.one("--force-with-lease")
	branch, old, _ := strings.Cut(lease, ":")
	src, dst, _ := strings.Cut(spec, ":")
	op.Target, op.Old, op.Head = branch, strings.ToLower(old), strings.ToLower(src)
	switch {
	case n != 1 || p.dynamic("--force-with-lease") || p.has("-d", "--delete") || dst != "refs/heads/"+branch ||
		!headRe.MatchString(op.Old) || !headRe.MatchString(op.Head):
		return deny(op, forceForm)
	case plainBranch(branch) != "":
		return deny(op, plainBranch(branch))
	case repo == "":
		return deny(op, "the gate cannot tell which repo the remote is")
	}

	return op
}

// plainBranch says why a branch name may not be pushed with no approval.
func plainBranch(b string) string {
	lower := strings.ToLower(b)
	switch {
	case !branchRe.MatchString(b) || strings.Contains(b, ".."):
		return "the branch name " + b + " is not a plain name"
	case lower == "main" || lower == "master" || lower == "head":
		return "a push to " + b + " names no PR; merge the PR with gh pr merge --match-head-commit"
	case strings.HasPrefix(lower, "refs/") || strings.HasPrefix(lower, "tags/") || strings.HasPrefix(lower, "heads/") || strings.HasPrefix(lower, "remotes/"):
		return "git reads " + b + " as a ref, not a branch name"
	case startsRelease.MatchString(lower):
		return "the branch " + b + " can start a release; ask your user to push it"
	}

	return ""
}

const pushDeleteWhat = "git push --delete"

func pushDelete(target, repo string, twice bool) Op {
	op := Op{Kind: Delete, What: pushDeleteWhat, Repo: repo, Target: strings.TrimPrefix(target, "refs/heads/")}
	lower := strings.ToLower(op.Target)
	switch {
	case twice:
		return deny(op, "use --delete <branch> or :<branch>, not both")
	case !branchRe.MatchString(op.Target) || strings.Contains(op.Target, "..") || lower == "main" || lower == "master" || lower == "head":
		return deny(op, "a delete of main, master, HEAD or a name that is not plain is never allowed")
	case releaseTag.MatchString(op.Target):
		return deny(op, neverTag)
	case repo == "":
		return deny(op, "the gate cannot tell which repo the remote is")
	}

	return op
}

func pushTag(src, tag, repo string) Op {
	op := Op{Kind: Release, What: "git push of a tag", Repo: repo, Tag: tag}
	switch {
	case !headRe.MatchString(strings.ToLower(src)):
		return deny(op, "push the tag as <the full commit id>:refs/tags/<tag>")
	case repo == "":
		return deny(op, "the gate cannot tell which repo the remote is")
	}

	op.Head = strings.ToLower(src)
	return op
}
