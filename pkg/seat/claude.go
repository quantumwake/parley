package seat

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync/atomic"
)

// Claude drives Claude Code: `claude -p` with a JSON stream each way. It runs
// the plugin hooks as a terminal session does, so parley records it in the
// same way.
type Claude struct {
	Bin string // "" is `claude` on PATH
}

func (Claude) Name() string { return "claude-code" }

func (d Claude) Start(_ context.Context, spec Spec) (Run, error) {
	return d.run(spec, "--session-id")
}

func (d Claude) Resume(_ context.Context, spec Spec) (Run, error) {
	return d.run(spec, "--resume")
}

func (d Claude) run(spec Spec, flag string) (Run, error) {
	if spec.SessionID == "" {
		return nil, errors.New("seat: Claude Code needs a session id")
	}

	r := &claudeRun{id: spec.SessionID}
	p, err := startProcess(spec, d.argv(spec, flag), r.onLine)
	if err != nil {
		return nil, err
	}

	r.process = p
	return r, nil
}

func (d Claude) argv(spec Spec, flag string) []string {
	bin := d.Bin
	if bin == "" {
		bin = "claude"
	}

	argv := []string{bin, "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--permission-mode", "acceptEdits", "--permission-prompts", "none", flag, spec.SessionID}
	if spec.Model != "" {
		argv = append(argv, "--model", spec.Model)
	}

	return argv
}

type claudeRun struct {
	*process
	id       string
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

	r.turns.finish(turn)
}
