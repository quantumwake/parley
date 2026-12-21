// Package kindrun is `parley kind <cluster> kubectl|helm <args>`: kubectl and
// helm for an agent, on a local kind cluster and on no other.
//
// Problem: the default cluster of a machine can be production, so the approval
// gate refuses kubectl and helm. An agent still needs a local cluster to test.
//
// Decision: parley finds the cluster and runs the command. It asks kind for the
// cluster's kubeconfig by name, checks it, writes it to a file of its own, and
// starts kubectl or helm with that file. So no kubeconfig on the machine, no
// variable and no shell decides where the command goes.
//
// Rejected: to let the gate read `kubectl --kubeconfig <file>`. It would read
// the file and the line before the shell does, and both can change after that.
//
// It is a guard against mistakes, like the gate. A program that wants another
// cluster can run kubectl without parley, change the file while the command
// starts, or make a container that says it is kind.
//
// Layers: args.go (which words may follow) and config.go (is this what kind
// writes) are pure; this file is the use case; real.go has the adapters.
package kindrun

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const Usage = "usage: parley kind <cluster> kubectl|helm <args>\n\nIt runs kubectl or helm on a local kind cluster (kind get clusters shows their names), and on no other."

// The exits of a command that did not start.
const (
	ExitRefused = 1
	ExitError   = 2
)

// kindDeadline is how long kind may take to answer.
const kindDeadline = 30 * time.Second

// Ports are what Main needs from the machine.
type Ports struct {
	Stdout, Stderr io.Writer
	Environ        []string
	// Kubeconfig is `kind get kubeconfig --name <cluster>`.
	Kubeconfig func(ctx context.Context, cluster string) (string, error)
	// Run starts argv and answers its exit code.
	Run func(argv, env []string) int
}

// clusterName is what kind accepts as a name.
var clusterName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)

// Main runs `parley kind ...` (args after "kind") and answers the exit code.
func Main(ctx context.Context, args []string, p Ports) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(p.Stdout, Usage)
		return 0
	}

	refuse := func(exit int, why string) int {
		fmt.Fprintln(p.Stderr, "parley kind: "+why)
		return exit
	}

	if len(args) < 2 || (args[1] != "kubectl" && args[1] != "helm") {
		return refuse(ExitError, Usage)
	}

	name, prog, rest := args[0], args[1], args[2:]
	if !clusterName.MatchString(name) {
		return refuse(ExitError, "that is not the name of a kind cluster (kind get clusters)")
	}

	if why := checkArgs(prog, rest); why != "" {
		return refuse(ExitRefused, why)
	}

	ctx, cancel := context.WithTimeout(ctx, kindDeadline)
	defer cancel()
	text, err := p.Kubeconfig(ctx, name)
	if err != nil {
		return refuse(ExitError, fmt.Sprintf("kind gives no kubeconfig for the cluster %s: %v", name, err))
	}

	if err := checkConfig(text, name); err != nil {
		return refuse(ExitRefused, err.Error())
	}

	dir, err := os.MkdirTemp("", "parley-kind-") // only this user can open it
	if err != nil {
		return refuse(ExitError, err.Error())
	}
	defer os.RemoveAll(dir)

	file := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		return refuse(ExitError, err.Error())
	}

	contextFlag := "--context="
	if prog == "helm" {
		contextFlag = "--kube-context="
	}

	argv := append([]string{prog, "--kubeconfig=" + file, contextFlag + "kind-" + name}, rest...)
	return p.Run(argv, cleanEnv(p.Environ))
}

// dropped are the variables that change the cluster, add flags to kubectl, or name
// a program that kubectl or helm starts. Such a program has none of the flags
// that parley set, so it would work on the machine's own default cluster.
var dropped = words(`KUBECONFIG KUBERC KUBECTL_KUBERC KUBE_EDITOR EDITOR VISUAL KUBECTL_EXTERNAL_DIFF HELM_PLUGINS`)

// cleanEnv is the environment without them.
func cleanEnv(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if dropped[name] || strings.HasPrefix(name, "HELM_KUBE") {
			continue
		}

		out = append(out, kv)
	}

	return append(out, "KUBERC=off", "KUBECTL_KUBERC=false")
}
