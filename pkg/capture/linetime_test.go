package capture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// A transcript line whose own time does not parse is stamped with the read
// time and marked TimeGuessed, in every reader, so the recording switch can
// tell it from a row that happened now. A line with its time is not marked.
func TestALineWithoutItsOwnTimeIsMarked(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		tl    Tailer
		want  []bool // TimeGuessed per emitted row, in order
	}{
		{"claude", []string{
			`{"type":"user","uuid":"u0","sessionId":"s","timestamp":"not a time","message":{"role":"user","content":"a prompt"}}`,
			`{"type":"assistant","uuid":"u1","sessionId":"s","timestamp":"2026-10-13T06:00:00.123Z","message":{"model":"m","role":"assistant","content":[{"type":"text","text":"dated"}]}}`,
			`{"type":"assistant","uuid":"u2","sessionId":"s","timestamp":"","message":{"model":"m","role":"assistant","content":[{"type":"text","text":"undated"}]}}`,
		}, Tailer{Prompts: true}, []bool{true, false, true}},
		{"codex", []string{
			`{"timestamp":"2026-04-18T17:31:59.864Z","type":"session_meta","payload":{"id":"rollout-test"}}`,
			`{"timestamp":"2026-04-18T17:32:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"dated"}]}}`,
			`{"timestamp":"18 April","type":"response_item","payload":{"type":"reasoning","role":"assistant","content":[{"type":"reasoning_text","text":"undated"}]}}`,
		}, Tailer{CaptureThinking: true}, []bool{false, true}},
		{"antigravity", []string{
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-09-25T10:54:50Z","content":"<USER_REQUEST>\ndated\n</USER_REQUEST>"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"yesterday","content":"undated"}`,
		}, Tailer{SessionID: "conv-1"}, []bool{false, true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "t.jsonl")
			if err := os.WriteFile(path, []byte(strings.Join(c.lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			var got []bool
			tl := c.tl
			tl.Path, tl.Author = path, "rowan"
			tl.Emit = func(e event.Event) error {
				if err := e.Validate(); err != nil {
					t.Fatal(err)
				}

				got = append(got, e.TimeGuessed)
				return nil
			}
			if err := tl.ReadOnce(); err != nil {
				t.Fatal(err)
			}

			if len(got) != len(c.want) {
				t.Fatalf("%d rows, want %d", len(got), len(c.want))
			}

			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("row %d: TimeGuessed %v, want %v", i, got[i], c.want[i])
				}
			}
		})
	}
}

// The mark never reaches the store: it is not part of the row.
func TestTimeGuessedIsNotStored(t *testing.T) {
	b, err := json.Marshal(event.Event{TimeGuessed: true})
	if err != nil || strings.Contains(string(b), "uessed") {
		t.Fatalf("stored: %s", b)
	}
}
