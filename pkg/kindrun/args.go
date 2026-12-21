package kindrun

import (
	"slices"
	"sort"
	"strings"
)

// kubectlSafe are the kubectl commands that run. A name that is not here can be
// a plugin, which is another program. edit and kustomize can start one too.
var kubectlSafe = words(`annotate api-resources api-versions apply attach auth autoscale certificate
	cluster-info config cordon cp create debug delete describe diff drain events exec explain
	expose get label logs patch port-forward replace rollout run scale set taint top uncordon
	version wait`)

// kubectl looks for a plugin under create, and only there. With a flag before the
// command, as parley writes it, it does not look today; this list does not count
// on that.
var createSafe = words(`clusterrole clusterrolebinding cm configmap cronjob cj deploy deployment ing
	ingress job namespace ns pc pdb poddisruptionbudget priorityclass quota resourcequota role
	rolebinding sa secret service serviceaccount svc token`)

// The kubectl config commands that only read.
var configSafe = words("view current-context get-contexts get-clusters")

// helmSafe has no push and no registry: they publish.
var helmSafe = words(`dep dependency get history install lint list ls pull repo rollback show
	status template test uninstall upgrade version`)

// targetFlags change the cluster, who kubectl is there, or how it knows that it
// is the right one, or send its traffic through another machine. parley sets the
// first ones itself.
var targetFlags = words(`--kubeconfig --context --cluster --server --user --token --username --password
	--kuberc --tls-server-name --insecure-skip-tls-verify --certificate-authority
	--client-certificate --client-key --proxy-url`)

// createUser: a local --user of these names the subject of a binding.
var createUser = words("clusterrolebinding rolebinding")

// switches take no value in any command that has them, so a -- after one ends
// the flags.
var switches = words("-i -t -it -ti --stdin --tty --rm --quiet -q --command --attach --privileged")

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}

	return out
}

// checkArgs says why kubectl or helm cannot run with these words, or "". The
// command comes first, so that no flag can hide it.
func checkArgs(prog string, args []string) string {
	safe := kubectlSafe
	if prog == "helm" {
		safe = helmSafe
	}

	if len(args) == 0 || !safe[args[0]] {
		what := ""
		if len(args) > 0 {
			what = " " + args[0]
		}

		return prog + what + " does not run here. Write the command right after " + prog + ", one of: " + list(safe)
	}

	if why := checkSub(prog, args); why != "" {
		return why
	}

	for i, a := range args {
		if a == "--" {
			// `-n --` makes the -- a value, and the flags go on after it.
			if before := args[i-1]; strings.HasPrefix(before, "-") && !switches[before] && !strings.Contains(before, "=") {
				return "a -- right after " + before + " can be its value. Write a word that is not a flag before the --"
			}

			return ""
		}

		if why := checkFlag(prog, args, a); why != "" {
			return why
		}
	}

	return ""
}

// checkSub reads the second word where it can be another program.
func checkSub(prog string, args []string) string {
	second := secondWord(args)
	switch {
	case prog != "kubectl":
	case args[0] == "config" && !configSafe[second]:
		return "kubectl config may only read here: " + list(configSafe)
	case args[0] == "create" && second != "" && !createSafe[second]:
		return "kubectl create " + second + " can be a plugin"
	case args[0] == "apply" && slices.Contains(args, "edit-last-applied"):
		return "kubectl apply edit-last-applied opens an editor" // wherever it stands: a flag can come before it
	}

	return ""
}

// secondWord is the word that says what `create` or `config` is about: the next
// one, or the one after the namespace. "" when another flag comes first.
func secondWord(args []string) string {
	rest := args[1:]
	for len(rest) > 0 {
		name, _, hasValue := strings.Cut(rest[0], "=")
		switch {
		case !strings.HasPrefix(rest[0], "-"):
			return rest[0]
		case name != "-n" && name != "--namespace":
			return ""
		case hasValue || len(rest) == 1:
			rest = rest[1:]
		default:
			rest = rest[2:]
		}
	}

	return ""
}

// checkFlag reads every word as a flag, also one that is the value of the flag
// before it: that refuses too much, never too little.
func checkFlag(prog string, args []string, a string) string {
	name, _, _ := strings.Cut(a, "=")
	name = strings.ReplaceAll(name, "_", "-") // kubectl reads both
	switch {
	case name == "--user" && args[0] == "create" && createUser[secondWord(args)]:
		return ""
	case targetFlags[name], prog == "helm" && strings.HasPrefix(name, "--kube-") && name != "--kube-version":
		return name + " does not work here: parley chooses the cluster"
	case prog == "helm" && strings.HasPrefix(name, "--post-renderer"):
		return "--post-renderer runs another program"
	case prog == "kubectl" && name == "--edit":
		return "--edit opens an editor"
	case prog == "kubectl" && shortServer(args[0], a):
		return "-s is --server in kubectl, and " + a + " can hold it. Write the short flags apart"
	}

	return ""
}

// shortServer says whether a word of short flags can hold -s. After -n, -o, -l
// and -L the rest of the word is the value. So it is after -f, but in logs -f is
// a switch.
func shortServer(command, a string) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' || strings.IndexByte("nolL", a[1]) >= 0 || (a[1] == 'f' && command != "logs") {
		return false
	}

	letters, _, _ := strings.Cut(a, "=")
	return strings.Contains(letters, "s")
}

func list(m map[string]bool) string {
	out := make([]string, 0, len(m))
	for w := range m {
		out = append(out, w)
	}

	sort.Strings(out)
	return strings.Join(out, " ")
}
