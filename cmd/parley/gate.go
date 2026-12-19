package main

// gate.go is `parley gate check` and `parley gate run`: the approval gate
// (pkg/gate) on the command line, and its reply to each agent CLI's
// pre-command hook.
//
//	parley gate check -- '<command line>'   one JSON line; exit 0 allow, 1 deny, 2 error
//	parley gate check --hook claude         the same check on a PreToolUse JSON on stdin
//	parley gate run -- <program> [args...]  check, then run the command (for a CLI with no hook)
//
// The command runs before the global flags are read (main.go): a gated
// command line can hold "--profile" or "--help" of its own. A command that is
// not gated is answered before parley reads a profile, a key or the network.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
)

const gateUsage = "usage: parley gate check [--hook claude|codex|cursor|grok] [-- '<command line>'] | parley gate run -- <program> [args...]"

// gateHosts are the agent CLIs whose hook reply parley knows. Each one
// blocks a tool call on exit 2 with the reason on stderr (verified in the
// CLIs: Claude Code's hooks, Codex's pre-tool-use schema, Cursor's and
// Grok's hook runners), so the reply on stdout is only the polite form.
var gateHosts = map[string]bool{"claude": true, "codex": true, "cursor": true, "grok": true}

// gateDeadline is how long a hook may take. The hooks give the gate 30
// seconds; a hook that times out lets the command run on most CLIs, so the
// gate denies by itself first.
const gateDeadline = 20 * time.Second

// gateIO is what one run of the gate reads and writes; tests replace the
// ports.
type gateIO struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	deps           func(session string) gate.Deps
	now            func() time.Time
	getwd          func() (string, error)
	session        func() string
	run            func(argv []string, env []string) int
}

func realGateIO() gateIO {
	return gateIO{
		stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr,
		deps: realGateDeps, now: time.Now, getwd: os.Getwd,
		session: plugin.HostSessionFromEnv, run: runProgram,
	}
}

// realGateDeps are the real ports. They open the profile only when the gate
// asks for an approval: a command that is not gated never gets here.
func realGateDeps(session string) gate.Deps {
	return gate.Deps{
		Approvals: lazyApprovals{session: session},
		Marker:    lazyMarker{},
		Repos:     gate.GitFiles{},
	}
}

// gateEnv is the env of the session that runs the gate, as `parley approve
// check` has it.
func gateEnv(session string) plugin.Env {
	netfence.Set(plugin.CurrentProfile().Policy())
	http.DefaultTransport = netfence.Transport()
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

type lazyMarker struct{}

func (lazyMarker) Use(qid string) (bool, error) {
	dir := plugin.EnvFromProcess().DataDir
	if dir == "" {
		return false, errors.New("parley has no data directory")
	}

	return gate.FileMarker{Dir: filepath.Join(dir, "approvals-used"), Now: time.Now}.Use(qid)
}

// cmdGate runs `parley gate ...` and answers the exit code.
func cmdGate(args []string, g gateIO) int {
	if len(args) == 0 {
		fmt.Fprintln(g.stderr, gateUsage)
		return gate.ExitError
	}

	switch args[0] {
	case "check":
		return gateCheck(args[1:], g)
	case "run":
		return gateRun(args[1:], g)
	}

	fmt.Fprintln(g.stderr, gateUsage)
	return gate.ExitError
}

func gateCheck(args []string, g gateIO) int {
	host := ""
	for len(args) > 0 && args[0] != "--" {
		value, ok := strings.CutPrefix(args[0], "--hook=")
		switch {
		case ok:
			host, args = value, args[1:]
		case args[0] == "--hook" && len(args) > 1:
			host, args = args[1], args[2:]
		default:
			fmt.Fprintln(g.stderr, gateUsage)
			return gate.ExitError
		}
	}

	if host != "" && !gateHosts[host] {
		fmt.Fprintln(g.stderr, "parley gate: --hook is claude, codex, cursor or grok")
		return gate.ExitError
	}

	if len(args) > 0 {
		args = args[1:] // the "--"
	}

	if host != "" {
		return gateHook(host, g)
	}

	if len(args) == 0 {
		fmt.Fprintln(g.stderr, gateUsage)
		return gate.ExitError
	}

	dir, _ := g.getwd()
	return printResult(g.stdout, checkLine(g, strings.Join(args, " "), dir, sessionOf(g, "")))
}

// sessionOf is the session of the check: the one a host or PARLEY_SESSION
// names (as `parley post` stamps it), else the hook's own.
func sessionOf(g gateIO, hookSession string) string {
	if s := g.session(); s != "" {
		return s
	}

	if hookSession != "" {
		return hookSession
	}

	return plugin.SessionFromEnv()
}

func checkLine(g gateIO, line, dir, session string) gate.Result {
	ctx, cancel := context.WithTimeout(context.Background(), gateDeadline)
	defer cancel()
	return gate.Check(ctx, gate.Request{Line: line, Dir: dir, Session: session, Now: g.now()}, g.deps(session))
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
}

// gateHook reads a hook's JSON and answers in the host's form. A tool call
// with no command (a file edit, a search) is not a shell command: allow.
func gateHook(host string, g gateIO) int {
	raw, err := io.ReadAll(io.LimitReader(g.stdin, 4<<20))
	var in hookInput
	if err == nil {
		err = json.Unmarshal(raw, &in)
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
		dir, _ = g.getwd()
	}

	return hookReply(host, g, checkLine(g, line, dir, sessionOf(g, session)))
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
		return shellJoin(argv), true
	}

	// A command the gate cannot read is still a command: check a line that
	// cannot be read, so it is denied.
	return "'", true
}

// hookReply writes the host's reply. A deny is exit 2 with the reason on
// stderr, which each of the four CLIs reads as a block; stdout carries the
// same decision in the host's JSON. An allow writes no decision, so the
// CLI's own permission rules still apply.
func hookReply(host string, g gateIO, r gate.Result) int {
	if r.Allow {
		if host == "cursor" {
			fmt.Fprintln(g.stdout, "{}")
		}

		return 0
	}

	reason := "parley gate: " + r.Reason
	var reply any = map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
	}}
	if host == "cursor" {
		reply = map[string]any{"permission": "deny", "user_message": reason, "agent_message": reason}
	}

	writeJSONLine(g.stdout, reply)
	fmt.Fprintln(g.stderr, reason)
	return 2
}

// gateRun checks a command and runs it. It is the gate for a CLI that has no
// pre-command hook. The approval can stand in front of the program
// (PARLEY_APPROVAL=... gh pr merge ...) or in parley's own environment.
func gateRun(args []string, g gateIO) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}

	if len(args) == 0 {
		fmt.Fprintln(g.stderr, gateUsage)
		return gate.ExitError
	}

	env, argv := splitAssignments(args)
	line := shellJoin(args)
	if _, named := assignmentNamed(env, gate.EnvApproval); !named {
		if prefix := envPrefix(); prefix != "" {
			line = prefix + " " + line
		}
	}

	dir, _ := g.getwd()
	r := checkLine(g, line, dir, sessionOf(g, ""))
	if !r.Allow {
		printResult(g.stderr, r)
		return r.Exit
	}

	if len(argv) == 0 {
		return 0
	}

	return g.run(argv, append(os.Environ(), env...))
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

	return shellJoin([]string{gate.EnvApproval + "=" + approval, gate.EnvChannel + "=" + channel})
}

// shellJoin quotes each word for sh, so the gate reads argv as it runs.
func shellJoin(argv []string) string {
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

// runProgram runs argv with the terminal of parley, and answers its exit.
func runProgram(argv, env []string) int {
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
