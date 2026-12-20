package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/capture"
	"github.com/quantumwake/parley/pkg/event"
)

func TestTheRecordingSwitch(t *testing.T) {
	env := Env{DataDir: t.TempDir(), Session: "s1"}
	t0 := time.UnixMilli(1_000_000)
	if r, _ := SessionRecording(env); !r.Recording() {
		t.Fatal("a session records until it is switched off")
	}

	steps := []struct {
		on      bool
		at      int64
		changed bool
	}{{false, 100, true}, {false, 150, false}, {true, 200, true}, {true, 250, false}, {false, 300, true}}
	for _, s := range steps {
		changed, err := SetRecording(env, s.on, t0.Add(time.Duration(s.at)*time.Millisecond))
		if err != nil || changed != s.changed {
			t.Fatalf("set %v at +%d: changed %v err %v, want %v", s.on, s.at, changed, err, s.changed)
		}
	}

	r, _ := SessionRecording(env)
	if r.Recording() {
		t.Fatal("switched off last")
	}

	base := t0.UnixMilli()
	for _, c := range []struct {
		at  int64
		off bool
	}{{99, false}, {100, true}, {199, true}, {200, false}, {299, false}, {300, true}, {10_000, true}} {
		if got := r.offAt(base + c.at); got != c.off {
			t.Errorf("at +%d: off %v, want %v", c.at, got, c.off)
		}
	}

	if _, err := SetRecording(Env{DataDir: env.DataDir}, false, t0); err == nil {
		t.Fatal("no session, no switch")
	}

	if other, _ := SessionRecording(Env{DataDir: env.DataDir, Session: "s2"}); !other.Recording() {
		t.Fatal("the switch is per session")
	}
}

// A session switched off spools nothing from its hooks and starts no
// daemon, in every host the hooks serve; switched on, it records again.
func TestAHookOfASessionNotRecordingSpoolsNothing(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+filepath.Join(tmp, "store"))
	started := 0
	prev := daemonSpawn
	daemonSpawn = func(Env, Input) error { started++; return nil }
	t.Cleanup(func() { daemonSpawn = prev })

	env := Env{Self: filepath.Join(tmp, "parley"), DataDir: filepath.Join(tmp, "data"), IdentityPath: filepath.Join(tmp, "no-identity")}
	for _, c := range []struct {
		name string
		in   map[string]any
	}{
		{"claude", map[string]any{"hook_event_name": "PreToolUse", "session_id": "claude-1", "cwd": "/repo", "tool_name": "Read", "transcript_path": filepath.Join(tmp, "t.jsonl")}},
		{"cursor", map[string]any{"hook_event_name": "preToolUse", "conversation_id": "cursor-1", "cwd": "/repo", "tool_name": "Read", "tool_use_id": "call-1"}},
	} {
		session := c.in["session_id"]
		if session == nil {
			session = c.in["conversation_id"]
		}

		senv := env
		senv.Session = session.(string)
		if _, err := SetRecording(senv, false, time.Now()); err != nil {
			t.Fatal(err)
		}

		started = 0
		run(t, env, c.in)
		if _, err := os.Stat(filepath.Join(env.DataDir, "spool", senv.Session+".jsonl")); !os.IsNotExist(err) {
			t.Fatalf("%s: a session not recording spooled a row (%v)", c.name, err)
		}

		if started != 0 {
			t.Fatalf("%s: a session not recording started a daemon", c.name)
		}

		if _, err := SetRecording(senv, true, time.Now()); err != nil {
			t.Fatal(err)
		}

		c.in["tool_use_id"] = "call-2" // the next tool call (Cursor's hook drops a repeat of one call)
		run(t, env, c.in)
		if n := spoolLines(t, env.DataDir, senv.Session); n != 1 {
			t.Fatalf("%s: switched on, %d rows spooled, want 1", c.name, n)
		}
	}
}

// What the agent wrote while recording was off is not recorded, by the
// daemon running at the time or by one started for a later resume that
// re-reads the whole transcript.
func TestTranscriptBlocksFromWhileOffAreNotRecorded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s := newSession(t)
	senv := s.env
	senv.Session = s.id
	tick := func() { time.Sleep(5 * time.Millisecond) } // the switch and the blocks are ordered by the millisecond

	s.hook(capture.HookInput{HookEventName: "SessionStart", Source: "startup"}, capture.HookInput{HookEventName: "UserPromptSubmit", Prompt: "first"})
	s.say("u1", "before")
	tick()
	if _, err := SetRecording(senv, false, time.Now()); err != nil {
		t.Fatal(err)
	}

	tick()
	done := s.daemon(ctx) // running while it is off
	s.say("u2", "private")
	s.sayAt("u2b", "undated", "") // its own time does not parse: judged by the switch, not by when it is read
	tick()
	if _, err := SetRecording(senv, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	tick()
	s.say("u3", "after")
	s.delivered(ctx, `"after"`)
	s.hook(capture.HookInput{HookEventName: "SessionEnd", Reason: "other"})
	wait(t, ctx, done, "run 1")

	// A resume gets a new daemon, which re-reads the transcript from the start.
	s.hook(capture.HookInput{HookEventName: "SessionStart", Source: "resume"}, capture.HookInput{HookEventName: "UserPromptSubmit", Prompt: "second"})
	s.say("u4", "resumed")
	done = s.daemon(ctx)
	s.delivered(ctx, `"resumed"`)
	s.hook(capture.HookInput{HookEventName: "SessionEnd", Reason: "other"})
	wait(t, ctx, done, "run 2")

	var got []string
	for _, r := range s.rows(ctx) {
		var c struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(r.Content, &c) == nil && c.Text != "" {
			got = append(got, c.Text)
		}
	}

	if strings.Join(got, " ") != "first before after second resumed" {
		t.Fatalf("recorded %q: what was written while off must not be, and nothing twice", got)
	}
}

// sayAt is say with the line's own timestamp as given.
func (s *session) sayAt(uuid, text, ts string) {
	s.t.Helper()
	line, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": uuid, "sessionId": s.id, "timestamp": ts,
		"message": map[string]any{"model": "m", "role": "assistant", "content": []map[string]any{{"type": "text", "text": text}}}})
	f, err := os.OpenFile(s.transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}

	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// A row whose own time did not parse could be from any time. Once the
// session has been off at all, it is judged off (a review finding):
// otherwise a resumed daemon's re-read would stamp it now and record it.
func TestARowOfUnknownTimeIsOffOnceTheSessionWasOff(t *testing.T) {
	env := Env{DataDir: t.TempDir(), Session: "s1"}
	w := watchRecording(env, "")
	now := time.Now()
	guessed := event.Event{TSMs: now.UnixMilli(), TimeGuessed: true}
	dated := event.Event{TSMs: now.UnixMilli()}

	if w.skip(guessed) || w.skip(dated) {
		t.Fatal("a session never off records every row")
	}

	if _, err := SetRecording(env, false, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if !w.skip(guessed) {
		t.Fatal("while off, a row of unknown time is off")
	}

	if _, err := SetRecording(env, true, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	if !w.skip(guessed) {
		t.Fatal("after an off period, a row of unknown time is off")
	}

	if w.skip(dated) {
		t.Fatal("a dated row after the off period is recorded")
	}

	if !w.skip(event.Event{TSMs: now.Add(-90 * time.Minute).UnixMilli()}) {
		t.Fatal("a dated row inside the off period is off")
	}
}
