package plugin

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Review of handled-once delivery, round 3, N1: a post addressed to a handle a local session holds, in a conversation
// that session does not follow. Who sees it?
func TestAPostToAHandleThatDoesNotFollowIsTheTerminals(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t) // sess follows issues only; term follows issues+side
	if _, err := SetParticipant(sess, "triager"); err != nil {
		t.Fatal(err)
	}
	if err := Post(ctx, person, "side", "comment", "for-triager-in-side-end", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for i := 0; i < 2; i++ {
		var w bytes.Buffer
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}
	got := Inject(ctx, sess) + Inject(ctx, sess)
	var rd bytes.Buffer
	_ = Read(ctx, term, "side", -1, false, 0, &rd)
	t.Logf("terminal wait: %q\nsession: %q\nterminal read from cursor: %q\nmachine cursor side=%d", all.String(), got, rd.String(), terminalCursor(t, term, "side"))
	if !strings.Contains(all.String(), "for-triager-in-side-end") && !strings.Contains(got, "for-triager-in-side-end") {
		t.Errorf("UNSEEN: neither terminal wait nor the session was handed the post")
	}
}

// Review of handled-once delivery, round 3, N1b: addressed to a session that is dead (dir remains), conversation followed by it.
func TestAPostToAGoneSessionIsTheTerminals(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	if _, err := SetParticipant(sess, "triager"); err != nil {
		t.Fatal(err)
	}
	// the session never runs again
	if err := Post(ctx, person, "issues", "comment", "for-dead-triager-end", "triager", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for i := 0; i < 2; i++ {
		var w bytes.Buffer
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}
	// a NEW session starts and inherits
	nw := sess
	nw.Session = "cccccccc-3333"
	inheritMachineFollows(nw)
	got := Inject(ctx, nw)
	t.Logf("terminal: %q new session: %q machine cursor=%d", all.String(), got, terminalCursor(t, term, "issues"))
	if !strings.Contains(all.String(), "for-dead-triager-end") && !strings.Contains(got, "for-dead-triager-end") {
		t.Errorf("UNSEEN: terminal skipped it, its cursor passed it, the new session started past it")
	}
}

// Review of handled-once delivery, round 3, N2: digest session pins the machine cursor; a new session replays everything since.
func TestANewSessionStartsAtTheSessionsWatermark(t *testing.T) {
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	term := a
	term.Session = ""
	var out bytes.Buffer
	_ = CreateShared(ctx, term, "issues", "", nil, &out)
	_ = Join(ctx, term, "issues", "full", "all", "", &out)
	_ = Join(ctx, person, "issues", "full", "all", "", &out)
	if err := Join(ctx, a, "issues", "digest", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	withWaitStore(t, term)
	_ = Post(ctx, person, "issues", "comment", "chatter-end", "", "", nil, &out)
	seenA := ""
	for i := 0; i < 60; i++ {
		_ = Post(ctx, person, "issues", "comment", fmt.Sprintf("old-%02d-end", i), "everyone", "", nil, &out)
		seenA += Inject(ctx, a)
	}
	t.Logf("A saw %d of 60; machine cursor=%d; A cursor=%d", strings.Count(seenA, "old-"), terminalCursor(t, term, "issues"), terminalCursor(t, a, "issues"))
	n := inheritMachineFollows(b)
	t.Logf("B inherited %d at cursor %d", n, terminalCursor(t, b, "issues"))
	first := Inject(ctx, b)
	total := first
	turns := 1
	for i := 0; i < 20; i++ {
		x := Inject(ctx, b)
		if x == "" {
			break
		}
		total += x
		turns++
	}
	t.Logf("new session B replayed %d old posts over %d turns", strings.Count(total, "old-"), turns)
	if c := strings.Count(total, "old-"); c > 0 {
		t.Errorf("REPLAY: a brand-new session was handed %d posts another session handled long ago", c)
	}
}

// Review of handled-once delivery, round 3, N3: a session read cut by `| head`: how many later turns carry the replay?
func TestASessionReadCutHoldsOnlyWhatItDidNotWrite(t *testing.T) {
	ctx := context.Background()
	_, sess, person := oneSeatEach(t)
	const n = 260
	for i := 0; i < n; i++ {
		_ = Post(ctx, person, "issues", "comment", fmt.Sprintf("big-%03d-end", i), "", "", nil, &bytes.Buffer{})
	}
	w := &failAfter{n: 20}
	_ = Read(ctx, sess, "issues", -1, false, 0, w)
	turns, posts := 0, 0
	for i := 0; i < 60; i++ {
		x := Inject(ctx, sess)
		if x == "" {
			break
		}
		turns++
		posts += strings.Count(x, "big-")
	}
	entries, _ := os.ReadDir(waitDir(sess))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	t.Logf("after a read cut at 20 rows: %d later turns carried %d posts (incl. the 20 already printed); files left: %v", turns, posts, names)
	if posts > 0 || turns != 1 {
		t.Errorf("a read cut at 20 of 260 replayed %d posts over %d turns; want one turn with one line saying where it was cut", posts, turns)
	}
}
