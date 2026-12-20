package kindrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
		Environ:    []string{"PATH=/bin", "KUBECONFIG=/prod", "KUBERC=/x", "KUBECTL_KUBERC=true", "HELM_KUBEAPISERVER=https://prod", "HELM_CACHE_HOME=/c"},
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
