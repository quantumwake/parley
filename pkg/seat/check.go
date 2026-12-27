package seat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The words after `parley` for the parts that run in processes of their own.
const (
	GuardCommand = "seat-guard" // holds a harness, and ends it with parley
	CheckCommand = "seat-check" // a harness's hook before each tool call
)

// allowed is for the agent. Without it, a harness that was refused a command
// also stops to write the files that it may write.
const allowed = " This says nothing about other calls: you may read and write files in your folder with your file tools, except settings, and run each command that the user permitted."

const (
	permitFile = "permit.json"
	readyFile  = "ready"
	// refusedFile has a line for each refused tool of this turn: Claude Code
	// does not say each refusal of a hook.
	refusedFile = "refused"
)

// CheckMain is `parley seat-check <state dir> [ready]`, a hook of the harness.
// With "ready" it notes that hooks run. Else it reads a tool call and exits 2,
// with the reason on stderr, when the call may not happen. gate is parley's
// approval gate, for a command that the permit has.
func CheckMain(args []string, stdin io.Reader, stderr io.Writer, gate func(input []byte) int) int {
	const refuse = 2
	if len(args) == 2 && args[1] == "ready" {
		if err := os.WriteFile(filepath.Join(args[0], readyFile), nil, 0o600); err != nil {
			fmt.Fprintln(stderr, "parley:", err)
			return refuse
		}

		return 0
	}

	why, input := "", []byte(nil)
	permit, err := Permit{}, errors.New("want the state directory")
	if len(args) == 1 {
		permit, err = loadPermit(args[0])
	}

	if err == nil {
		input, err = io.ReadAll(stdin)
	}

	var call struct {
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
		CWD   string          `json:"cwd"`
	}
	if err == nil {
		err = json.Unmarshal(input, &call)
	}

	if err != nil {
		why = "parley cannot check it: " + err.Error()
	} else {
		permit.cwd = call.CWD
		why = permit.Refuses(call.Tool, call.Input)
	}

	if why != "" {
		fmt.Fprintf(stderr, "parley refuses this one call: %s. No person is here to allow it.%s\n", why, allowed)
		noteRefused(args, call.Tool)
		return refuse
	}

	if call.Tool == commandTool {
		code := gate(input)
		if code != 0 {
			noteRefused(args, call.Tool)
		}

		return code
	}

	return 0
}

// noteRefused is for the channel. The refusal holds without it.
func noteRefused(args []string, tool string) {
	if len(args) == 0 {
		return
	}

	f, err := os.OpenFile(filepath.Join(args[0], refusedFile), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}

	_, _ = fmt.Fprintf(f, "%q\n", tool)
	_ = f.Close()
}

// takeRefused gives the tools that were refused since the last call.
func takeRefused(state string) []string {
	file := filepath.Join(state, refusedFile)
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}

	_ = os.Remove(file)
	var tools []string
	for _, l := range strings.Split(string(b), "\n") {
		if tool, err := strconv.Unquote(l); err == nil && !slices.Contains(tools, tool) {
			tools = append(tools, tool)
		}
	}

	return tools
}

func loadPermit(state string) (Permit, error) {
	var p Permit
	b, err := os.ReadFile(filepath.Join(state, permitFile))
	if err != nil {
		return p, err
	}

	if err := json.Unmarshal(b, &p); err != nil {
		return p, err
	}

	if !filepath.IsAbs(p.Dir) {
		return p, errors.New("the permit names no folder")
	}

	return p, nil
}
