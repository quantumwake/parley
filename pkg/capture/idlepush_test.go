package capture

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/spool"
	"github.com/quantumwake/parley/pkg/store"
)

// An idle push does not open the spool: it only checks the size. Reading
// it on every 250 ms poll is what kept large sessions' daemons above one
// core.
func TestAnIdlePushDoesNotReadTheSpool(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	sp := spool.Session{Dir: t.TempDir(), ID: "b88576ad"}
	for _, h := range []HookInput{
		{HookEventName: "SessionStart", SessionID: sp.ID, CWD: "/repo", TranscriptPath: "x"},
		{HookEventName: "UserPromptSubmit", SessionID: sp.ID, Prompt: "first"},
	} {
		e, _ := FromHook(h, "rowan", now)
		if err := sp.Append(e, false); err != nil {
			t.Fatal(err)
		}
	}

	p := &Pusher{Store: store.NewFake(), Session: sp, Agent: "a", Name: "n"}
	if err := p.Once(ctx); err != nil {
		t.Fatal(err)
	}

	// Unreadable from here on: a poll that opens it fails.
	if err := os.Chmod(sp.Path(), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sp.Path(), 0o600) })
	if f, err := os.Open(sp.Path()); err == nil {
		f.Close()
		t.Skip("this user can open a mode-0 file (root)")
	}

	if err := p.Once(ctx); err != nil {
		t.Fatalf("an idle poll opened the spool: %v", err)
	}
}
