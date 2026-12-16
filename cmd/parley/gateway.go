package main

// gateway.go is `parley gateway`: the Slack gateway member that parley
// trusts to vouch for the rights of people in Slack (pkg/plugin/slackgateway.go).
//
//   - parley gateway            says which member is pinned;
//   - parley gateway confirm    a person accepts a new gateway name that the
//     directory gave. An agent session is refused.
//
// `parley join` and `parley arm` pin the gateway when none is pinned yet.
// A hook never asks the directory.

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/quantumwake/parley/pkg/plugin"
)

func cmdGateway(args []string, env plugin.Env, w io.Writer) error {
	if len(args) == 0 || args[0] == "status" {
		fmt.Fprintln(w, plugin.GatewayStatus(env))
		return nil
	}

	if args[0] != "confirm" || len(args) > 1 {
		return fmt.Errorf("usage: parley gateway [status | confirm]")
	}

	name, err := plugin.ConfirmGateway(env)
	if err != nil {
		return err
	}

	if name == "" {
		fmt.Fprintln(w, "the Slack gateway pin was cleared; parley join pins the gateway that the directory names")
		return nil
	}

	fmt.Fprintf(w, "the Slack gateway is now %s\n", name)
	return nil
}

// pinGatewayQuiet pins the Slack gateway, as `parley join` and `parley arm`
// do. It never fails the command: a directory that does not answer, or a
// profile with no seat, is left alone. It speaks only when a person must
// look: two members with the gateway's name, or a name that changed.
func pinGatewayQuiet(ctx context.Context, env plugin.Env) {
	res, name, err := plugin.PinGateway(ctx, env, nil)
	if err != nil {
		return
	}

	switch res {
	case plugin.PinAmbiguous, plugin.PinChanged, plugin.PinTrouble:
		fmt.Fprintf(os.Stderr, "parley: Slack gateway: %s", res)
		if name != "" {
			fmt.Fprintf(os.Stderr, " (%s)", name)
		}

		fmt.Fprintln(os.Stderr)
	}
}
