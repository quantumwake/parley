package seat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Claude drives Claude Code: `claude -p` with a JSON stream each way.
//
// It starts in restricted mode. The user's settings and those of the project
// do not count, so neither can permit more, and the agent cannot widen its own
// by writing them. The project's CLAUDE.md counts as ever. parley's hook checks
// each tool call (Permit).
type Claude struct {
	Bin string // "" is `claude` on PATH
}

// hookWait is how long a harness may take to run its first hook. Tests shorten
// it.
var hookWait = 30 * time.Second

func (Claude) Name() string { return "claude-code" }

// CheckGate asks parley's hook about a call that it must refuse. That Claude
// Code runs the hook is seen at each start.
func (d Claude) CheckGate(ctx context.Context, spec Spec) error {
	lock, err := lockState(ctx, spec.State)
	if err != nil {
		return err
	}

	defer func() { _ = lock.Close() }()
	if err := d.prepare(spec); err != nil {
		return err
	}

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", checkHook(spec, ""))
	cmd.Stdin = strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"parley gate probe"}}`)
	cmd.Env, cmd.Dir = spec.Env, spec.Dir
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 2 {
		return fmt.Errorf("%w: its hook does not refuse a command (%v)", ErrNoGate, err)
	}

	return nil
}

func (d Claude) Start(ctx context.Context, spec Spec) (Run, error) {
	return d.run(ctx, spec, "--session-id")
}

func (d Claude) Resume(ctx context.Context, spec Spec) (Run, error) {
	return d.run(ctx, spec, "--resume")
}

func (d Claude) run(ctx context.Context, spec Spec, flag string) (Run, error) {
	if spec.SessionID == "" {
		return nil, errors.New("seat: Claude Code needs a session id")
	}

	lock, err := lockState(ctx, spec.State)
	if err != nil {
		return nil, err
	}

	// The guard holds it from here on, also when parley is gone.
	defer func() { _ = lock.Close() }()
	if err := d.prepare(spec); err != nil {
		return nil, err
	}

	takeRefused(spec.State) // of a turn that parley did not see the end of
	r := &claudeRun{id: spec.SessionID, state: spec.State}
	p, err := startProcess(spec, d.argv(spec, flag), lock, r.onLine)
	if err != nil {
		return nil, err
	}

	r.process = p
	if err := r.hooksRun(ctx, spec); err != nil {
		_ = p.Stop()
		return nil, err
	}

	return r, nil
}

// hooksRun waits for the note of the first hook. With no hooks nothing would
// check a tool, so the agent does not get a prompt.
func (r *claudeRun) hooksRun(ctx context.Context, spec Spec) error {
	late := time.After(hookWait)
	for {
		if _, err := os.Stat(filepath.Join(spec.State, readyFile)); err == nil {
			return nil
		}

		select {
		case <-r.done:
			return r.ended()
		case <-ctx.Done():
			return ctx.Err()
		case <-late:
			return fmt.Errorf("%w: Claude Code ran no hook in %s", ErrNoGate, hookWait)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// prepare writes the permit and the settings, and forgets the last start.
func (d Claude) prepare(spec Spec) error {
	for _, p := range []string{spec.Dir, spec.State, spec.Parley} {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("seat: %q is not an absolute path", p)
		}
	}

	if err := os.MkdirAll(spec.State, 0o700); err != nil {
		return err
	}

	dir, err := filepath.EvalSymlinks(spec.Dir)
	if err != nil {
		return err
	}

	state, err := filepath.EvalSymlinks(spec.State)
	if err != nil {
		return err
	}

	parley, err := filepath.EvalSymlinks(spec.Parley)
	if err != nil {
		return err
	}

	// As they are written too: the agent could change a link on the way.
	within := func(real, written string) bool {
		for _, root := range []string{dir, spec.Dir} {
			for _, path := range []string{real, written} {
				if _, in := below(filepath.Clean(root), filepath.Clean(path)); in {
					return true
				}
			}
		}

		return false
	}
	if within(state, spec.State) {
		return errors.New("seat: the agent could write its own permit: its state is in its folder")
	}

	if within(parley, spec.Parley) {
		return errors.New("seat: the agent could write the parley that checks it: it is in its folder")
	}

	if slices.Contains(strings.Split(dir, string(filepath.Separator)), ".git") {
		return errors.New("seat: the folder of the agent is in .git")
	}

	// A folder that was there keeps its mode, and others could write the permit.
	if err := os.Chmod(spec.State, 0o700); err != nil {
		return err
	}

	if err := os.Remove(filepath.Join(spec.State, readyFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	hook := func(command string) []any {
		return []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": command, "timeout": 60}}}}
	}
	// Restricted mode leaves out parley's plugin, which records a session.
	hooks := map[string][]any{}
	for _, event := range recorded {
		hooks[event] = hook(shellQuote(spec.Parley) + " hook --record-only")
	}

	hooks["SessionStart"] = append(hooks["SessionStart"], hook(checkHook(spec, "ready"))...)
	hooks["PreToolUse"] = append(hooks["PreToolUse"], hook(checkHook(spec, ""))...)
	for name, v := range map[string]any{
		permitFile:   Permit{Dir: spec.Dir, Commands: spec.Commands},
		settingsFile: map[string]any{"hooks": hooks},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}

		if err := os.WriteFile(filepath.Join(spec.State, name), b, 0o600); err != nil {
			return err
		}
	}

	return nil
}

const settingsFile = "claude.json"

// recorded are the hooks that parley records a session by, as in its plugin.
var recorded = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "SessionEnd"}

// checkHook is the command of a hook. Claude Code takes only the exit 2 for a
// no, so each other failure of the hook is made one.
func checkHook(spec Spec, more string) string {
	return shellQuote(spec.Parley) + " " + CheckCommand + " " + shellQuote(spec.State) + " " + more + " || exit 2"
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (d Claude) argv(spec Spec, flag string) []string {
	bin := d.Bin
	if bin == "" {
		bin = "claude"
	}

	var tools []string
	for _, set := range []map[string]string{readTools, writeTools} {
		for tool := range set {
			tools = append(tools, tool)
		}
	}

	slices.Sort(tools)
	argv := []string{bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--restricted", "--strict-mcp-config", "--settings", filepath.Join(spec.State, settingsFile),
		"--permission-mode", "acceptEdits", "--permission-prompts", "none", flag, spec.SessionID}
	if spec.Model != "" {
		argv = append(argv, "--model", spec.Model)
	}

	if spec.Brief != "" {
		argv = append(argv, "--append-system-prompt", spec.Brief)
	}

	if len(spec.Commands) > 0 {
		// Claude Code allows the tool, and the hook the command: a rule here
		// for one command also lets a line that only starts with it pass.
		tools = append(tools, commandTool)
		argv = append(argv, "--allowedTools", commandTool)
	}

	return append(argv, "--tools", strings.Join(tools, ","))
}

type claudeRun struct {
	*process
	id       string
	state    string
	turns    turns
	requests atomic.Int64
}

func (r *claudeRun) SessionID() string { return r.id }

func (r *claudeRun) Prompt(ctx context.Context, text string) (Turn, error) {
	end, err := r.turns.begin()
	if err != nil {
		return Turn{}, err
	}

	message := map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}
	if err := r.send(map[string]any{"type": "user", "message": message}); err != nil {
		r.turns.finish(Turn{})
		return Turn{}, err
	}

	return r.await(ctx, end, func() error {
		id := "parley-" + strconv.FormatInt(r.requests.Add(1), 10)
		return r.send(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "interrupt"}})
	})
}

func (r *claudeRun) onLine(line []byte) {
	var m struct {
		Type    string   `json:"type"`
		Subtype string   `json:"subtype"`
		IsError bool     `json:"is_error"`
		Result  string   `json:"result"`
		Errors  []string `json:"errors"`
		Denied  []struct {
			Tool string `json:"tool_name"`
		} `json:"permission_denials"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "result" {
		return
	}

	turn := Turn{Text: m.Result}
	if m.IsError || m.Subtype != "success" {
		turn = Turn{Failure: m.Subtype}
		switch {
		case m.Result != "":
			turn.Failure = m.Result
		case len(m.Errors) > 0:
			turn.Failure = m.Errors[0]
		}
	}

	turn.Refused = takeRefused(r.state)
	for _, d := range m.Denied {
		if !slices.Contains(turn.Refused, d.Tool) {
			turn.Refused = append(turn.Refused, d.Tool)
		}
	}

	r.turns.finish(turn)
}
