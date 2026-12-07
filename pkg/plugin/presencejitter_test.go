package plugin

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A failed ping is retried after a jittered gap, half to one and a half
// times the backoff, so agents do not all come back in the same second.
func TestPresenceRetriesAreJittered(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 200; i++ {
		d := presenceJitter(60 * time.Second)
		if d < 30*time.Second || d >= 90*time.Second {
			t.Fatalf("jitter %s outside [30s, 90s)", d)
		}
		seen[d] = true
	}
	if len(seen) < 50 {
		t.Fatalf("jitter barely varies: %d distinct values", len(seen))
	}
}

// Both retry paths use it: the hook's backoff after a failed detached ping,
// and a wait's next ping after a failed one.
func TestBothPresenceRetryPathsAreJittered(t *testing.T) {
	statefsAIOn(t)
	prevJ, prevS := presenceJitter, presenceSend
	presenceMu.Lock()
	prevGap, prevNext := presenceGap, presenceNext
	presenceMu.Unlock()
	t.Cleanup(func() {
		presenceJitter, presenceSend = prevJ, prevS
		presenceMu.Lock()
		presenceGap, presenceNext = prevGap, prevNext
		presenceMu.Unlock()
	})
	presenceJitter = func(time.Duration) time.Duration { return 7 * time.Minute }
	presenceSend = func(context.Context, Env, string) error { return errors.New("statefs.ai: HTTP 502") }

	env := Env{DataDir: t.TempDir(), Session: "s1"}
	before := time.Now()
	if err := PresencePing(context.Background(), env, "working"); err == nil {
		t.Fatal("the failure is answered")
	}
	if until := time.UnixMilli(readPresence(env).DownUntilMs); until.Before(before.Add(6 * time.Minute)) {
		t.Fatalf("the hook backoff ignores the jitter: %s", until.Sub(before))
	}

	presenceMu.Lock()
	presenceNext = time.Time{}
	presenceMu.Unlock()
	touchPresence(env, "listening")
	waitUntil(t, func() bool {
		presenceMu.Lock()
		defer presenceMu.Unlock()
		return presenceNext.After(before.Add(6 * time.Minute))
	}, "the wait's next ping is jittered")
}
