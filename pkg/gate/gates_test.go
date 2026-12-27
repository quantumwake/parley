package gate

import (
	"context"
	"strings"
	"testing"
)

func gated1(g Gates, line string) Result {
	d, _, _ := deps(Evidence{})
	return Check(context.Background(), Request{Line: line, Dir: "/work", InDir: true, Session: session, Now: now, Gates: g}, d)
}

// Each state of the gates, with each form of a command.
func TestEachGateAndEachForm(t *testing.T) {
	const y, n = true, false
	states := []struct {
		name string
		g    Gates
	}{
		{"both on", Gates{}},
		{"github off", Gates{GitHubOff: true}},
		{"kubernetes off", Gates{KubernetesOff: true}},
		{"both off", Gates{GitHubOff: true, KubernetesOff: true}},
		{"context dev, github off", Gates{GitHubOff: true, Contexts: []string{"dev"}}},
	}
	for _, c := range []struct {
		line string
		runs [5]bool
	}{
		{"make test", [5]bool{y, y, y, y, y}},
		{"git push origin main", [5]bool{n, y, n, y, y}},
		{"gh pr merge 31 -R acme/app", [5]bool{n, y, n, y, y}},
		{"hub sync", [5]bool{n, y, n, y, y}},
		{"curl https://api.github.com/x", [5]bool{n, y, n, y, y}},
		{"git-push origin main", [5]bool{n, y, n, y, y}},
		{"/usr/bin/git push origin main", [5]bool{n, y, n, y, y}},
		{"npx gh pr merge 1", [5]bool{n, y, n, y, y}},
		{"xargs gh pr merge", [5]bool{n, y, n, y, y}},
		{"bash -c 'git push origin main'", [5]bool{n, y, n, y, y}},
		{`bash -c 'echo "$0"' git`, [5]bool{n, y, n, y, y}},
		{"export GH_HOST=x", [5]bool{n, y, n, y, y}},

		{"kubectl get pods", [5]bool{n, n, y, y, n}},
		{"helm list", [5]bool{n, n, y, y, n}},
		{"/usr/local/bin/kubectl get pods", [5]bool{n, n, y, y, n}},
		{"KUBECONFIG=/x kubectl get pods", [5]bool{n, n, y, y, n}},
		{"sudo kubectl get pods", [5]bool{n, n, y, y, n}},
		{"npx kubectl get pods", [5]bool{n, n, y, y, n}},
		{"xargs kubectl delete pod", [5]bool{n, n, y, y, n}},
		{"bash -c 'kubectl get pods'", [5]bool{n, n, y, y, n}},
		{`bash -c 'echo "$0"' git $X`, [5]bool{n, n, n, y, n}},
		{`"$D/git" push origin main`, [5]bool{n, y, n, y, y}},
		{`"$D/kubectl" get pods`, [5]bool{n, n, y, y, n}},
		{`bash -c 'echo "$0"' kubectl`, [5]bool{n, n, y, y, n}},
		{`bash -c 'echo "$0"' kubectl git`, [5]bool{n, n, n, y, n}},
		{`bash -c '"$0" get pods' kubectl`, [5]bool{n, n, n, y, n}},
		{"docker run bitnami/kubectl get pods", [5]bool{n, n, y, y, n}},
		{"kubectl --context dev get pods", [5]bool{n, n, y, y, y}},
		{"helm --kube-context dev list", [5]bool{n, n, y, y, y}},
		{"parley kind demo kubectl get pods", [5]bool{y, y, y, y, y}},

		// It can be a tool of any gate that is on.
		{"$X get pods", [5]bool{n, n, n, y, n}},
		{`bash -c "$X"`, [5]bool{n, n, n, y, n}},
		{"echo 'open", [5]bool{n, n, n, y, n}},
		{"echo " + strings.Repeat("x", maxLine), [5]bool{n, n, n, y, n}},
		{"git push origin main; kubectl get pods", [5]bool{n, n, n, y, n}},
	} {
		for i, s := range states {
			if r := gated1(s.g, c.line); r.Allow != c.runs[i] {
				t.Errorf("%s: %.80q runs %v: %s", s.name, c.line, r.Allow, r.Reason)
			}
		}
	}
}

// With a list of contexts, a command runs only when it is certain which cluster
// it goes to.
func TestOnlyAnAllowedContextRuns(t *testing.T) {
	g := Gates{GitHubOff: true, Contexts: []string{"dev", "arn:aws:eks:eu-west-1:1:cluster/x"}}
	for _, line := range []string{
		"kubectl --context dev get pods -A",
		"kubectl --context=dev get pods -n kube-system -o json",
		"kubectl --context 'dev' get pods -ojson -nkube-system -lapp=server",
		"kubectl --context arn:aws:eks:eu-west-1:1:cluster/x get pods",
		"kubectl --context dev get pods -o 'jsonpath={.items[*].metadata.name}'",
		"kubectl --context dev exec -it web -- ls -las --server x",
		`kubectl --context dev exec web -c app -- sh -c "echo $X"`,
		"kubectl --context dev config current-context",
		"kubectl --context dev create deployment web --image=nginx",
		"kubectl --context dev create -f x.yaml",
		"kubectl --context dev run web --image=x --rm -- ls --server x",
		"kubectl --context dev attach web -it -- ls --server x",
		"set -e; kubectl --context dev get pods",
		"kubectl --context dev get pods; A=1",
		"A=$(kubectl --context dev get pods -o name)",
		"kubectl --context dev",
		"kubectl --context dev get pods | grep server",
		"kubectl --context dev apply -f - <<'EOF'\nkind: Pod\nEOF",
		"cd deploy && kubectl --context dev apply -f x.yaml",
		"helm --kube-context dev upgrade app ./chart --set a=b",
		"helm --kube-context=dev template x -s templates/a.yaml",
	} {
		if r := gated1(g, line); !r.Allow {
			t.Errorf("%s: %s", line, r.Reason)
		}
	}

	for _, line := range []string{
		"kubectl get pods",
		"kubectl --context prod get pods",
		"kubectl --context=prod get pods",
		"kubectl --context DEV get pods",
		"kubectl --context dev2 get pods",
		"kubectl --context dev,prod get pods",
		"kubectl --context '' get pods",
		"kubectl --context= get pods",
		"kubectl --context",
		`kubectl --context "$C" get pods`,
		"kubectl --context $(cat c) get pods",
		"kubectl --context {dev,--server=x} get pods",
		"kubectl get pods --context dev",
		"kubectl get pods -l --context=dev", // the value of -l: the default cluster
		"kubectl -n --context=dev get pods",
		"kubectl --context dev get pods --context prod",
		"kubectl --context dev get pods --context=prod",
		"kubectl --context dev get pods -n -- --context=prod",
		"kubectl --context dev --context prod get pods",
		"kubectl --context dev --kubeconfig /x get pods",
		"kubectl --context dev get pods --kubeconfig=/x",
		"kubectl --context dev get pods '--kubeconfig=/x'",
		"kubectl --context dev get pods --server https://x",
		"kubectl --context dev get pods -s https://x",
		"kubectl --context dev get pods -shttps://x",
		"kubectl --context dev get pods -As https://x",
		"kubectl --context dev get pods --token x",
		"kubectl --context dev get pods --cluster prod",
		"kubectl --context dev get pods --user admin",
		"kubectl --context dev get pods --kuberc /x",
		"kubectl --context dev get pods $EXTRA",
		`kubectl --context dev get pods "$EXTRA"`,
		"kubectl --context dev get *",
		"kubectl --context dev get pod-?",
		"kubectl --context dev$X get pods",
		"kubectl --context=dev$X get pods",
		"kubectl --context dev -n x config use-context prod",
		"PATH=/x kubectl --context dev get pods",
		"read KUBECONFIG < f; kubectl --context dev get pods",
		"printf -v KUBECONFIG /x; kubectl --context dev get pods",
		"kubectl --context dev config use-context prod",
		"kubectl --context dev ctx prod", // the program kubectl-ctx
		"kubectl --context dev create thing x",
		"helm --kube-context dev diff upgrade a b",
		"kubectl --context dev config set-context dev --namespace x",
		"kubectl --context dev config view --raw",
		"kubectl --context dev config",
		"KUBECONFIG=/x kubectl --context dev get pods",
		"KUBECONFIG=/x; kubectl --context dev get pods",
		"export KUBECONFIG=/x && kubectl --context dev get pods",
		"HOME=/x kubectl --context dev get pods",
		"HOME=/x; kubectl --context dev get pods",
		"export HOME=/x; kubectl --context dev get pods",
		"env KUBECONFIG=/x kubectl --context dev get pods",
		"sudo kubectl --context dev get pods",
		"/tmp/kubectl --context dev get pods",
		"$D/kubectl --context dev get pods",
		"xargs kubectl --context dev delete pod",
		"npx kubectl --context dev get pods",
		"kubectl --context dev get pods --as system:admin",
		"kubectl --context dev get pods --as=system:admin",
		"kubectl --context dev get pods --as-group x",
		"kubectl --context dev get pods --as-uid=1",
		"kubectl --context dev get pods --client_certificate=/x",
		"kubectl --context dev get pods --insecure_skip_tls_verify",
		"kubectl --context dev get pods --tls-server-name x",
		"kubectl --context dev get pods --proxy-url=http://x",
		"helm --kube-context dev list --kube_token x",
		"helm --kube-context dev list -- --kubeconfig=/x",
		"kubectl --context dev -- config rename-context prod dev",
		"kubectl --context dev get pod-[ab]",
		"kubectl --context dev get {pods,--server=x}",
		"source .env && kubectl --context dev get pods",
		"set -a; . ./.env; set +a; kubectl --context dev get pods",
		"export KU''BECONFIG=/x; kubectl --context dev get pods",
		"v=K; export ${v}UBECONFIG=/x; kubectl --context dev get pods",
		"export AWS_PROFILE=prod; kubectl --context dev get pods",
		"export XDG_DATA_HOME=/x; helm --kube-context dev list",
		"AWS_PROFILE=prod; kubectl --context dev get pods",
		"if true; then A=1; fi; kubectl --context dev get pods",
		"A=1; bash -c 'kubectl --context dev get pods'",
		": ${HOME:=/x}; kubectl --context dev get pods",
		"for HOME in /x; do kubectl --context dev get pods; done",
		"unset HOME; kubectl --context dev get pods",
		"env -u HOME kubectl --context dev get pods",
		"env -i kubectl --context dev get pods",
		"read HOME < f; kubectl --context dev get pods",
		"printf -v HOME /x; kubectl --context dev get pods",
		"while true; do kubectl --context dev get pods; . ./x; done",
		"alias k='kubectl --context prod'\nkubectl --context dev get pods",
		"kubectl --context dev get pods; kubectl get pods",
		"helm list",
		"helm list --kube-context dev",
		"helm --kube-context prod list",
		"helm --kube-context dev list --kube-context prod",
		"helm --kube-context dev list --kubeconfig /x",
		"helm --kube-context dev list --kube-apiserver https://x",
		"helm --kube-context dev list --kube-token x",
		"helm --kube-context dev install a b --post-renderer ./x",
		"helm --kube-context dev plugin install https://x",
		"helm --context dev list",
		"HELM_KUBEAPISERVER=x; helm --kube-context dev list",
	} {
		if r := gated1(g, line); r.Allow {
			t.Errorf("it runs: %s", line)
		}
	}
}

// An empty name in the file is no context.
func TestAnEmptyContextIsNone(t *testing.T) {
	for _, line := range []string{"kubectl --context= get pods", "helm --kube-context= list"} {
		if r := gated1(Gates{Contexts: []string{""}}, line); r.Allow || !strings.Contains(r.Reason, "name the context first") {
			t.Errorf("%s: %+v", line, r)
		}
	}
}

// A refusal names the gate and the command that a person runs.
func TestARefusalTellsTheWayOut(t *testing.T) {
	for _, c := range []struct {
		g            Gates
		line         string
		has, without string
	}{
		{Gates{}, "kubectl get pods", "parley gates allow kubernetes --context", "gates off github"},
		{Gates{}, "npx helm list", "[gate: kubernetes]", "gates off github"},
		{Gates{Contexts: []string{"dev"}}, "kubectl --context prod get pods", `"prod" is not allowed. Allowed: dev`, "gates off github"},
		{Gates{}, "git push origin main", "parley gates off github", "kubernetes"},
		{Gates{}, "npx gh pr list", "[gate: github]", "kubernetes"},
		{Gates{}, "$X", "[gates: github, kubernetes]", ""},
		{Gates{GitHubOff: true}, "$X", "parley gates off kubernetes", "github"},
		{Gates{KubernetesOff: true}, "$X", "parley gates off github", "kubernetes"},
		{Gates{GitHubOff: true}, "echo 'open", "[gate: kubernetes]", "github"},
		{Gates{GitHubOff: true, KubernetesOff: true, Broken: "the file is broken"}, "kubectl get pods", "the file is broken", "gates off"},
	} {
		r := gated1(c.g, c.line)
		if r.Allow || !strings.Contains(r.Reason, c.has) || c.without != "" && strings.Contains(r.Reason, c.without) {
			t.Errorf("%s: %s", c.line, r.Reason)
		}
	}
}
