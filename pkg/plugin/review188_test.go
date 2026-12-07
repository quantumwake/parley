package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Review of handled-once delivery, R1: terminal behind, session joins at head, session handles ONE new post,
// then the terminal waits: is the backlog still printed?
func TestAJoinThenOneSessionDeliveryLosesNoBacklog(t *testing.T) {
	ctx := context.Background()
	s, person := sessions(t, "aaaaaaaa-1111")
	sess := s["aaaaaaaa-1111"]
	term := sess
	term.Session = ""
	var out bytes.Buffer
	_ = CreateShared(ctx, term, "issues", "", nil, &out)
	_ = Join(ctx, term, "issues", "full", "all", "", &out)
	_ = Join(ctx, person, "issues", "full", "all", "", &out)
	withWaitStore(t, term)
	for i := 0; i < 3; i++ {
		if err := Post(ctx, person, "issues", "comment", fmt.Sprintf("backlog-%d-end", i), "", "", nil, &out); err != nil {
			t.Fatal(err)
		}
	}
	if err := Join(ctx, sess, "issues", "full", "all", "", &out); err != nil {
		t.Fatal(err)
	}
	t.Logf("after join: machine cursor %d", terminalCursor(t, term, "issues"))
	if err := Post(ctx, person, "issues", "comment", "fresh-one-end", "", "", nil, &out); err != nil {
		t.Fatal(err)
	}
	got := Inject(ctx, sess)
	t.Logf("session inject: %q", got)
	t.Logf("after session delivery: machine cursor %d", terminalCursor(t, term, "issues"))
	var all strings.Builder
	for i := 0; i < 2; i++ {
		var w bytes.Buffer
		_ = Wait(ctx, term, nil, 300*time.Millisecond, &w)
		all.WriteString(w.String())
	}
	for i := 0; i < 3; i++ {
		text := fmt.Sprintf("backlog-%d-end", i)
		if strings.Count(all.String(), text)+strings.Count(got, text) == 0 {
			t.Errorf("LOST: %s handled by neither the session nor the terminal", text)
		}
	}
}

type failAfter struct {
	n    int
	seen bytes.Buffer
}

func (f *failAfter) Write(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, errors.New("write: broken pipe")
	}
	f.n--
	return f.seen.Write(p)
}

// Review of handled-once delivery, R2: a session read of >200 posts whose print dies early.
func TestASessionReadOfManyPostsCutOffMidPrintLosesNone(t *testing.T) {
	ctx := context.Background()
	_, sess, person := oneSeatEach(t)
	const n = 260
	for i := 0; i < n; i++ {
		if err := Post(ctx, person, "issues", "comment", fmt.Sprintf("big-%03d-end", i), "", "", nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	w := &failAfter{n: 5}
	err := Read(ctx, sess, "issues", -1, false, 0, w)
	t.Logf("read err: %v", err)
	var rest strings.Builder
	for i := 0; i < 40; i++ {
		rest.WriteString(Inject(ctx, sess))
	}
	var again bytes.Buffer
	_ = Read(ctx, sess, "issues", -1, false, 0, &again)
	rest.WriteString(again.String())
	// More than a turn's worth is held as one line that says where the
	// read was cut and how to see the rest (review of handled-once delivery, round 3, N3);
	// that peek shows every post not yet written.
	m := regexp.MustCompile("`parley read issues --from (\\d+) --peek`").FindStringSubmatch(rest.String())
	if m == nil {
		t.Fatalf("no turn said where the read was cut: %q", rest.String())
	}

	from, _ := strconv.ParseInt(m[1], 10, 64)
	var peek bytes.Buffer
	if err := Read(ctx, sess, "issues", from, true, 0, &peek); err != nil {
		t.Fatal(err)
	}

	lost := 0
	for i := 0; i < n; i++ {
		text := fmt.Sprintf("big-%03d-end", i)
		if !strings.Contains(w.seen.String(), text) && !strings.Contains(rest.String(), text) && !strings.Contains(peek.String(), text) {
			lost++
		}
	}
	if lost > 0 {
		t.Errorf("LOST %d of %d posts for the session", lost, n)
	}

	if c := strings.Count(rest.String(), "parley read was cut"); c != 1 {
		t.Errorf("the cut was told %d times, want once", c)
	}
}

// Review of handled-once delivery, R3: the claim cannot be written (e.g. full disk): terminal prints AND session gets it?
func TestAClaimThatCannotBeWrittenHandsThePostToOneReader(t *testing.T) {
	ctx := context.Background()
	term, sess, person := oneSeatEach(t)
	// make .handled a file so the claim write fails
	_ = os.MkdirAll(subsDir(term), 0o700)
	_ = os.RemoveAll(filepath.Join(subsDir(term), ".handled"))
	if err := os.WriteFile(filepath.Join(subsDir(term), ".handled"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Post(ctx, person, "issues", "comment", "dup-candidate-end", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var w bytes.Buffer
	err := Wait(ctx, term, nil, 300*time.Millisecond, &w)
	t.Logf("wait err=%v out=%q", err, w.String())
	got := Inject(ctx, sess)
	if strings.Contains(w.String(), "dup-candidate-end") && strings.Contains(got, "dup-candidate-end") {
		t.Errorf("DUPLICATE: printed by the terminal and handed to the session")
	}
}

// Review of handled-once delivery, R4: a terminal read whose print is blocked while a terminal wait is running.
func TestARunningWaitLeavesAReadsHeldCopyAlone(t *testing.T) {
	ctx := context.Background()
	term, _, person := oneSeatEach(t)
	if err := Post(ctx, person, "issues", "comment", "read-vs-wait-end", "", "", nil, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	pipe := &stuckPipe{entered: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- Read(ctx, term, "issues", -1, false, 0, pipe) }()
	<-pipe.entered
	var w bytes.Buffer
	_ = Wait(ctx, term, nil, 1500*time.Millisecond, &w)
	t.Logf("wait printed while read was blocked: %q", w.String())
	close(pipe.release)
	<-done
	if strings.Contains(w.String(), "read-vs-wait-end") {
		t.Errorf("the running terminal wait printed the read's held copy (terminal sees it twice if the read's print lands)")
	}
}
