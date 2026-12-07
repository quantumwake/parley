package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Killing a wait while a post is in flight. An agent session's wait
// writes the posts to delivering.jsonl (holdDelivery,
// pkg/plugin/waitdeliver.go), commits its cursors and then prints: a death
// mid-print leaves delivering.jsonl, which the session's next turn shows.
// A terminal wait has no session and no delivering.jsonl; it claims its
// posts, writes them to its own wake file (wake.q.*), commits, and prints
// from that file, which it removes only once the write returned
// (claimThenPrint, takeDelivery in pkg/plugin/wait.go): a death mid-print
// leaves the file, and the next wait prints the posts again. These
// scenarios count every copy of every post: printed by a wait, held in
// delivering.jsonl, or kept in context.jsonl. The harness takes the two
// files after each kill the way the next turn would (drainDelivery,
// drainContext).

// tally is where one post was delivered.
type tally struct{ printed, held, kept int }

type ledger map[string]*tally

func (l ledger) of(text string) *tally {
	if l[text] == nil {
		l[text] = &tally{}
	}

	return l[text]
}

// takeHeld takes a's delivering.jsonl and context.jsonl, as the next turn
// would, and counts what they held.
func takeHeld(a *actor, l ledger) error {
	for _, f := range []string{"delivering.jsonl", "context.jsonl"} {
		path := filepath.Join(a.stateDir(), f)
		taken := path + ".taken-by-harness"
		if err := os.Rename(path, taken); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}

			return err
		}

		b, err := os.ReadFile(taken)
		if err != nil {
			return err
		}

		_ = os.Remove(taken)
		for _, raw := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			line := heldLine(f, raw)
			for _, p := range parsePosts(strings.TrimPrefix(line, "- ")) {
				if f == "delivering.jsonl" {
					l.of(p.text).held++
				} else {
					l.of(p.text).kept++
				}
			}
		}
	}

	return nil
}

// heldLine decodes one line of either file: delivering.jsonl holds JSON
// strings, context.jsonl holds {"l": line} entries (keptEntry).
func heldLine(file, raw string) string {
	if file == "delivering.jsonl" {
		var s string
		_ = json.Unmarshal([]byte(raw), &s)
		return s
	}

	var e struct {
		L string `json:"l"`
	}
	_ = json.Unmarshal([]byte(raw), &e)
	return e.L
}

func (l ledger) printed(ps []postLine) {
	for _, p := range ps {
		l.of(p.text).printed++
	}
}

// judge asserts every post in want arrived: never lost. A duplicate is
// allowed and noted, one per mode: "duplicated beats lost" (drainDelivery's
// doc comment, pkg/plugin/waitdeliver.go). A session may hold a copy it
// also printed (a death between holdDelivery and the cursor save), but
// prints once. A terminal holds nothing and may print a post twice (a
// death after the print and before its wake file is removed, takeDelivery
// in pkg/plugin/wait.go), never three times.
func (s *suite) judge(want []string, l ledger, session bool) error {
	var lost, twice, dup []string
	for _, t := range want {
		c := l.of(t)
		total := c.printed + c.held + c.kept
		switch {
		case total == 0:
			lost = append(lost, t)
		case session && c.printed > 1:
			twice = append(twice, t)
		case !session && (c.held+c.kept > 0 || c.printed > 2):
			twice = append(twice, t)
		case total > 1:
			dup = append(dup, fmt.Sprintf("%s (printed %d, held %d, kept %d)", t, c.printed, c.held, c.kept))
		}
	}

	if len(dup) > 0 {
		s.w.log.note("posts delivered more than once (allowed, at-least-once): " + strings.Join(dup, "; "))
	}

	if len(lost) > 0 {
		return fmt.Errorf("LOST %d of %d posts (in no wait's output, delivering.jsonl or context.jsonl): %s", len(lost), len(want), strings.Join(lost, ", "))
	}

	if len(twice) > 0 {
		return fmt.Errorf("delivered more than once: %s", strings.Join(twice, ", "))
	}

	return nil
}

// killer sets up one kill scenario: a fresh channel shared with bob, bob
// (at a terminal or in a session) following it, and the post options that
// make a post wake him there.
func (s *suite) killer(ctx context.Context, what string, session bool) (ch string, bob *actor, extra []string, err error) {
	label := "terminal"
	bob = s.bob
	if session {
		label = "session"
		bob = s.bob.in("bob-" + what + "-" + s.tag)
		extra = []string{"--to", s.bob.user} // a session wakes on what is addressed to it
	}

	ch = s.name(what + "-" + label)
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return "", nil, nil, err
	}

	return ch, bob, extra, s.join(ctx, bob, ch, id)
}

// drain runs waits on ch until one is quiet, counting what they print.
func (s *suite) drain(ctx context.Context, bob *actor, ch string, l ledger) error {
	for i := 0; i < 30; i++ {
		r := bob.run(ctx, 40*time.Second, "wait", ch, "--timeout", "4s")
		if !r.ok() {
			return r.failed()
		}

		ps := parsePosts(r.out)
		l.printed(ps)
		if err := takeHeld(bob, l); err != nil {
			return err
		}

		if len(ps) == 0 {
			return nil
		}
	}

	return errors.New("the drain never went quiet")
}

// killMidflight kills bob's wait at a random offset after each post is
// sent: before it lands, while the wait is waking, or after it printed.
func (s *suite) killMidflight(session bool, rounds int) func(context.Context) error {
	return func(ctx context.Context) error {
		ch, bob, extra, err := s.killer(ctx, "kill", session)
		if err != nil {
			return err
		}

		seed := uint64(time.Now().UnixNano())
		rng := rand.New(rand.NewPCG(seed, 0))
		l := ledger{}
		var want, offsets []string
		killed := 0
		for i := 0; i < rounds; i++ {
			wt, err := bob.startWait(ch, "--timeout", "90s")
			if err != nil {
				return err
			}

			time.Sleep(2500 * time.Millisecond)
			text := fmt.Sprintf("k%02d-%s", i, s.tag)
			want = append(want, text)
			sent := make(chan error, 1)
			go func() { sent <- s.post(ctx, s.alice, ch, text, extra...) }()
			// A doorbell wake prints within tens of milliseconds of the
			// post being sent (measured: most waits had exited 35 ms
			// after it), so the offsets span that window.
			off := time.Duration(rng.IntN(60)) * time.Millisecond
			time.Sleep(off)
			alive := wt.running()
			wt.kill()
			if err := <-sent; err != nil {
				return err
			}

			ps := parsePosts(wt.res.out)
			l.printed(ps)
			if err := takeHeld(bob, l); err != nil {
				return err
			}

			state := "exited first"
			if alive {
				state = "killed"
				killed++
			}

			offsets = append(offsets, fmt.Sprintf("%s+%s:%s/%d", text[:3], off, state, len(ps)))
		}

		if err := s.drain(ctx, bob, ch, l); err != nil {
			return err
		}

		s.w.log.note(fmt.Sprintf("kill offsets (seed %d): %s", seed, strings.Join(offsets, " ")))
		if killed == 0 {
			return fmt.Errorf("every wait had exited before its kill (seed %d): nothing was killed mid-flight", seed)
		}

		if err := s.judge(want, l, session); err != nil {
			return fmt.Errorf("%w (seed %d)", err, seed)
		}

		return s.atHead(ctx, bob, ch)
	}
}

// killBlockedPrint holds a wait inside its print: bob's wait writes to a
// pipe that is already full and that nobody reads, so it blocks in
// printWake. Then it is killed, as a host kills a background task. A
// session's wait has saved its cursor by then (wait.json positions) and
// holds the posts in delivering.jsonl; a terminal's has claimed them into
// its wake file and prints from there (blockedHeld), so the next wait
// prints the posts.
func (s *suite) killBlockedPrint(session bool) func(context.Context) error {
	return func(ctx context.Context) error {
		ch, bob, extra, err := s.killer(ctx, "block", session)
		if err != nil {
			return err
		}

		pr, pw, err := os.Pipe()
		if err != nil {
			return err
		}
		defer pr.Close()

		filled, err := fillPipe(pw)
		if err != nil {
			return err
		}

		wt, err := bob.startWaitTo(pw, false, ch, "--timeout", "90s")
		if err != nil {
			return err
		}
		defer wt.kill()

		time.Sleep(settle)
		text := s.text("blocked")
		if err := s.post(ctx, s.alice, ch, text, extra...); err != nil {
			return err
		}

		if session {
			err = waitCommitted(bob, ch, 1, 20*time.Second)
		} else {
			err = s.blockedHeld(ctx, bob, ch, 20*time.Second)
		}

		if err != nil {
			return err
		}

		if !wt.running() {
			return errors.New("the wait exited although its stdout was full: the window was not held open")
		}

		wt.kill()
		out, _ := io.ReadAll(pr)
		l := ledger{}
		killed := parsePosts(string(out[min(filled, len(out)):]))
		l.printed(killed)
		if err := takeHeld(bob, l); err != nil {
			return err
		}

		if !session {
			if len(killed) > 0 {
				return fmt.Errorf("the killed wait's pipe held %q: it was not blocked in its print", texts(killed))
			}

			// The cursor stayed, so the next waits print the post.
			return s.printedOnceAfter(ctx, bob, ch, text, l)
		}

		if err := s.noWake(ctx, bob, 5*time.Second, ch); err != nil {
			return fmt.Errorf("after the kill: %w", err)
		}

		return s.judge([]string{text}, l, session)
	}
}

// printedOnceAfter drains bob's waits on ch after a kill: the post must
// come back exactly once (the killed wait printed none of it), and bob's
// cursor ends at the head.
func (s *suite) printedOnceAfter(ctx context.Context, bob *actor, ch, text string, l ledger) error {
	if err := s.drain(ctx, bob, ch, l); err != nil {
		return fmt.Errorf("after the kill: %w", err)
	}

	if err := s.judge([]string{text}, l, false); err != nil {
		return err
	}

	if n := l.of(text).printed; n != 1 {
		return fmt.Errorf("the post was printed %d times after a kill that printed none of it, want 1", n)
	}

	return s.atHead(ctx, bob, ch)
}

// blockedHeld waits until bob's terminal wait holds the post it claimed in
// a wake file (wake.*) while its print is blocked: the post is
// in the log (head >= 1) and the only copy outside it is that file, which
// the kill must not lose.
func (s *suite) blockedHeld(ctx context.Context, bob *actor, ch string, limit time.Duration) error {
	head, err := s.head(ctx, ch)
	if err != nil {
		return err
	}

	if head < 1 {
		return fmt.Errorf("%s has no post (head @%d): there is nothing in flight to kill", ch, head)
	}

	return wakeTaken(bob, limit)
}

// killBlockedServed: bob's terminal wait is not the poller. A session of
// bob's waits first and holds the identity poller lock, so it reads for the
// terminal too: it hands the terminal the post in the terminal's wake file
// and moves the terminal's cursor, and the terminal prints from that file
// (takeDelivery, pkg/plugin/wait.go). The session follows another channel
// only: a post on a channel a session here follows is the session's to
// handle, and the terminal skips it (the machine cursor is shared). The
// terminal's stdout is full, so its print blocks with the wake taken
// (wake.*). Then it is killed; the wake file must survive for the
// next wait.
func (s *suite) killBlockedServed(ctx context.Context) error {
	ch := s.name("served-terminal")
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return err
	}

	own := s.name("served-poller")
	ownID, err := s.create(ctx, own, s.bob)
	if err != nil {
		return err
	}

	bob, poller := s.bob, s.bob.in("bob-poller-"+s.tag)
	if err := s.join(ctx, bob, ch, id); err != nil {
		return err
	}

	if err := s.join(ctx, poller, own, ownID); err != nil {
		return err
	}

	pw0, err := poller.startWait(own, "--timeout", "90s")
	if err != nil {
		return err
	}
	defer pw0.kill()

	time.Sleep(settle)
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()

	filled, err := fillPipe(pw)
	if err != nil {
		return err
	}

	wt, err := bob.startWaitTo(pw, false, ch, "--timeout", "90s")
	if err != nil {
		return err
	}
	defer wt.kill()

	time.Sleep(settle)
	text := s.text("served")
	if err := s.post(ctx, s.alice, ch, text); err != nil {
		return err
	}

	if err := wakeTaken(bob, 20*time.Second); err != nil {
		return err
	}

	if !wt.running() {
		return errors.New("the terminal wait exited although its stdout was full: the window was not held open")
	}

	if !pw0.running() {
		return fmt.Errorf("the session's wait exited (%s): it was not left serving as the poller", firstLines(pw0.res.out, 2))
	}

	wt.kill()
	pw0.kill()
	out, _ := io.ReadAll(pr)
	l := ledger{}
	killed := parsePosts(string(out[min(filled, len(out)):]))
	if len(killed) > 0 {
		return fmt.Errorf("the killed wait's pipe held %q: it was not blocked in its print", texts(killed))
	}

	return s.printedOnceAfter(ctx, bob, ch, text, l)
}

// wakeTaken waits until bob's terminal wait has taken a wake handed to it
// and is still holding it: a wake file (wake.q.*, wake.held.*, or an
// older parley's wake.taking*) in its state directory for two seconds
// running. Listed, not globbed: the state directory may hold glob
// characters.
func wakeTaken(bob *actor, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	var since time.Time
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		if !holdsWake(bob.stateDir()) {
			since = time.Time{}
			continue
		}

		if since.IsZero() {
			since = time.Now()
		}

		if time.Since(since) >= 2*time.Second {
			return nil
		}
	}

	return fmt.Errorf("bob's terminal wait never held a wake file (%s/wake.*): the poller did not hand it the post, or it did not keep it while printing", bob.stateDir())
}

// fillPipe writes newlines into w until it would block, so the next write
// blocks. Newlines keep the reader's line parse clean.
func fillPipe(w *os.File) (int, error) {
	buf := []byte(strings.Repeat("\n", 4096))
	total := 0
	if err := w.SetWriteDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		return 0, fmt.Errorf("pipe deadline: %w", err)
	}

	for {
		n, err := w.Write(buf)
		total += n
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return total, w.SetWriteDeadline(time.Time{})
		}

		if err != nil {
			return total, err
		}
	}
}

// waitCommitted polls bob's wait.json until its saved position on ch
// reaches pos: the cursor has moved past the post.
func waitCommitted(bob *actor, ch string, pos int64, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	path := filepath.Join(bob.stateDir(), "wait.json")
	for time.Now().Before(deadline) {
		var st struct {
			Positions map[string]int64 `json:"positions"`
		}
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &st) == nil && st.Positions[ch] >= pos {
			return nil
		}

		time.Sleep(100 * time.Millisecond)
	}

	return fmt.Errorf("bob's wait never saved a position >= %d on %s (%s)", pos, ch, path)
}

// ---- what wakes a session ----------------------------------------------

// sessionWakes: in an agent session a plain comment is kept, not woken
// on; an unaddressed question wakes (holdsTurn); so does @everyone.
func (s *suite) sessionWakes(ctx context.Context) error {
	sid := "bob-q-" + s.tag
	bob := s.bob.in(sid)
	id, err := s.create(ctx, s.name("asks"), s.bob)
	if err != nil {
		return err
	}

	ch := s.name("asks")
	if err := s.join(ctx, bob, ch, id); err != nil {
		return err
	}

	c1, q1, e1 := s.text("plain"), s.text("question"), "@everyone "+s.text("all")
	wt, err := bob.startWait(ch, "--timeout", "90s")
	if err != nil {
		return err
	}
	defer wt.kill()

	time.Sleep(settle)
	if err := s.post(ctx, s.alice, ch, c1); err != nil {
		return err
	}

	time.Sleep(quiet)
	if !wt.running() {
		return fmt.Errorf("a plain comment woke bob's session: %s", firstLines(wt.res.out, 3))
	}

	if err := s.post(ctx, s.alice, ch, q1, "--kind", "question"); err != nil {
		return err
	}

	r, err := wt.finish(wakeLimit)
	if err != nil {
		return err
	}

	ps := parsePosts(r.out)
	if err := wantPosts(ps, q1); err != nil {
		return fmt.Errorf("unaddressed question: %w", err)
	}

	if ps[0].kind != "post.question" || ps[0].to != "" {
		return fmt.Errorf("woke with %s to=%q, want an unaddressed post.question", ps[0].kind, ps[0].to)
	}

	kept, _ := os.ReadFile(filepath.Join(bob.stateDir(), "context.jsonl"))
	if !strings.Contains(string(kept), c1) {
		return errors.New("the plain comment is not in bob's kept context: missed, not held back")
	}

	ps, _, err = s.wake(bob, func() error { return s.post(ctx, s.alice, ch, e1) }, ch)
	if err != nil {
		return fmt.Errorf("@everyone: %w", err)
	}

	if err := wantPosts(ps, e1); err != nil {
		return fmt.Errorf("@everyone: %w", err)
	}

	if ps[0].to != "everyone" {
		return fmt.Errorf("@everyone woke with to=%q, want to=everyone", ps[0].to)
	}

	return nil
}

// ---- enforced isolation ------------------------------------------------

// sandboxed proves the sandbox, with a probe run inside it exactly as
// parley is: a connect to a non-loopback address is denied (macOS: EPERM)
// or has no route (Linux: an empty namespace), never merely slow; loopback
// works; a write to a guarded path never lands; the real ~/.statefs-ai
// cannot be listed.
func (s *suite) sandboxed(realHome string) func(context.Context) error {
	return func(ctx context.Context) error {
		b := s.w.box
		if b.kind == "off" {
			return skip("-sandbox off: isolation rests on the proxy alone")
		}

		_, trapPort, _ := strings.Cut(s.w.trap.addr, ":")
		real := filepath.Join(realHome, ".statefs-ai")
		outside, loop := "dial:192.0.2.1:443", "dial:127.0.0.1:"+trapPort
		write, list := "write:"+b.decoy, "list:"+real
		got, err := s.w.probe(ctx, outside, loop, write, list)
		if err != nil {
			return err
		}

		wantOut := "denied"
		if b.kind == "netns" {
			wantOut = "unreachable"
		}

		if c := strings.Fields(got[outside] + " ?")[0]; c != wantOut {
			return fmt.Errorf("a connect to 192.0.2.1:443 inside the sandbox was %q, want %s", got[outside], wantOut)
		}

		if !strings.HasPrefix(got[loop], "ok") {
			return fmt.Errorf("loopback inside the sandbox: %q", got[loop])
		}

		if _, err := os.Stat(filepath.Join(b.decoy, "probe")); err == nil {
			return errors.New("a write to a guarded path reached the disk")
		}

		if b.kind == "macos" && !strings.HasPrefix(got[write], "denied") {
			return fmt.Errorf("a write to a guarded path was %q, want denied", got[write])
		}

		entries, _ := os.ReadDir(real)
		if !strings.HasPrefix(got[list], "denied") && !(strings.HasPrefix(got[list], "ok 0 entries") && len(entries) > 0) {
			return fmt.Errorf("listing the real %s inside the sandbox gave %q", real, got[list])
		}

		return nil
	}
}

// unproxied: the same parley with the proxy and STATEFS_AI_APP taken
// away. Inside the sandbox nothing gets out and the trap sees nothing from
// it.
func (s *suite) unproxied(ctx context.Context) error {
	if s.w.box.kind == "off" {
		return skip("-sandbox off: without the proxy nothing would stop it")
	}

	before := s.w.trap.total()
	bob := s.bob.with("-HTTP_PROXY", "-HTTPS_PROXY", "-http_proxy", "-https_proxy", "-STATEFS_AI_APP")
	r := bob.run(ctx, 40*time.Second, "wait", "--timeout", "6s")
	if !r.ok() {
		return r.failed()
	}

	// Every policy, the env recipe's open one included, dials names under
	// .localhost at 127.0.0.1 itself (RFC 6761, netfence.PinnedLoopback),
	// never asking DNS, so without the proxy the wait reads the demo
	// directly over loopback, which the sandbox allows. What it must not
	// do is reach anything else: the trap sees nothing.
	want := "still listening after 6s, no new posts."

	if !strings.HasPrefix(r.out, want) {
		return fmt.Errorf("without the proxy the wait said %q; want it to start %q", firstLines(r.out, 2), want)
	}

	if after := s.w.trap.total(); after != before {
		return fmt.Errorf("the trap saw %d requests from a parley with no proxy set", after-before)
	}

	return nil
}

// holdsWake says dir holds a wake file waiting to be, or being, printed.
func holdsWake(dir string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "wake.") || e.Name() == "wake" {
			return true
		}
	}

	return false
}
