package seat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// acpVersion is the protocol version this client speaks.
const acpVersion = 1

// acpPermission is the harness's question whether a tool may run.
const acpPermission = "session/request_permission"

// ACP drives a harness that speaks the Agent Client Protocol on its standard
// input and output (https://agentclientprotocol.com): JSON-RPC 2.0, one
// message for each line.
type ACP struct {
	Harness string // the name, as parley's rows have it
	// Command starts the harness as an ACP agent that asks before it runs a
	// tool. ACP has no field for the model, so this gives Spec.Model too.
	Command func(Spec) ([]string, error)
}

// Grok is Grok Build. It may edit files in its folder, and asks for all else;
// answer says no. The permission mode is always given: the user's own settings
// can approve every tool, which is for a person who looks on.
//
// Known limit: a link in the folder that points out of it is followed.
func Grok() ACP { return ACP{Harness: "grok", Command: grokCommand} }

func grokCommand(spec Spec) ([]string, error) {
	// The rules are patterns, and nothing in one is taken literally.
	if strings.ContainsAny(spec.Dir, "*?[]{}()\\,") {
		return nil, fmt.Errorf("seat: grok's rules cannot name the directory %q; use one without *?[]{}()\\ and commas", spec.Dir)
	}

	argv := []string{"grok", "--permission-mode", "default"}
	for _, tool := range []string{"Edit", "Write"} {
		argv = append(argv,
			"--allow", tool+"("+spec.Dir+"/**)",
			// A hook or a setting there runs commands when a person uses git.
			"--deny", tool+"("+spec.Dir+"/.git/**)")
	}

	argv = append(argv, "agent", "--no-leader")
	if spec.Model != "" {
		argv = append(argv, "--model", spec.Model)
	}

	return append(argv, "stdio"), nil
}

func (d ACP) Name() string { return d.Harness }

func (d ACP) Start(ctx context.Context, spec Spec) (Run, error) {
	return d.open(ctx, spec, func(r *acpRun, _ acpCapabilities) error {
		var made struct {
			SessionID string `json:"sessionId"`
		}
		if err := r.call(ctx, "session/new", sessionParams(spec, ""), &made); err != nil {
			return err
		}

		if made.SessionID == "" {
			return errors.New("seat: the harness gave its session no id")
		}

		r.id = made.SessionID
		return nil
	})
}

func (d ACP) Resume(ctx context.Context, spec Spec) (Run, error) {
	if spec.SessionID == "" {
		return nil, errors.New("seat: a resume needs a session id")
	}

	return d.open(ctx, spec, func(r *acpRun, can acpCapabilities) error {
		r.id = spec.SessionID
		switch {
		case can.Session.Resume != nil:
			return r.call(ctx, "session/resume", sessionParams(spec, r.id), nil)
		case can.LoadSession: // sends the whole conversation again; nobody reads it
			return r.call(ctx, "session/load", sessionParams(spec, r.id), nil)
		}

		return ErrCannotResume
	})
}

func sessionParams(spec Spec, id string) map[string]any {
	params := map[string]any{"cwd": spec.Dir, "mcpServers": []any{}}
	if id != "" {
		params["sessionId"] = id
	}

	return params
}

type acpCapabilities struct {
	LoadSession bool `json:"loadSession"`
	Session     struct {
		Resume *struct{} `json:"resume"`
	} `json:"sessionCapabilities"`
}

// open starts the harness, agrees on the protocol, and opens the session.
func (d ACP) open(ctx context.Context, spec Spec, session func(*acpRun, acpCapabilities) error) (Run, error) {
	argv, err := d.Command(spec)
	if err != nil {
		return nil, err
	}

	r := &acpRun{calls: map[int64]func(acpMessage){}, ready: make(chan struct{})}
	p, err := startProcess(spec, argv, r.onLine)
	if err != nil {
		return nil, err
	}

	r.process = p
	close(r.ready)
	if err := r.handshake(ctx, d.Harness, session); err != nil {
		_ = p.Stop()
		return nil, err
	}

	return r, nil
}

func (r *acpRun) handshake(ctx context.Context, harness string, session func(*acpRun, acpCapabilities) error) error {
	var agreed struct {
		Version int             `json:"protocolVersion"`
		Can     acpCapabilities `json:"agentCapabilities"`
	}
	hello := map[string]any{
		"protocolVersion": acpVersion,
		// No file system and no terminal: the agent uses its own.
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": "parley", "version": "1"},
	}
	if err := r.call(ctx, "initialize", hello, &agreed); err != nil {
		return err
	}

	if agreed.Version != acpVersion {
		return fmt.Errorf("seat: %s speaks version %d of the Agent Client Protocol, parley speaks %d", harness, agreed.Version, acpVersion)
	}

	return session(r, agreed.Can)
}

type acpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *acpError       `json:"error"`
}

type acpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *acpError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

type acpRun struct {
	*process
	ready chan struct{} // closed when process is set: a harness may speak first
	id    string

	mu    sync.Mutex
	next  int64
	calls map[int64]func(acpMessage) // run in the order of the output

	turns turns
	// Under mu, of this turn: its text since the last tool call, and whether a
	// tool was refused.
	said    strings.Builder
	refused bool
}

func (r *acpRun) SessionID() string { return r.id }

// request sends a call. onReply gets the reply, before the next line is read.
func (r *acpRun) request(method string, params any, onReply func(acpMessage)) (int64, error) {
	r.mu.Lock()
	r.next++
	id := r.next
	r.calls[id] = onReply
	r.mu.Unlock()
	err := r.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		r.forget(id)
	}

	return id, err
}

func (r *acpRun) forget(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.calls, id)
}

func (r *acpRun) call(ctx context.Context, method string, params, result any) error {
	reply := make(chan acpMessage, 1)
	id, err := r.request(method, params, func(m acpMessage) { reply <- m })
	if err != nil {
		return err
	}

	defer r.forget(id)
	select {
	case m := <-reply:
		return m.into(method, result)
	case <-ctx.Done():
		return ctx.Err()
	case <-r.done:
	}

	select {
	case m := <-reply: // its last word
		return m.into(method, result)
	default:
		return fmt.Errorf("seat: %s: %w", method, r.ended())
	}
}

// into reads the reply of method into result, when there is one.
func (m acpMessage) into(method string, result any) error {
	if m.Error != nil {
		return fmt.Errorf("seat: %s: %w", method, m.Error)
	}

	if result == nil {
		return nil
	}

	if err := json.Unmarshal(m.Result, result); err != nil {
		return fmt.Errorf("seat: %s: %w", method, err)
	}

	return nil
}

func (r *acpRun) Prompt(ctx context.Context, text string) (Turn, error) {
	end, err := r.turns.begin()
	if err != nil {
		return Turn{}, err
	}

	r.mu.Lock()
	r.said.Reset()
	r.refused = false
	r.mu.Unlock()
	params := map[string]any{"sessionId": r.id, "prompt": []any{map[string]any{"type": "text", "text": text}}}
	if _, err := r.request("session/prompt", params, func(m acpMessage) { r.turns.finish(r.turn(m)) }); err != nil {
		r.turns.finish(Turn{})
		return Turn{}, err
	}

	return r.await(ctx, end, func() error {
		return r.send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": r.id}})
	})
}

// turn reads the reply to a prompt. The text came before it, in updates.
func (r *acpRun) turn(m acpMessage) Turn {
	if m.Error != nil {
		return Turn{Failure: m.Error.Error()}
	}

	var ended struct {
		StopReason string `json:"stopReason"`
	}
	_ = json.Unmarshal(m.Result, &ended)
	r.mu.Lock()
	defer r.mu.Unlock()
	turn := Turn{Text: r.said.String()}
	if ended.StopReason != "end_turn" {
		turn.Failure = "the turn stopped: " + ended.StopReason
		if r.refused {
			turn.Failure += " (a tool needs the permission of a person, and none is there)"
		}
	}

	return turn
}

func (r *acpRun) onLine(line []byte) {
	<-r.ready
	var m acpMessage
	if json.Unmarshal(line, &m) != nil {
		return
	}

	switch {
	case m.Method == "session/update":
		r.update(m.Params)
	case m.Method != "" && len(m.ID) > 0:
		if m.Method == acpPermission {
			r.mu.Lock()
			r.refused = true
			r.mu.Unlock()
		}

		// Not on this goroutine: it reads what lets the harness read this.
		go func() { _ = r.send(answer(m)) }()
	case m.Method == "":
		r.deliver(m)
	}
}

func (r *acpRun) deliver(m acpMessage) {
	var id int64
	if json.Unmarshal(m.ID, &id) != nil {
		return
	}

	r.mu.Lock()
	onReply := r.calls[id]
	delete(r.calls, id)
	r.mu.Unlock()
	if onReply != nil {
		onReply(m)
	}
}

func (r *acpRun) update(params json.RawMessage) {
	var p struct {
		Update struct {
			Kind    string          `json:"sessionUpdate"`
			Content json.RawMessage `json:"content"` // an object here, a list for a tool call
		} `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	switch p.Update.Kind {
	case "tool_call":
		r.said.Reset()
	case "agent_message_chunk":
		var c struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(p.Update.Content, &c)
		r.said.WriteString(c.Text)
	}
}

// answer refuses what a harness asks of its client: there is no person to
// allow a tool, and parley said that it offers nothing else.
func answer(m acpMessage) map[string]any {
	reply := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method != acpPermission {
		reply["error"] = map[string]any{"code": -32601, "message": "parley does not offer " + m.Method}
		return reply
	}

	var p struct {
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	_ = json.Unmarshal(m.Params, &p)
	outcome := map[string]any{"outcome": "cancelled"}
	for _, o := range p.Options {
		if o.Kind == "reject_once" { // the turn goes on without the tool
			outcome = map[string]any{"outcome": "selected", "optionId": o.ID}
			break
		}
	}

	reply["result"] = map[string]any{"outcome": outcome}
	return reply
}
