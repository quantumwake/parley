package main

// approve.go is `parley approve check`: whether an approval from Slack is
// true (pkg/plugin/approve.go). It answers by its exit code, and only 0 is a
// yes. It writes one line, and nothing to the channel.

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/quantumwake/parley/pkg/plugin"
)

const approveUsage = "usage: parley approve check <question id> --channel <name> [--needs merge|release|delete]"

// cmdApprove answers the exit code. Only a true answer gives 0, and only
// plugin.CheckApproval can say so. A usage error, help, an unknown flag and
// every error are not 0: a caller that forgets the error is safe too. An error
// is a channel that cannot be read (the caller maps it to exit 3 or 4, as
// for the other commands).
func cmdApprove(ctx context.Context, args []string, env plugin.Env, w io.Writer) (int, error) {
	if len(args) == 0 || args[0] != "check" {
		fmt.Fprintln(w, "no proof, do not act: "+approveUsage)
		return plugin.ApproveNoProof, nil
	}

	if ctx.Err() != nil {
		return plugin.ApproveNoProof, ctx.Err()
	}

	fs := flag.NewFlagSet("approve check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	channel := fs.String("channel", "", "the channel that holds the question")
	needs := fs.String("needs", "", "merge | release | delete")

	// The question id comes first or last; flags may stand on either side.
	var positional []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			fmt.Fprintln(w, "no proof, do not act: "+approveUsage)
			return plugin.ApproveNoProof, nil
		}

		if fs.NArg() == 0 {
			break
		}

		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}

	if len(positional) != 1 || *channel == "" {
		fmt.Fprintln(w, "no proof, do not act: "+approveUsage)
		return plugin.ApproveNoProof, nil
	}

	if *needs != "" && !plugin.ValidNeeds(*needs) {
		fmt.Fprintln(w, "no proof, do not act: --needs is merge, release or delete")
		return plugin.ApproveNoProof, nil
	}

	code, err := plugin.CheckApproval(ctx, env, *channel, positional[0], *needs, w)
	if err != nil {
		return plugin.ApproveNoProof, fmt.Errorf("approve check: %w", err)
	}

	return code, nil
}

// approveHelp says whether args ask for help while `approve` and `check` are
// among them. A help flag counts anywhere; the word "help" only before
// "approve" (a channel can be named help).
func approveHelp(args []string) bool {
	at, check := -1, false
	for i, a := range args {
		switch a {
		case "approve":
			if at < 0 {
				at = i
			}
		case "check":
			check = true
		}
	}

	if at < 0 || !check {
		return false
	}

	for i, a := range args {
		if a == "--" {
			return false
		}

		if isHelpFlag(a) || (a == "help" && i < at) {
			return true
		}
	}

	return false
}
