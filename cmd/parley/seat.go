package main

import (
	"bytes"
	"fmt"
	"os"
	"time"

	"github.com/quantumwake/parley/pkg/gatecli"
	bgseat "github.com/quantumwake/parley/pkg/seat"
)

// seatCheckDeadline is how long the check of one tool call may take. A harness
// gives its hook 60 seconds, and then lets the call happen.
const seatCheckDeadline = 40 * time.Second

func seatPart(part string, args []string) int {
	if part == bgseat.GuardCommand {
		return bgseat.GuardMain(args)
	}

	time.AfterFunc(seatCheckDeadline, func() {
		fmt.Fprintln(os.Stderr, "parley refuses this: the check took too long")
		os.Exit(2)
	})
	return bgseat.CheckMain(args, os.Stdin, os.Stderr, func(input []byte) int {
		g := realGateIO()
		g.Stdin = bytes.NewReader(input)
		// The features of a folder are the project's to set. An agent with
		// nobody there has the whole gate.
		g.GitHubGate = nil
		return gatecli.Main([]string{"check", "--hook", "claude"}, g)
	})
}
