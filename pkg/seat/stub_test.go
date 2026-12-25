package seat

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// This test binary is also the harness that the drivers start: stubEnv names
// the protocol it speaks. It keeps a session as a file of the prompts it got.
const stubEnv = "PARLEY_TEST_SEAT_STUB"

func TestMain(m *testing.M) {
	switch os.Getenv(stubEnv) {
	case "claude":
		stubClaude()
	case "acp":
		stubACP()
	default:
		os.Exit(m.Run())
	}

	os.Exit(0)
}

type stub struct {
	id  string
	out *json.Encoder
}

func (s *stub) file() string { return "session-" + s.id }

// open is false when a session that must be there is not, or the reverse.
func (s *stub) open(id string, resume bool) bool {
	s.id = id
	_, err := os.Stat(s.file())
	if resume != (err == nil) {
		return false
	}

	return resume || os.WriteFile(s.file(), nil, 0o600) == nil
}

// answer is what the stub says to a prompt. hang is a turn with no end.
func (s *stub) answer(text string) (said string, hang bool) {
	switch text {
	case "history?":
		b, _ := os.ReadFile(s.file())
		return strings.TrimSpace(strings.ReplaceAll(string(b), "\n", " ")), false
	case "env?":
		return strings.Join(os.Environ(), " "), false
	case "hang", "ignore interrupts":
		return "", true
	case "crash":
		fmt.Fprintln(os.Stderr, "out of luck")
		os.Exit(3)
	case "answer and end":
		return "bye", false
	case "leave a child":
		child := exec.Command("sleep", "300")
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		_ = child.Start()
		_ = os.WriteFile("child", []byte(fmt.Sprint(child.Process.Pid)), 0o600)
	}

	f, _ := os.OpenFile(s.file(), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(text + "\n")
	_ = f.Close()
	return "got " + text, false
}

func after(flag string) string {
	if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
		return os.Args[i+1]
	}

	return ""
}

func stubLines(on func([]byte)) {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		on(in.Bytes())
	}
	_ = os.WriteFile("ended", nil, 0o600) // its input was closed: a clean end
}

func stubClaude() {
	s := &stub{out: json.NewEncoder(os.Stdout)}
	id, resume := after("--session-id"), false
	if id == "" {
		id, resume = after("--resume"), true
	}

	if !s.open(id, resume) {
		fmt.Fprintln(os.Stderr, "No conversation found with session ID: "+id)
		os.Exit(1)
	}

	_ = os.WriteFile("argv", []byte(strings.Join(os.Args, " ")), 0o600)
	deaf := false
	fmt.Println("a line that is not JSON")
	stubLines(func(b []byte) {
		var m struct {
			Type    string
			Message struct{ Content []struct{ Text string } }
			Request struct{ Subtype string }
		}
		_ = json.Unmarshal(b, &m)
		if m.Request.Subtype == "interrupt" && !deaf {
			_ = s.out.Encode(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"interrupted"}})
			return
		}

		if m.Type != "user" {
			return
		}

		text := m.Message.Content[0].Text
		if text == "fail" {
			_ = s.out.Encode(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": "not logged in"})
			return
		}

		said, hang := s.answer(text)
		deaf = text == "ignore interrupts"
		if hang {
			return
		}

		_ = s.out.Encode(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{}}})
		_ = s.out.Encode(map[string]any{"type": "result", "subtype": "success", "result": said})
		if text == "answer and end" {
			os.Exit(0)
		}
	})
}

func stubACP() {
	s := &stub{out: json.NewEncoder(os.Stdout)}
	reply := func(id json.RawMessage, result any) {
		_ = s.out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	fail := func(id json.RawMessage, text string) {
		_ = s.out.Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": -32000, "message": text}})
	}
	update := func(u map[string]any) {
		_ = s.out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": s.id, "update": u}})
	}
	say := func(text string) {
		update(map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
	}
	_ = os.WriteFile("argv", []byte(strings.Join(os.Args, " ")), 0o600)
	can, version := after("--can"), 1
	if can == "v2" {
		version = 2
	}

	var prompt json.RawMessage // the prompt that hangs, or waits for a permission
	deaf, givesUp := false, false
	stubLines(func(b []byte) {
		var m struct {
			ID     json.RawMessage
			Method string
			Result json.RawMessage
			Params struct {
				SessionID string
				Cwd       string
				Prompt    []struct{ Text string }
			}
		}
		_ = json.Unmarshal(b, &m)
		switch m.Method {
		case "initialize":
			session := map[string]any{}
			if can == "resume" {
				session["resume"] = map[string]any{}
			}
			reply(m.ID, map[string]any{"protocolVersion": version, "agentCapabilities": map[string]any{"loadSession": can == "load", "sessionCapabilities": session}})
		case "session/new":
			s.open(fmt.Sprintf("made-%d", os.Getpid()), false)
			reply(m.ID, map[string]any{"sessionId": s.id})
		case "session/load", "session/resume":
			if m.Method != "session/"+can || !s.open(m.Params.SessionID, true) {
				fail(m.ID, "Session not found")
				return
			}

			say("what it said before")
			reply(m.ID, nil)
		case "session/cancel":
			if !deaf {
				reply(prompt, map[string]any{"stopReason": "cancelled"})
			}
		case "session/prompt":
			text := m.Params.Prompt[0].Text
			switch text {
			case "fail":
				fail(m.ID, "not logged in")
				return
			case "stop early":
				reply(m.ID, map[string]any{"stopReason": "max_tokens"})
				return
			case "ask first", "ask and give up":
				prompt, givesUp = m.ID, text == "ask and give up"
				_ = s.out.Encode(map[string]any{"jsonrpc": "2.0", "id": "p1", "method": "session/request_permission", "params": map[string]any{"options": []any{
					map[string]any{"optionId": "yes", "kind": "allow_once"}, map[string]any{"optionId": "no", "kind": "reject_once"}}}})
				return
			case "read a file":
				prompt = m.ID
				_ = s.out.Encode(map[string]any{"jsonrpc": "2.0", "id": "p2", "method": "fs/read_text_file", "params": map[string]any{"path": "/etc/passwd"}})
				return
			}

			said, hang := s.answer(text)
			deaf = text == "ignore interrupts"
			if hang {
				prompt = m.ID
				return
			}

			say("I use a tool.")
			update(map[string]any{"sessionUpdate": "tool_call", "content": []any{map[string]any{"type": "content"}}})
			say(said[:1])
			say(said[1:])
			reply(m.ID, map[string]any{"stopReason": "end_turn"})
			if text == "answer and end" {
				os.Exit(0)
			}
		case "": // the client's answer to what the stub asked
			if givesUp {
				reply(prompt, map[string]any{"stopReason": "cancelled"})
				return
			}

			say(string(b))
			reply(prompt, map[string]any{"stopReason": "end_turn"})
		}
	})
}

// stubSpec is a new folder for a stub that speaks protocol.
func stubSpec(t *testing.T, protocol string) Spec {
	t.Helper()
	stop, interrupt := stopGrace, interruptGrace
	stopGrace, interruptGrace = 2*time.Second, 2*time.Second
	t.Cleanup(func() { stopGrace, interruptGrace = stop, interrupt })
	return Spec{SessionID: "11111111-2222-4333-8444-555555555555", Dir: t.TempDir(), Env: []string{stubEnv + "=" + protocol, "PATH=" + os.Getenv("PATH"), "GIVEN=1"}}
}

func readIn(t *testing.T, spec Spec, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(spec.Dir, name))
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}
