package main

import (
	"bytes"
	"encoding/json"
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
	return bgseat.CheckMain(args, os.Stdin, os.Stderr, func(input []byte) int { return seatGate(input, realGateIO()) })
}

// seatGate asks parley's approval gate about a command of an agent that has
// nobody there. The gate can answer "ask", which ends with 0 like a yes. So it
// is not told of a person, and each word on its stdout is a no: it has none for
// a yes.
func seatGate(input []byte, g gatecli.IO) int {
	var call map[string]json.RawMessage
	if err := json.Unmarshal(input, &call); err != nil {
		return 2
	}

	alone := map[string]json.RawMessage{}
	for _, field := range []string{"tool_name", "tool_input", "hook_event_name", "session_id", "cwd"} {
		if v, ok := call[field]; ok {
			alone[field] = v
		}
	}

	b, err := json.Marshal(alone)
	if err != nil {
		return 2
	}

	var said bytes.Buffer
	g.Stdin, g.Stdout = bytes.NewReader(b), &said
	// The features of a folder are the project's to set. An agent with nobody
	// there has the whole gate.
	g.GitHubGate = nil
	if code := gatecli.Main([]string{"check", "--hook", "claude"}, g); code != 0 {
		return code
	}

	if said.Len() > 0 {
		fmt.Fprintln(g.Stderr, "parley refuses this: a person must allow it, and no person is here")
		return 2
	}

	return 0
}
