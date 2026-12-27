package gate

// gates.go is the switch of each gate. A person turns a gate on or off
// (`parley gates`); pkg/plugin keeps the answer in a file of the machine.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The names of the gates.
const (
	GitHubGate     = "github"
	KubernetesGate = "kubernetes"
)

// Gates says which gates are on. The zero value is each gate on, with no
// context allowed: who says nothing gets the strict answer.
type Gates struct {
	GitHubOff     bool
	KubernetesOff bool
	// Contexts are the contexts that kubectl and helm may use while the
	// kubernetes gate is on. None: they never run.
	Contexts []string
	// Broken says why the state cannot be read. Then each gate is on.
	Broken string
}

// AllOff says that the gate has nothing to check.
func (g Gates) AllOff() bool { return g.Broken == "" && g.GitHubOff && g.KubernetesOff }

// reads says whether a gate that is on reads the program tool.
func (g Gates) reads(tool string) bool {
	switch {
	case tool == "kubectl" || tool == "helm":
		return !g.KubernetesOff
	case gatedTools[tool] || githubTools[tool] || strings.HasPrefix(tool, "git-"):
		return !g.GitHubOff
	}

	return false
}

// gateOfTool is the gate that reads the program tool.
func gateOfTool(tool string) string {
	if tool == "kubectl" || tool == "helm" {
		return KubernetesGate
	}

	return GitHubGate
}

// wayOut is the end of a refusal: which gate it was, and what a person can run
// to change it. gate is "" when the line cannot be read, so that each gate that
// is on refuses it.
func (g Gates) wayOut(gate string) string {
	const lead = " A person can change this in a terminal: "
	switch {
	case g.Broken != "":
		return " " + g.Broken
	case gate == KubernetesGate:
		return " [gate: kubernetes]" + lead + "parley gates off kubernetes, or parley gates allow kubernetes --context <name>"
	case gate == GitHubGate:
		return " [gate: github]" + lead + "parley gates off github"
	case g.GitHubOff:
		return " [gate: kubernetes]" + lead + "parley gates off kubernetes"
	case g.KubernetesOff:
		return " [gate: github]" + lead + "parley gates off github"
	}

	return " [gates: github, kubernetes]" + lead + "parley gates off github, and parley gates off kubernetes"
}

// ContextName is the form of a context that a person can allow: a name that a
// shell and kubectl take as one plain word.
var ContextName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/@+-]*$`)

// movesCluster finds, anywhere in a line, what can make a context name another
// cluster: a variable that kubectl or helm reads, another home or user, and an
// alias.
var movesCluster = regexp.MustCompile(`KUBE|HELM_|\bHOME\b\+?=|\b(sudo|doas|su|alias)\b|\benv\s+-`)

// setters are commands that can set a variable of the shell, or run a file that
// does. With one on the line, a context name can be another cluster.
var setters = words(". source eval export declare typeset local readonly read for select mapfile readarray getopts let unset alias")

// setsInWord finds a variable that an expansion sets: ${NAME:=value}.
var setsInWord = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*:?=`)

// movesKube says what on a line can move the kubeconfig or the identity of the
// cluster command c, or "".
func movesKube(line string, c Simple, cmds []Simple) string {
	if found := movesCluster.FindString(line); found != "" {
		return found
	}

	if c.AfterSet || setsInWord.MatchString(line) {
		return "a variable that the line sets"
	}

	for _, other := range cmds {
		prog := other.Program()
		if setters[prog] || prog == "printf" && len(other.Args) > 1 && strings.HasPrefix(other.Args[1].Text, "-v") {
			return prog
		}
	}

	return ""
}

// kubeForbidden are the flags that choose the cluster or the identity apart
// from the context, or read more flags. Each is a flag and its value.
var kubeForbidden = map[string][]string{
	"kubectl": {"--as", "--as-group", "--as-uid", "--as-user-extra", "--proxy-url", "--context", "--kubeconfig", "--kuberc", "--cluster", "--user", "--server", "--token", "--username", "--password",
		"--client-certificate", "--client-key", "--certificate-authority", "--insecure-skip-tls-verify", "--tls-server-name"},
	// --kube-apiserver, --kube-token, --kubeconfig, …
	"helm": {"--kube", "--post-renderer"},
}

// classifyKube reads kubectl or helm while contexts are allowed. The context
// must be the first word: later on, it can be the value of another flag, and
// then the command goes to the default cluster.
func classifyKube(prog string, c Simple, allowed []string) Op {
	op := Op{What: prog}
	flag := "--context"
	if prog == "helm" {
		flag = "--kube-context"
	}

	form := prog + " " + flag + " <name> <command>"
	switch {
	case c.Args[0].Dynamic || c.Args[0].Text != prog:
		return deny(op, "run it by its name: "+form)
	case c.Added:
		return deny(op, "xargs or find -exec adds words the gate cannot see")
	case foreignEnv(c.Env) != "":
		return deny(op, "a variable in front of "+prog+" ("+foreignEnv(c.Env)+") can change where it goes")
	}

	name, rest, ok := leadingContext(flag, c.Args[1:])
	if !ok {
		return deny(op, "name the context first, as a plain word: "+form+". Allowed: "+strings.Join(allowed, ", "))
	}

	if !slices.Contains(allowed, name) {
		return deny(op, fmt.Sprintf("the context %q is not allowed. Allowed: %s", name, strings.Join(allowed, ", ")))
	}

	if len(rest) > 0 && rest[0].Text == "--" {
		return deny(op, "write the command right after the context")
	}

	if prog == "kubectl" {
		rest = beforeEnd(rest)
	}

	for _, w := range rest {
		if w.Dynamic || w.Splits || !w.Quoted && strings.ContainsAny(w.Text, "*?[") {
			return deny(op, "a word is not literal, so it can be a flag that changes the cluster. Write it out, or quote it")
		}

		name := strings.ReplaceAll(w.Text, "_", "-") // kubectl reads both
		for _, f := range kubeForbidden[prog] {
			if name == f || strings.HasPrefix(name, f+"=") || prog == "helm" && strings.HasPrefix(name, f) {
				return deny(op, f+" can change where it goes; only "+flag+" at the start may do that")
			}
		}

		if prog == "kubectl" && shortServer(w.Text) {
			return deny(op, "-s names a server; only "+flag+" at the start may do that")
		}
	}

	return kubeCommand(op, prog, rest)
}

// ownCommands are the commands of kubectl and helm themselves. Another word
// starts a plugin: the program kubectl-<word>, or one that helm installed.
var ownCommands = map[string]map[string]bool{
	"kubectl": words("alpha annotate api-resources api-versions apply attach auth autoscale certificate cluster-info completion config cordon cp create " +
		"debug delete describe diff drain edit events exec explain expose get help kustomize label logs options patch plugin port-forward proxy replace " +
		"rollout run scale set taint top uncordon version wait"),
	"helm": words("completion create del delete dep dependencies dependency env fetch get help hist history inspect install lint list ls package plugin " +
		"pull push registry repo rollback search show status template test un uninstall upgrade verify version"),
}

// createCommands follow kubectl create. Another word there starts a plugin too.
var createCommands = words("clusterrole clusterrolebinding cj cm configmap cronjob deploy deployment ing ingress job namespace ns pc pdb " +
	"poddisruptionbudget priorityclass quota resourcequota role rolebinding sa secret service serviceaccount svc token")

// kubeCommand refuses the commands that change what a context means, or that
// run a program of a plugin.
func kubeCommand(op Op, prog string, rest []Word) Op {
	sub := func(i int) string {
		if i < len(rest) {
			return rest[i].Text
		}

		return ""
	}
	if strings.HasPrefix(sub(0), "-") {
		return deny(op, "write the command right after the context")
	}

	const plugin = " is not a command of its own, so it starts a plugin, and that program can use another cluster"
	switch {
	case sub(0) != "" && !ownCommands[prog][sub(0)]:
		return deny(op, prog+" "+sub(0)+plugin)
	case prog == "kubectl" && sub(0) == "create" && sub(1) != "" && !strings.HasPrefix(sub(1), "-") && !createCommands[sub(1)]:
		return deny(op, "kubectl create "+sub(1)+plugin)
	case prog == "kubectl" && sub(0) == "config" && sub(1) != "get-contexts" && sub(1) != "current-context":
		return deny(op, "kubectl config can change what a context means; only get-contexts and current-context run")
	case prog == "helm" && sub(0) == "plugin":
		return deny(op, "helm plugin installs or changes programs that helm runs")
	}

	return op
}

// leadingContext reads the context at the start of args.
func leadingContext(flag string, args []Word) (name string, rest []Word, ok bool) {
	if len(args) == 0 || args[0].Dynamic || args[0].Splits {
		return "", nil, false
	}

	if value, inline := strings.CutPrefix(args[0].Text, flag+"="); inline {
		return value, args[1:], value != ""
	}

	if args[0].Text != flag || len(args) < 2 || args[1].Dynamic || args[1].Splits {
		return "", nil, false
	}

	return args[1].Text, args[2:], true
}

// switches are flags of kubectl that take no value, so a -- after one of them
// ends the flags.
var switches = words("-i -t -it -ti --stdin --tty --rm --quiet -q")

// beforeEnd is the words before the -- that ends the flags: what comes after
// it goes to a container. A -- after a flag can be the value of that flag.
func beforeEnd(args []Word) []Word {
	for i, w := range args {
		if w.Text != "--" || w.Dynamic {
			continue
		}

		if i > 0 && strings.HasPrefix(args[i-1].Text, "-") && !strings.Contains(args[i-1].Text, "=") && !switches[args[i-1].Text] {
			continue
		}

		return args[:i]
	}

	return args
}

// shortServer finds -s among short flags written together: -s, -As, -shttps://…
// The value of -n, -o, -l and -L can hold an s.
func shortServer(text string) bool {
	if len(text) < 2 || text[0] != '-' || text[1] == '-' {
		return false
	}

	for _, r := range text[1:] {
		switch r {
		case 's':
			return true
		case 'n', 'o', 'l', 'L', '=':
			return false
		}
	}

	return false
}
