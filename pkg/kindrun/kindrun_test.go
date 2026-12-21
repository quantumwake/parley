package kindrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const kindFile = `apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: QUJD+/=
    server: https://127.0.0.1:62615
  name: kind-dev
contexts:
- context:
    cluster: kind-dev
    user: kind-dev
  name: kind-dev
current-context: kind-dev
kind: Config
preferences: {}
users:
- name: kind-dev
  user:
    client-certificate-data: QUJD
    client-key-data: QUJD
`

// world is a machine with one kind cluster. It notes what ran, and what was in
// the kubeconfig at that moment.
type world struct {
	text     string
	err      error
	argv     []string
	env      []string
	file     string
	mode     os.FileMode
	out, bad bytes.Buffer
}

func (w *world) run(args ...string) int {
	return Main(context.Background(), args, Ports{
		Stdout: &w.out, Stderr: &w.bad,
		Environ: []string{"PATH=/bin", "KUBECONFIG=/prod", "KUBERC=/x", "KUBECTL_KUBERC=true", "HELM_KUBEAPISERVER=https://prod", "HELM_KUBECONTEXT=prod", "HELM_KUBETOKEN=x",
			"KUBE_EDITOR=x", "EDITOR=x", "VISUAL=x", "KUBECTL_EXTERNAL_DIFF=x", "HELM_PLUGINS=/p", "HELM_CACHE_HOME=/c"},
		Kubeconfig: func(_ context.Context, name string) (string, error) { return w.text, w.err },
		Run: func(argv, env []string) int {
			w.argv, w.env = argv, env
			w.file = strings.TrimPrefix(argv[1], "--kubeconfig=")
			if info, err := os.Stat(w.file); err == nil {
				w.mode = info.Mode().Perm()
			}

			b, _ := os.ReadFile(w.file)
			w.text = string(b)
			return 7
		},
	})
}

func TestItRunsWithAKubeconfigOfItsOwn(t *testing.T) {
	for prog, flag := range map[string]string{"kubectl": "--context=kind-dev", "helm": "--kube-context=kind-dev"} {
		w := &world{text: kindFile}
		if exit := w.run("dev", prog, "get", "x", "-n", "app"); exit != 7 {
			t.Fatalf("exit %d: %s", exit, w.bad.String())
		}

		if want := []string{prog, "--kubeconfig=" + w.file, flag, "get", "x", "-n", "app"}; !slices.Equal(w.argv, want) {
			t.Errorf("ran %q, want %q", w.argv, want)
		}

		if w.text != kindFile || w.mode != 0o600 || !filepath.IsAbs(w.file) {
			t.Errorf("the file: %v %s", w.mode, w.text)
		}

		if _, err := os.Stat(filepath.Dir(w.file)); !os.IsNotExist(err) {
			t.Errorf("the kubeconfig is still there: %v", err)
		}

		if want := []string{"PATH=/bin", "HELM_CACHE_HOME=/c", "KUBERC=off", "KUBECTL_KUBERC=false"}; !slices.Equal(w.env, want) {
			t.Errorf("env %q", w.env)
		}
	}
}

func TestTheWordsThatRun(t *testing.T) {
	for _, line := range []string{
		"kubectl get pods -A -o wide", "kubectl get pods -lapp=statefs -ojson -nstatefs", "kubectl logs -f deploy/api -c server",
		"kubectl apply -f -", "kubectl exec -it api-0 -- sh -c --server", "kubectl exec api-0 -it -- env", "kubectl exec api-0 -n=x -- ls -s",
		"kubectl config current-context", "kubectl create ns x", "kubectl create -f x.yaml", "kubectl create clusterrolebinding x --user=ana --clusterrole=view",
		"kubectl run t --image=busybox --command -- sleep 3600", "kubectl run t --image=busybox --attach -- echo hi", "kubectl run t --image=x --privileged -- ls --server",
		"kubectl apply -fsvc.yaml", "kubectl get pods -Lapps", "kubectl create -n app rolebinding x --user=ana --role=view", "kubectl create --namespace=app clusterrolebinding x --user=ana",
		"kubectl create -n app cm x", "kubectl apply -k dir", "kubectl apply view-last-applied deploy/x",
		"kubectl auth can-i get pods --as=system:serviceaccount:a:b", "kubectl version", "kubectl port-forward svc/api 8080:80",
		"helm list -A", "helm upgrade --install api ./chart --set a=b --wait", "helm template x . --kube-version 1.30",
	} {
		w := &world{text: kindFile}
		if exit := w.run(append([]string{"dev"}, strings.Fields(line)...)...); exit != 7 {
			t.Errorf("%s: exit %d, %s", line, exit, w.bad.String())
		}
	}
}

func TestTheWordsThatDoNotRun(t *testing.T) {
	for line, want := range map[string]string{
		"kubectl":                                     "right after kubectl",
		"kubectl -n x get pods":                       "right after kubectl",
		"kubectl edit deploy x":                       "does not run here",
		"kubectl kustomize .":                         "does not run here",
		"kubectl myplugin":                            "does not run here",
		"kubectl create myplugin":                     "can be a plugin",
		"kubectl create ns x --edit":                  "opens an editor",
		"kubectl apply edit-last-applied":             "opens an editor",
		"kubectl apply -n app edit-last-applied x":    "opens an editor",
		"kubectl apply --recursive edit-last-applied": "opens an editor",
		"kubectl apply -f x.yaml edit-last-applied":   "opens an editor",
		"kubectl create -n app myplugin":              "can be a plugin",
		"kubectl create --namespace=app myplugin":     "can be a plugin",
		"kubectl create -n app ns x --user=y":         "--user does not work",
		"kubectl get rolebinding --user=x":            "--user does not work",
		"kubectl get pods --proxy-url=http://x:1":     "--proxy-url does not work",
		"kubectl get pods --proxy_url http://x:1":     "--proxy-url does not work",
		"kubectl run t --image -- --server=https://x": "can be its value",
		"kubectl config":                              "only read",
		"kubectl config use-context x":                "only read",
		"helm push x oci://y":                         "does not run here",
		"helm registry login x":                       "does not run here",
		"helm template x . --post-renderer ./x":       "another program",
		"helm template x . --post-renderer-args=x":    "another program",
		"kubectl get pods --kubeconfig /prod":         "--kubeconfig does not work",
		"kubectl get pods --context=prod":             "--context does not work",
		"kubectl get pods --cluster prod":             "--cluster does not work",
		"kubectl get pods --server=https://x":         "--server does not work",
		"kubectl get pods --user x":                   "--user does not work",
		"kubectl create ns x --user=y":                "--user does not work",
		"kubectl get pods --token=x":                  "--token does not work",
		"kubectl get pods --username=x":               "--username does not work",
		"kubectl get pods --password=x":               "--password does not work",
		"kubectl get pods --kuberc=x":                 "--kuberc does not work",
		"kubectl get pods --tls_server_name=x":        "--tls-server-name does not work",
		"kubectl get pods --insecure-skip-tls-verify": "does not work",
		"kubectl get pods --certificate-authority=x":  "does not work",
		"kubectl get pods --client-certificate=x":     "does not work",
		"kubectl get pods --client-key=x":             "does not work",
		"kubectl get pods -s https://x":               "-s is --server",
		"kubectl get pods -As=https://x":              "-s is --server",
		"kubectl logs x -fshttps://x":                 "-s is --server",
		"kubectl logs x -cs":                          "-s is --server",
		"kubectl get pods -n -- --server=https://x":   "can be its value",
		"helm list --kube-apiserver https://x":        "--kube-apiserver does not work",
		"helm list --kube-context=prod":               "--kube-context does not work",
		"helm list --kube-token=x":                    "--kube-token does not work",
		"helm list --kubeconfig=/prod":                "--kubeconfig does not work",
	} {
		w := &world{text: kindFile}
		if exit := w.run(append([]string{"dev"}, strings.Fields(line)...)...); exit != ExitRefused || w.argv != nil || !strings.Contains(w.bad.String(), want) {
			t.Errorf("%s: exit %d, ran %q, said %q, want %q", line, exit, w.argv, w.bad.String(), want)
		}
	}
}

func TestUsage(t *testing.T) {
	for _, c := range []struct {
		args []string
		exit int
		want string
	}{
		{nil, 0, "usage"}, {[]string{"--help"}, 0, "usage"}, {[]string{"dev"}, ExitError, "usage"}, {[]string{"dev", "sh", "-c", "x"}, ExitError, "usage"},
		{[]string{"--name=x", "kubectl", "get"}, ExitError, "not the name"}, {[]string{"../x", "kubectl", "get"}, ExitError, "not the name"},
		{[]string{".dev", "kubectl", "get"}, ExitError, "not the name"}, {[]string{"-dev", "kubectl", "get"}, ExitError, "not the name"},
	} {
		w := &world{text: kindFile}
		if exit := w.run(c.args...); exit != c.exit || w.argv != nil || !strings.Contains(w.out.String()+w.bad.String(), c.want) {
			t.Errorf("%q: exit %d, %s%s", c.args, exit, w.out.String(), w.bad.String())
		}
	}

	w := &world{text: kindFile, err: errors.New("no docker")}
	if exit := w.run("dev", "kubectl", "get", "ns"); exit != ExitError || w.argv != nil || !strings.Contains(w.bad.String(), "no docker") {
		t.Errorf("kind failed: exit %d, %s", exit, w.bad.String())
	}
}

func TestTheKubeconfigMustBeKinds(t *testing.T) {
	swap := func(old, new string) string {
		if !strings.Contains(kindFile, old) {
			t.Fatalf("no %q in the file", old)
		}

		return strings.Replace(kindFile, old, new, 1)
	}

	second := "- cluster:\n    server: https://127.0.0.1:443\n  name: prod\ncontexts:\n"
	foreign := "is not one that kind writes"
	for name, c := range map[string]struct{ file, want string }{
		"kind":                  {kindFile, ""},
		"IPv6":                  {swap("127.0.0.1", "[::1]"), ""},
		"no preferences":        {swap("preferences: {}\n", ""), ""},
		"another machine":       {swap("127.0.0.1", "10.0.0.1"), "not on this machine"},
		"every address":         {swap("127.0.0.1", "0.0.0.0"), "not on this machine"},
		"a loopback prefix":     {swap("127.0.0.1", "127.0.0.1.example.com"), "not on this machine"},
		"no port":               {swap(":62615", ""), "https://127.0.0.1:<port>"},
		"http":                  {swap("https", "http"), "https://127.0.0.1:<port>"},
		"another cluster":       {strings.ReplaceAll(kindFile, "kind-dev", "kind-x"), "the cluster dev alone"},
		"a second cluster":      {swap("contexts:\n", second), "the cluster dev alone"},
		"a context of another":  {swap("    cluster: kind-dev", "    cluster: kind-x"), "the cluster dev alone"},
		"a proxy":               {swap("    server:", "    proxy-url: http://x\n    server:"), "line 5"},
		"an exec plugin":        {swap("    client-key-data: QUJD", "    exec: x"), foreign},
		"an exec block":         {swap("    client-key-data: QUJD", "    exec:\n      command: x"), foreign},
		"another server name":   {swap("    server:", "    tls-server-name: prod\n    server:"), "line 5"},
		"no check of the name":  {swap("    server:", "    insecure-skip-tls-verify: true\n    server:"), "line 5"},
		"an unknown section":    {kindFile + "extensions:\n", foreign},
		"a cluster of one line": {swap("- cluster:", "- cluster: x"), foreign},
		"a server with no text": {swap("    server: https://127.0.0.1:62615", "    server:"), foreign},
		"a path":                {swap(":62615", ":62615/prod"), "https://127.0.0.1:<port>"},
		"an at sign":            {swap(":62615", ":1@prod.example:443"), foreign},
		"a question mark":       {swap(":62615", ":1?x"), foreign},
		"a hash sign":           {swap(":62615", ":1#x"), foreign},
		"a quote":               {swap("https://127.0.0.1:62615", `"https://127.0.0.1:62615"`), foreign},
		"a space":               {swap(":62615", ":62615 x"), foreign},
		"a token":               {swap("client-key-data", "token"), foreign},
		"two servers":           {swap("  name: kind-dev\ncontexts", "    server: https://10.0.0.1:1\n  name: kind-dev\ncontexts"), foreign},
		"two lists of clusters": {kindFile + "clusters:\n", foreign},
		"one name twice":        {swap("contexts:\n", strings.Replace(second, "prod", "kind-dev", 1)), foreign},
		"a list with a value":   {swap("users:", "users: x"), foreign},
		"a comment":             {"# x\n" + kindFile, "line 1"},
		"a second document":     {kindFile + "---\n" + kindFile, foreign},
		"windows line ends":     {strings.ReplaceAll(kindFile, "\n", "\r\n"), "line 1"},
		"empty":                 {"", "line 1"},
		"JSON":                  {`{"clusters":[]}`, "line 1"},
		"cut off":               {"clusters:\n- cluster:\n    server: https://127.0.0.1:1", "not complete"},
	} {
		w := &world{text: c.file}
		exit := w.run("dev", "kubectl", "get", "ns")
		if (c.want == "") != (exit == 7) || !strings.Contains(w.bad.String(), c.want) {
			t.Errorf("%s: exit %d, %q, want %q", name, exit, w.bad.String(), c.want)
		}
	}
}

// The real ports, with a kind and a kubectl of the test on PATH.
func TestRealPorts(t *testing.T) {
	bin := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	write("kind", `[ "$*" = "get kubeconfig --name dev" ] || { echo "no cluster" >&2; exit 1; }`+"\ncat <<'EOF'\n"+kindFile+"EOF\n")
	write("kubectl", `f="${1#--kubeconfig=}"; echo "$2 $3 $(grep -c kind-dev "$f") ${KUBECONFIG-none}" > "`+bin+`/said"; exit 3`)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("KUBECONFIG", "/prod")
	p := Real()
	var bad bytes.Buffer
	p.Stderr = &bad
	if exit := Main(context.Background(), []string{"dev", "kubectl", "version"}, p); exit != 3 {
		t.Fatalf("exit %d: %s", exit, bad.String())
	}

	if said, _ := os.ReadFile(filepath.Join(bin, "said")); string(said) != "--context=kind-dev version 6 none\n" {
		t.Errorf("kubectl got %q", said)
	}

	if exit := Main(context.Background(), []string{"other", "kubectl", "version"}, p); exit != ExitError || !strings.Contains(bad.String(), "no cluster") {
		t.Errorf("a cluster that is not there: %d, %s", exit, bad.String())
	}

	// parley itself is told to stop, as when its terminal closes: the command ends
	// too, and nothing stays.
	t.Setenv("TMPDIR", t.TempDir())
	for _, sig := range []os.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		started := filepath.Join(bin, "started")
		_ = os.Remove(started)
		write("kubectl", `: > "`+started+`"; exec sleep 20`)
		go func() {
			for range 500 {
				if _, err := os.Stat(started); err == nil {
					break
				}

				time.Sleep(10 * time.Millisecond)
			}

			self, _ := os.FindProcess(os.Getpid())
			_ = self.Signal(sig)
		}()

		begin := time.Now()
		if exit := Main(context.Background(), []string{"dev", "kubectl", "version"}, p); exit != 1 || time.Since(begin) > 15*time.Second {
			t.Errorf("%v: exit %d after %v", sig, exit, time.Since(begin))
		}

		if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "parley-kind-*")); len(left) > 0 {
			t.Errorf("%v: the kubeconfig stays in %v", sig, left)
		}
	}

	write("kubectl", "kill -TERM $$\n")
	if exit := Main(context.Background(), []string{"dev", "kubectl", "version"}, p); exit != 1 {
		t.Errorf("ended by a signal: exit %d", exit)
	}

	if exit := p.Run([]string{filepath.Join(bin, "none")}, nil); exit != 127 {
		t.Errorf("no program: exit %d", exit)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := askKind(ctx, "dev"); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("kind that does not answer: %v", err)
	}
}

// Each flag that works with every kubectl command (ConfigFlags in cli-runtime,
// and cmd.go in kubectl) is refused, or runs for the reason that stands here.
func TestEveryGlobalFlagOfKubectl(t *testing.T) {
	allowed := map[string]string{
		"--as": "a user inside the cluster", "--as-uid": "a user inside the cluster", "--as-group": "a user inside the cluster",
		"--as-user-extra": "a user inside the cluster", "--namespace": "a place inside the cluster",
		"--request-timeout": "how long to wait", "--cache-dir": "where answers are kept", "--disable-compression": "the form of the answers",
		"--warnings-as-errors": "the exit code", "--profile": "a measurement of kubectl", "--profile-output": "the file of the measurement",
		"--match-server-version": "a check of the version",
	}

	for _, flag := range strings.Fields(`--cluster --user --context --namespace --server --tls-server-name --insecure-skip-tls-verify
		--client-certificate --client-key --certificate-authority --token --as --as-uid --as-group --as-user-extra --username
		--password --request-timeout --cache-dir --disable-compression --proxy-url --kubeconfig --kuberc --warnings-as-errors
		--profile --profile-output --match-server-version`) {
		refused := checkArgs("kubectl", []string{"get", "pods", flag + "=x"}) != ""
		if _, ok := allowed[flag]; ok == refused {
			t.Errorf("%s: refused %v, and on the list of what may run %v", flag, refused, ok)
		}
	}
}

// A command that is new on a list is a decision, so it changes this test too.
func TestTheListsOfCommands(t *testing.T) {
	for _, c := range []struct {
		name string
		got  map[string]bool
		want string
	}{
		{"kubectl", kubectlSafe, `annotate api-resources api-versions apply attach auth autoscale certificate cluster-info config cordon cp create
			debug delete describe diff drain events exec explain expose get label logs patch port-forward replace rollout run scale set taint
			top uncordon version wait`},
		{"kubectl config", configSafe, "current-context get-clusters get-contexts view"},
		{"kubectl create", createSafe, `clusterrole clusterrolebinding cj cm configmap cronjob deploy deployment ing ingress job namespace ns pc pdb
			poddisruptionbudget priorityclass quota resourcequota role rolebinding sa secret service serviceaccount svc token`},
		{"helm", helmSafe, "dep dependency get history install lint list ls pull repo rollback show status template test uninstall upgrade version"},
		{"switches", switches, "--attach --command --privileged --quiet --rm --stdin --tty -i -it -q -t -ti"},
	} {
		if want := list(words(c.want)); list(c.got) != want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, list(c.got), want)
		}
	}
}

// The context follows the name of the cluster.
func TestAnotherClustersName(t *testing.T) {
	w := &world{text: strings.ReplaceAll(kindFile, "kind-dev", "kind-alethic-2")}
	if exit := w.run("alethic-2", "kubectl", "get", "ns"); exit != 7 || w.argv[2] != "--context=kind-alethic-2" {
		t.Errorf("exit %d, ran %q: %s", exit, w.argv, w.bad.String())
	}
}

// These cannot come out of a file that parseKindConfig takes, apart from the
// path: two rules, so that one can fail.
func TestLoopback(t *testing.T) {
	for server, ok := range map[string]bool{
		"https://127.0.0.1:1": true, "https://localhost:1/": true, "https://127.0.0.1:1/x": false, "https://127.0.0.1:1?x": false,
		"https://a@127.0.0.1:1": false, "https://127.0.0.1:1@prod.example": false, "https://127.0.0.1:1@prod.example:2": false, "https://localhost.:1": false,
	} {
		if err := loopback(server); (err == nil) != ok {
			t.Errorf("%s: %v", server, err)
		}
	}
}
