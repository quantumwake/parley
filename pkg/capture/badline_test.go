package capture

import (
	"bufio"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/spool"
	"github.com/quantumwake/parley/pkg/store"
)

func rawAppend(t *testing.T, sp spool.Session, b string) {
	t.Helper()
	f, err := os.OpenFile(sp.Path(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close()
	if _, err := f.WriteString(b); err != nil {
		t.Fatal(err)
	}
}

// One line the push cannot parse must not hold back every line after it
// (a review): it is quarantined, said
// once, and the push delivers the rest. A bad line before the first prompt
// does not lose the rows held for the namespace's birth, and a record a
// torn line ran into is delivered.
func TestPushStepsPastABadLine(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sp := spool.Session{Dir: t.TempDir(), ID: "692b8f2a"}
	st := store.NewFake()

	add := func(h HookInput) {
		t.Helper()
		e, _ := FromHook(h, "rowan", now)
		if err := sp.Append(e, false); err != nil {
			t.Fatal(err)
		}
	}

	add(HookInput{HookEventName: "SessionStart", SessionID: sp.ID, CWD: "/repo", TranscriptPath: "x"})
	rawAppend(t, sp, "not json\n") // before the first prompt: rows are still held
	add(HookInput{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "first"})
	rawAppend(t, sp, `{"event_id":"01M3ZQDKV6BHWB7QNDNEGS1ZBF","kind":"tool.result","content":{"text":"…api/v1/age`) // torn: the next record runs on
	add(HookInput{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "second"})
	add(HookInput{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "third"})
	end, _ := FromHook(HookInput{HookEventName: "SessionEnd", SessionID: sp.ID, Reason: "other"}, "rowan", now)
	if err := sp.Append(end, true); err != nil {
		t.Fatal(err)
	}

	var told []int64
	p := &Pusher{Store: st, Session: sp, Agent: "a", Name: "n", OnBadLine: func(bad *spool.BadLine, qerr error) {
		if qerr != nil {
			t.Errorf("quarantine: %v", qerr)
		}

		told = append(told, bad.Start)
	}}
	if err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}

	var kinds []event.Kind
	var prompts []string
	for e, err := range p.Conversation().Scan(ctx, 0, 0) {
		if err != nil {
			t.Fatal(err)
		}

		kinds = append(kinds, e.Kind)
		if e.Kind == event.KindUserMessage {
			prompts = append(prompts, promptText(e))
		}
	}

	if len(kinds) != 5 || kinds[0] != event.KindSessionStart || kinds[4] != event.KindSessionEnd {
		t.Fatalf("delivered %v", kinds)
	}

	if len(prompts) != 3 || prompts[0] != "first" || prompts[1] != "second" || prompts[2] != "third" {
		t.Fatalf("prompts %q", prompts)
	}

	if len(told) != 2 {
		t.Fatalf("each bad line is told once: %v", told)
	}

	f, err := os.Open(sp.BadPath())
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); n++ {
	}

	if n != 2 {
		t.Fatalf("quarantine holds %d lines, want 2", n)
	}

	full, _ := os.Stat(sp.Path())
	if ack := sp.AckOffset(); ack != full.Size() {
		t.Fatalf("acked %d of %d bytes", ack, full.Size())
	}
}

// A drain that ends before the first prompt acks nothing past the rows it
// holds, bad line or not: session.start still lands once the prompt comes.
func TestABadLineBeforeThePromptKeepsTheHeldRows(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sp := spool.Session{Dir: t.TempDir(), ID: "33c92873"}
	st := store.NewFake()
	start, _ := FromHook(HookInput{HookEventName: "SessionStart", SessionID: sp.ID, CWD: "/repo", TranscriptPath: "x"}, "rowan", now)
	if err := sp.Append(start, false); err != nil {
		t.Fatal(err)
	}

	rawAppend(t, sp, "not json\n")
	p := &Pusher{Store: st, Session: sp, Agent: "a", Name: "n"}
	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	prompt, _ := FromHook(HookInput{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "first"}, "rowan", now)
	if err := sp.Append(prompt, false); err != nil {
		t.Fatal(err)
	}

	p2 := &Pusher{Store: st, Session: sp, Agent: "a", Name: "n"}
	if err := p2.Once(ctx); err != nil {
		t.Fatal(err)
	}

	var kinds []event.Kind
	for e, err := range p2.Conversation().Scan(ctx, 0, 0) {
		if err != nil {
			t.Fatal(err)
		}

		kinds = append(kinds, e.Kind)
	}

	if len(kinds) != 2 || kinds[0] != event.KindSessionStart || kinds[1] != event.KindUserMessage {
		t.Fatalf("delivered %v, want session.start then the prompt", kinds)
	}
}

// A restarted push that meets a bad line an earlier run quarantined (it is
// still unacked while the namespace is unopened) neither records nor
// reports it again.
func TestARestartedPushDoesNotRepeatTheQuarantine(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sp := spool.Session{Dir: t.TempDir(), ID: "33c92873"}
	st := store.NewFake()
	start, _ := FromHook(HookInput{HookEventName: "SessionStart", SessionID: sp.ID, CWD: "/repo", TranscriptPath: "x"}, "rowan", now)
	if err := sp.Append(start, false); err != nil {
		t.Fatal(err)
	}

	rawAppend(t, sp, "not json\n")
	told := 0
	tell := func(*spool.BadLine, error) { told++ }
	for run := 0; run < 3; run++ {
		p := &Pusher{Store: st, Session: sp, Agent: "a", Name: "n", OnBadLine: tell}
		if err := p.Once(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if told != 1 {
		t.Fatalf("told %d times over three runs, want 1", told)
	}

	b, _ := os.ReadFile(sp.BadPath())
	if n := strings.Count(string(b), "\n"); n != 1 {
		t.Fatalf("sidecar holds %d records, want 1", n)
	}
}

// A quarantine that cannot be written (a full disk) is still reported,
// with its error, and the push still steps past the line.
func TestAFailedQuarantineIsStillReported(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sp := spool.Session{Dir: t.TempDir(), ID: "s"}
	for _, h := range []HookInput{
		{HookEventName: "SessionStart", SessionID: sp.ID, CWD: "/repo", TranscriptPath: "x"},
		{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "first"},
	} {
		e, _ := FromHook(h, "rowan", now)
		if err := sp.Append(e, false); err != nil {
			t.Fatal(err)
		}
	}

	rawAppend(t, sp, "not json\n")
	if err := os.Mkdir(sp.BadPath(), 0o700); err != nil { // the sidecar cannot be opened for writing
		t.Fatal(err)
	}

	var errs []error
	p := &Pusher{Store: store.NewFake(), Session: sp, Agent: "a", Name: "n", OnBadLine: func(_ *spool.BadLine, qerr error) { errs = append(errs, qerr) }}
	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	if len(errs) != 1 || errs[0] == nil {
		t.Fatalf("reports %v, want one with the quarantine's error", errs)
	}

	full, _ := os.Stat(sp.Path())
	if sp.AckOffset() != full.Size() {
		t.Fatalf("acked %d of %d: the push must still step past", sp.AckOffset(), full.Size())
	}
}
