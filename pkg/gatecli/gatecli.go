// Package gatecli is `parley gate check` and `parley gate run`: the approval
// gate (pkg/gate) on the command line, and its reply to each agent CLI's
// pre-command hook. cmd/parley gives it the real ports; the eval's fake
// parley (internal/gateeval) gives it a fixture, so both run this code.
//
//	parley gate check -- '<command line>'   one JSON line; exit 0 allow, 1 deny, 2 error
//	parley gate check --hook claude         the same check on a PreToolUse JSON on stdin
//	parley gate run -- <program> [args...]  check, then run the command (for a CLI with no hook)
//
// A command that is not gated is answered before the ports are asked for
// anything: no profile, no key, no network.
package gatecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/gate"
)

const Usage = "usage: parley gate check [--hook claude|codex|cursor|grok] [-- '<command line>'] | parley gate run -- <program> [args...]\n\nThe gate is a guard against mistakes, not a security boundary: it does not see what a script does. Only rules on GitHub can stop a merge."

// gateHosts are the agent CLIs whose hook reply parley knows. Each one
// blocks a tool call on exit 2 with the reason on stderr (verified in the
// CLIs: Claude Code's hooks, Codex's pre-tool-use schema, Cursor's and
// Grok's hook runners), so the reply on stdout is only the polite form.
var gateHosts = map[string]bool{"claude": true, "codex": true, "cursor": true, "grok": true}

// gateDeadline is how long a check may take. The hooks give the gate 30
// seconds; a hook that times out lets the command run on most CLIs, so the
// gate denies by itself first.
const gateDeadline = 20 * time.Second

// IO is what one run of the gate reads and writes, and its ports.
type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Deps           func(session string) gate.Deps // the ports, for the session that checks
	Now            func() time.Time
	Getwd          func() (string, error)
	Session        func() string // the session a host or PARLEY_SESSION names; "" for none
	Derived        func() string // the session derived from the process, when nothing names one
	Run            func(argv []string, env []string) int
	// Gates answers which gates are on now. nil: each one, with no context
	// allowed.
	Gates func() gate.Gates
}

// Main runs `parley gate ...` (args after "gate") and answers the exit code.
func Main(args []string, g IO) int {
	if len(args) == 0 {
		fmt.Fprintln(g.Stderr, Usage)
		return gate.ExitError
	}

	switch args[0] {
	case "check":
		return gateCheck(args[1:], g)
	case "run":
		return gateRun(args[1:], g)
	}

	fmt.Fprintln(g.Stderr, Usage)
	return gate.ExitError
}

func gateCheck(args []string, g IO) int {
	host := ""
	for len(args) > 0 && args[0] != "--" {
		value, ok := strings.CutPrefix(args[0], "--hook=")
		switch {
		case ok:
			host, args = value, args[1:]
		case args[0] == "--hook" && len(args) > 1:
			host, args = args[1], args[2:]
		default:
			fmt.Fprintln(g.Stderr, Usage)
			return gate.ExitError
		}
	}

	if host != "" && !gateHosts[host] {
		fmt.Fprintln(g.Stderr, "parley gate: --hook is claude, codex, cursor or grok")
		return gate.ExitError
	}

	if len(args) > 0 {
		args = args[1:] // the "--"
	}

	if host != "" {
		return gateHook(host, g)
	}

	if len(args) == 0 {
		fmt.Fprintln(g.Stderr, Usage)
		return gate.ExitError
	}

	dir, _ := g.Getwd()
	return printResult(g.Stdout, checkLine(g, gate.Request{Line: strings.Join(args, " "), Dir: dir, InDir: true, Session: sessionOf(g, "")}))
}

// sessionOf is the session of the check: the one a host or PARLEY_SESSION
// names (as `parley post` stamps it), else the hook's own.
func sessionOf(g IO, hookSession string) string {
	if s := g.Session(); s != "" {
		return s
	}

	if hookSession != "" {
		return hookSession
	}

	return g.Derived()
}

func checkLine(g IO, req gate.Request) gate.Result {
	ctx, cancel := context.WithTimeout(context.Background(), gateDeadline)
	defer cancel()
	req.Now = g.Now()
	req.Gates = gatesOf(g)
	return gate.Check(ctx, req, g.Deps(req.Session))
}

func gatesOf(g IO) gate.Gates {
	if g.Gates == nil {
		return gate.Gates{}
	}

	return g.Gates()
}

func printResult(w io.Writer, r gate.Result) int {
	writeJSONLine(w, r)
	return r.Exit
}

// writeJSONLine writes one line of JSON, with < > & as they are: a person
// reads the reason.
func writeJSONLine(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// hookInput is the part of a pre-tool hook's stdin that the gate reads. The
// CLIs name the fields in two styles; both are read.
type hookInput struct {
	SessionID      string          `json:"session_id"`
	SessionIDCamel string          `json:"sessionId"`
	ConversationID string          `json:"conversation_id"`
	Cwd            string          `json:"cwd"`
	ToolInput      json.RawMessage `json:"tool_input"`
	ToolInputCamel json.RawMessage `json:"toolInput"`

	// What tells the CLIs and their modes apart (ask.go).
	HookEventName       string `json:"hook_event_name"`
	HookEventNameCamel  string `json:"hookEventName"`
	PermissionMode      string `json:"permission_mode"`
	PermissionModeCamel string `json:"permissionMode"`
	PromptID            string `json:"prompt_id"`      // Claude Code
	TurnID              string `json:"turn_id"`        // Codex
	CursorVersion       string `json:"cursor_version"` // Cursor
}

// gateHook reads a hook's JSON and answers in the host's form. A tool call
// with no command (a file edit, a search) is not a shell command: allow.
func gateHook(host string, g IO) int {
	raw, err := io.ReadAll(io.LimitReader(g.Stdin, 4<<20))
	var in hookInput
	if err == nil {
		err = json.Unmarshal(raw, &in)
	}

	if err != nil && gatesOf(g).AllOff() {
		return hookReply(host, g, gate.Result{Allow: true, Exit: gate.ExitAllow})
	}

	if err != nil {
		return hookReply(host, g, gate.Result{Reason: "parley gate cannot read the hook input", Exit: gate.ExitError})
	}

	line, ok := commandOf(in)
	if !ok {
		return hookReply(host, g, gate.Result{Allow: true, Exit: gate.ExitAllow})
	}

	session := firstNonEmpty(in.SessionID, in.SessionIDCamel, in.ConversationID)
	dir := in.Cwd
	if dir == "" {
		dir, _ = g.Getwd()
	}

	return hookReply(host, g, checkLine(g, gate.Request{Line: line, Dir: dir, InDir: in.inDir(host), Session: sessionOf(g, session), CanAsk: in.canAsk(host)}))
}

// commandOf is the shell command of a tool call: tool_input.command as text,
// or as a list of words (Codex can send the argv).
func commandOf(in hookInput) (string, bool) {
	input := in.ToolInput
	if len(input) == 0 {
		input = in.ToolInputCamel
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(input, &fields) != nil {
		return "", false
	}

	raw, ok := fields["command"]
	if !ok {
		return "", false
	}

	var line string
	if json.Unmarshal(raw, &line) == nil {
		return line, true
	}

	var argv []string
	if json.Unmarshal(raw, &argv) == nil {
		return ShellJoin(argv), true
	}

	// A command the gate cannot read is still a command: check a line that
	// cannot be read, so it is denied.
	return "'", true
}

// hookReply writes the host's reply. A deny is exit 2 with the reason on
// stderr, which each of the four CLIs reads as a block; stdout carries the
// same decision in the host's JSON. An allow writes no decision, so the
// CLI's own permission rules still apply. An ask is exit 0 with the question:
// only Claude Code and Grok get one (ask.go), and both read this form.
func hookReply(host string, g IO, r gate.Result) int {
	if r.Allow {
		if host == "cursor" {
			fmt.Fprintln(g.Stdout, "{}")
		}

		return 0
	}

	if r.Ask {
		writeJSONLine(g.Stdout, map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "permissionDecision": "ask", "permissionDecisionReason": "parley gate asks you: " + r.Reason,
		}})
		return 0
	}

	reason := "parley gate: " + r.Reason
	var reply any = map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}}
	if host == "cursor" {
		reply = map[string]any{"permission": "deny", "user_message": reason, "agent_message": reason}
	}

	writeJSONLine(g.Stdout, reply)
	fmt.Fprintln(g.Stderr, reason)
	return 2
}

// gateRun checks a command and runs it. It is the gate for a CLI that has no
// pre-command hook. The approval can stand in front of the program
// (PARLEY_APPROVAL=... gh pr merge ...) or in parley's own environment.
func gateRun(args []string, g IO) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}

	if len(args) == 0 {
		fmt.Fprintln(g.Stderr, Usage)
		return gate.ExitError
	}

	env, argv := splitAssignments(args)
	line := ShellJoin(args)
	if _, named := assignmentNamed(env, gate.EnvApproval); !named {
		if prefix := envPrefix(); prefix != "" {
			line = prefix + " " + line
		}
	}

	dir, _ := g.Getwd()
	r := checkLine(g, gate.Request{Line: line, Dir: dir, InDir: true, Session: sessionOf(g, "")})
	if !r.Allow {
		printResult(g.Stderr, r)
		return r.Exit
	}

	if len(argv) == 0 {
		return 0
	}

	return g.Run(argv, append(os.Environ(), env...))
}

// splitAssignments takes the leading NAME=value words off argv.
func splitAssignments(args []string) (env, argv []string) {
	for i, a := range args {
		name, _, ok := strings.Cut(a, "=")
		if !ok || !validName(name) {
			return args[:i], args[i:]
		}
	}

	return args, nil
}

func validName(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}

	for _, r := range s {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}

	return true
}

func assignmentNamed(env []string, name string) (string, bool) {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v, true
		}
	}

	return "", false
}

// envPrefix is the approval of parley's own environment as an env prefix.
func envPrefix() string {
	approval, channel := os.Getenv(gate.EnvApproval), os.Getenv(gate.EnvChannel)
	if approval == "" || channel == "" {
		return ""
	}

	return ShellJoin([]string{gate.EnvApproval + "=" + approval, gate.EnvChannel + "=" + channel})
}

// ShellJoin quotes each word for sh, so the gate reads argv as it runs.
func ShellJoin(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = shellQuote(a)
	}

	return strings.Join(out, " ")
}

func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./:=@,+%") == "" {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

// RunProgram runs argv with the terminal of parley, and answers its exit.
func RunProgram(argv, env []string) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode()
	case err != nil:
		fmt.Fprintln(os.Stderr, "parley gate run:", err)
		return 127
	}

	return 0
}
