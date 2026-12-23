package main

// gate.go wires `parley gate` (pkg/gatecli) to the real ports. It runs
// before the global flags are read (main.go): a gated command line can hold
// "--profile" or "--help" of its own.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/gatecli"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
)

func realGateIO() gatecli.IO {
	return gatecli.IO{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Deps: realGateDeps, Now: time.Now, Getwd: os.Getwd,
		Session: plugin.HostSessionFromEnv, Derived: plugin.SessionFromEnv, Run: gatecli.RunProgram,
		GitHubGate: func() bool { return plugin.FeatureAt(plugin.EnvFromProcess(), "", plugin.GitHubGateFeature).On },
	}
}

// realGateDeps are the real ports. They open the profile only when the gate
// asks for an approval: a command that is not gated never gets here.
func realGateDeps(session string) gate.Deps {
	return gate.Deps{
		Approvals: lazyApprovals{session: session},
		Marker:    lazyMarker{},
		Recorder:  lazyApprovals{session: session},
		Repos:     gate.GitFiles{},
		GitHub:    gate.GHProgram{},
	}
}

// gateEnv is the env of the session that runs the gate, as `parley approve
// check` has it.
func gateEnv(session string) plugin.Env {
	netfence.Set(plugin.CurrentProfile().Policy())
	http.DefaultTransport = clientver.Wrap(netfence.Transport())
	env := plugin.EnvFromProcess()
	if session != "" {
		env.Session = session
	}

	return plugin.ActingEnv(env)
}

type lazyApprovals struct{ session string }

func (l lazyApprovals) Evidence(ctx context.Context, channel, qid string, needs gate.Kind) (gate.Evidence, error) {
	return plugin.GateApprovals{Env: gateEnv(l.session)}.Evidence(ctx, channel, qid, needs)
}

func (l lazyApprovals) RecordUse(ctx context.Context, channel, qid string, a gate.Action) error {
	return plugin.GateApprovals{Env: gateEnv(l.session)}.RecordUse(ctx, channel, qid, a)
}

type lazyMarker struct{}

func (lazyMarker) Use(qid string) (bool, error) {
	dir := plugin.EnvFromProcess().DataDir
	if dir == "" {
		return false, errors.New("parley has no data directory")
	}

	return gate.FileMarker{Dir: filepath.Join(dir, "approvals-used"), Now: time.Now}.Use(qid)
}
