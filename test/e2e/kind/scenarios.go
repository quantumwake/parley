package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Timings. parley wait polls every 2 s (plugin.WaitPoll); a wake is given
// far longer than that so a slow kind node does not flake a run.
const (
	cmdLimit  = 60 * time.Second
	wakeLimit = 45 * time.Second
	settle    = 3 * time.Second // a wait has finished its first round
	quiet     = 7 * time.Second // three polls with nothing delivered
)

// suite holds the run's shared state: actors and the channels made.
type suite struct {
	w     *world
	d     *demo
	tag   string
	alice *actor
	bob   *actor
	carol *actor

	ch   string // the main channel
	chID string
	ch2  string // the second channel (leave)
	n    int    // concurrent posts in the ordering scenario

	// bell is wait-wakes' post and its window, for the doorbell check.
	bell struct {
		text     string
		from, to time.Time
	}
}

// channel names carry the run tag so runs never collide and a stray file
// in the real HOME would be recognisable.
func (s *suite) name(what string) string { return "e2e-" + s.tag + "-" + what }

// text is a post body unique to this run.
func (s *suite) text(what string) string { return what + "-" + s.tag }

// ---- setup -------------------------------------------------------------

func (s *suite) seats(ctx context.Context) error {
	for _, u := range []string{"alice", "bob", "carol", "dave"} {
		if err := s.d.ensureSeat(ctx, s.w.tenant, u); err != nil {
			return fmt.Errorf("seat %s: %w", u, err)
		}
	}

	return nil
}

// profileReady checks this parley has `parley profile`, and creates one
// per actor with the loopback fence.
func (s *suite) profileReady(ctx context.Context) error {
	if !s.has(ctx, "profile create") {
		return skip("this parley has no `parley profile create` (core/profiles not merged)")
	}

	for _, a := range []*actor{s.alice, s.bob, s.carol} {
		if err := s.makeProfile(ctx, a); err != nil {
			return err
		}
	}

	return nil
}

// makeProfile creates a's profile: the demo directory, the demo tenant,
// and the loopback fence.
func (s *suite) makeProfile(ctx context.Context, a *actor) error {
	args := []string{"profile", "create", a.name, "--directory", s.w.directory, "--tenant", s.w.tenant, "--network", "loopback"}
	if s.w.auth == "oidc" {
		args = append(args, "--auth", "oidc", "--issuer", s.w.issuer, "--client-id", demoClientID, "--flow", "device")
	}

	r := a.run(ctx, cmdLimit, args...)
	if !r.ok() {
		return r.failed()
	}

	return nil
}

// enroll mints a URL for a and redeems it with `parley enroll`, then
// proves the key with whoami.
func (s *suite) enroll(a *actor) func(context.Context) error {
	return func(ctx context.Context) error {
		e, err := s.d.mintEnrollment(ctx, s.w.tenant, a.name, false)
		if err != nil {
			return err
		}

		args := []string{"enroll", e.URL, "--tenant", s.w.tenant}
		if s.w.mode != "profile" {
			args = append(args, "--out", a.keyFile())
		}

		r := a.run(ctx, cmdLimit, args...)
		if !r.ok() {
			return r.failed()
		}

		if !strings.Contains(r.out, "enrolled: "+a.name) || !strings.Contains(r.out, "verified: acting token issued for "+a.name) {
			return fmt.Errorf("enroll printed %q", firstLines(r.out, 4))
		}

		r = a.run(ctx, cmdLimit, "whoami")
		if !r.ok() {
			return r.failed()
		}

		if !strings.Contains(r.out, "identity: "+a.name+"\n") || !strings.Contains(r.out, "directory: "+s.w.directory+"\n") {
			return fmt.Errorf("whoami printed %q", firstLines(r.out, 6))
		}

		return nil
	}
}

// enrollProtected redeems a passphrase-protected URL (what the OSS user
// console mints by default) once parley can send the passphrase.
func (s *suite) enrollProtected(ctx context.Context) error {
	dave, err := s.w.newActor("dave")
	if err != nil {
		return err
	}

	if s.w.mode == "profile" {
		if err := s.makeProfile(ctx, dave); err != nil {
			return err
		}
	}

	help := dave.run(ctx, cmdLimit, "enroll", "--help").both()
	e, err := s.d.mintEnrollment(ctx, s.w.tenant, "dave", true)
	if err != nil {
		return err
	}

	if !e.Protected || e.Passphrase == "" {
		return errors.New("the directory minted an unprotected URL when asked for a passphrase")
	}

	if !strings.Contains(help, "passphrase") {
		// What today's parley does with the default OSS link, recorded so
		// the skip says it rather than guesses it.
		r := dave.run(ctx, cmdLimit, "enroll", e.URL, "--tenant", s.w.tenant, "--out", dave.keyFile())
		return skip("parley enroll has no passphrase option (survey C5); on a protected URL it exits %d: %s", r.code, firstLines(r.err, 1))
	}

	args := []string{"enroll", e.URL, "--tenant", s.w.tenant}
	if s.w.mode != "profile" {
		args = append(args, "--out", dave.keyFile())
	}

	var r result
	switch {
	case strings.Contains(help, "--passphrase-file"):
		r = dave.runInput(ctx, cmdLimit, e.Passphrase+"\n", append(args, "--passphrase-file", "-")...)
	case strings.Contains(help, "passphrase-stdin"):
		r = dave.runInput(ctx, cmdLimit, e.Passphrase+"\n", append(args, "--passphrase-stdin")...)
	case strings.Contains(help, "PARLEY_ENROLL_PASSPHRASE"):
		r = dave.with("PARLEY_ENROLL_PASSPHRASE="+e.Passphrase).run(ctx, cmdLimit, args...)
	default:
		r = dave.runInput(ctx, cmdLimit, e.Passphrase+"\n", args...)
	}

	if !r.ok() {
		return r.failed()
	}

	if w := dave.run(ctx, cmdLimit, "whoami"); !w.ok() || !strings.Contains(w.out, "identity: dave\n") {
		return w.failed()
	}

	return nil
}

// ---- helpers -----------------------------------------------------------

// has reports whether this parley's usage documents `parley <cmd>`.
func (s *suite) has(ctx context.Context, cmd string) bool {
	first, _, _ := strings.Cut(cmd, " ")
	r := s.alice.run(ctx, cmdLimit, first, "--help")
	return strings.Contains(r.out, "  parley "+cmd)
}

func (s *suite) post(ctx context.Context, a *actor, ch, text string, extra ...string) error {
	r := a.run(ctx, cmdLimit, append([]string{"post", ch, "--text", text}, extra...)...)
	if !r.ok() {
		return r.failed()
	}

	return nil
}

// create makes a channel as alice and shares it with each of with.
func (s *suite) create(ctx context.Context, ch string, with ...*actor) (string, error) {
	r := s.alice.run(ctx, cmdLimit, "create", ch)
	if !r.ok() {
		return "", r.failed()
	}

	m := regexp.MustCompile(`^created ` + regexp.QuoteMeta(ch) + ` \(([^)]+)\); you follow it`).FindStringSubmatch(r.out)
	if m == nil {
		return "", fmt.Errorf("create printed %q", firstLines(r.out, 2))
	}

	for _, a := range with {
		g := s.alice.run(ctx, cmdLimit, "grant", ch, "--user", a.user, "--access", "read,write")
		if !g.ok() {
			return "", g.failed()
		}

		if want := fmt.Sprintf("granted %s read,write on %s (%s)", a.user, ch, m[1]); strings.TrimSpace(g.out) != want {
			return "", fmt.Errorf("grant printed %q, want %q", strings.TrimSpace(g.out), want)
		}
	}

	return m[1], nil
}

// join subscribes a to ch and checks the answer.
func (s *suite) join(ctx context.Context, a *actor, ch, id string) error {
	r := a.run(ctx, cmdLimit, "join", ch)
	if !r.ok() {
		return r.failed()
	}

	if !strings.HasPrefix(r.out, fmt.Sprintf("subscribed to %s (%s) in full mode from position ", ch, id)) {
		return fmt.Errorf("join printed %q", firstLines(r.out, 1))
	}

	return nil
}

// wake starts a wait, runs act once it has settled, and returns what the
// wait printed when it woke.
func (s *suite) wake(a *actor, act func() error, waitArgs ...string) ([]postLine, result, error) {
	wt, err := a.startWait(append([]string{"--timeout", "90s"}, waitArgs...)...)
	if err != nil {
		return nil, result{}, err
	}
	defer wt.kill()

	time.Sleep(settle)
	if !wt.running() {
		return nil, wt.res, fmt.Errorf("the wait exited before anything was posted: %s", firstLines(wt.res.both(), 3))
	}

	if err := act(); err != nil {
		return nil, result{}, err
	}

	r, err := wt.finish(wakeLimit)
	if err != nil {
		return nil, r, err
	}

	if r.code != 0 {
		return nil, r, fmt.Errorf("the wait exited %d: %s", r.code, firstLines(r.both(), 3))
	}

	return parsePosts(r.out), r, nil
}

// wantPosts compares what was printed with the texts expected, in order.
func wantPosts(got []postLine, want ...string) error {
	if slices.Equal(texts(got), want) {
		return nil
	}

	return fmt.Errorf("got posts %q, want %q", texts(got), want)
}

// refused asserts a command failed and said every one of want.
func refused(r result, want ...string) error {
	if r.ok() {
		return fmt.Errorf("it succeeded: %q", firstLines(r.out, 2))
	}

	for _, w := range want {
		if !strings.Contains(r.err, w) {
			return fmt.Errorf("exit %d without %q: %q", r.code, w, firstLines(r.err, 2))
		}
	}

	return nil
}

// noWake runs a bounded wait and asserts it ran out with nothing. A quiet
// wait proves nothing unless it read, so it must also have recorded a
// successful round (wait.json last_ok_ms), and each of chans must have
// its cursor at the head: `read --peek` from the cursor finds no rows and
// names the same next position as the log does.
func (s *suite) noWake(ctx context.Context, a *actor, limit time.Duration, chans ...string) error {
	start := time.Now().UnixMilli()
	r := a.run(ctx, limit+30*time.Second, "wait", "--timeout", limit.String())
	if !r.ok() {
		return r.failed()
	}

	if ps := parsePosts(r.out); len(ps) > 0 {
		return fmt.Errorf("a wait that should have been quiet delivered %q", texts(ps))
	}

	if want := "still listening after " + limit.String() + ", no new posts."; !strings.HasPrefix(r.out, want) {
		return fmt.Errorf("the quiet wait printed %q, want it to start %q", firstLines(r.out, 2), want)
	}

	var st struct {
		LastOkMs int64 `json:"last_ok_ms"`
	}
	b, err := os.ReadFile(filepath.Join(a.stateDir(), "wait.json"))
	if err != nil || json.Unmarshal(b, &st) != nil || st.LastOkMs < start {
		return fmt.Errorf("the quiet wait recorded no successful read since it started (wait.json: %v, last_ok_ms %d, started %d)", err, st.LastOkMs, start)
	}

	for _, ch := range chans {
		if err := s.atHead(ctx, a, ch); err != nil {
			return err
		}
	}

	return nil
}

// head is the next position of ch's log, as alice (the owner) reads it.
func (s *suite) head(ctx context.Context, ch string) (int, error) {
	r := s.alice.run(ctx, cmdLimit, "read", ch, "--from", "0", "--peek")
	if !r.ok() {
		return 0, r.failed()
	}

	m := regexp.MustCompile(`next position (\d+)\s*$`).FindStringSubmatch(strings.TrimSpace(r.out))
	if m == nil {
		return 0, fmt.Errorf("read --peek printed no next position: %q", firstLines(r.out, 2))
	}

	n, _ := strconv.Atoi(m[1])
	return n, nil
}

// atHead asserts a's cursor on ch is the log's head.
func (s *suite) atHead(ctx context.Context, a *actor, ch string) error {
	h, err := s.head(ctx, ch)
	if err != nil {
		return err
	}

	r := a.run(ctx, cmdLimit, "read", ch, "--peek")
	if !r.ok() {
		return r.failed()
	}

	if want := fmt.Sprintf("0 rows (peek: cursor unchanged); next position %d", h); len(parsePosts(r.out)) > 0 || !strings.Contains(r.out, want) {
		return fmt.Errorf("%s's cursor on %s is not at the head @%d: %q", a.name, ch, h, firstLines(r.out, 3))
	}

	return nil
}

// ---- scenarios ---------------------------------------------------------

// channelCreate: alice creates a channel, follows it, and owns it.
func (s *suite) channelCreate(ctx context.Context) error {
	s.ch = s.name("main")
	id, err := s.create(ctx, s.ch)
	if err != nil {
		return err
	}

	s.chID = id
	r := s.alice.run(ctx, cmdLimit, "list", "--q", s.ch)
	if !r.ok() {
		return r.failed()
	}

	if !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(s.ch) + `\s+owner\s+full\s`).MatchString(r.out) {
		return fmt.Errorf("list does not show %s as owner/full: %q", s.ch, firstLines(r.out, 4))
	}

	return nil
}

// postRead: alice posts; alice shares with bob; bob joins and reads it.
func (s *suite) postRead(ctx context.Context) error {
	t1 := s.text("hello")
	if err := s.post(ctx, s.alice, s.ch, t1); err != nil {
		return err
	}

	g := s.alice.run(ctx, cmdLimit, "grant", s.ch, "--user", s.bob.user, "--access", "read,write")
	if !g.ok() {
		return g.failed()
	}

	if err := s.join(ctx, s.bob, s.ch, s.chID); err != nil {
		return err
	}

	r := s.bob.run(ctx, cmdLimit, "read", s.ch, "--from", "0")
	if !r.ok() {
		return r.failed()
	}

	ps := parsePosts(r.out)
	if err := wantPosts(ps, t1); err != nil {
		return err
	}

	if p := ps[0]; p.kind != "post.comment" || p.speaker != s.alice.user || p.pos != 0 {
		return fmt.Errorf("bob read %+v, want post.comment by alice at @0", p)
	}

	if !strings.Contains(r.out, "1 new rows; next position 1") {
		return fmt.Errorf("read footer: %q", firstLines(r.out, 3))
	}

	return nil
}

// waitWakes: bob, at a terminal, waits; alice's next post wakes him with
// that post's content.
func (s *suite) waitWakes(ctx context.Context) error {
	t2 := s.text("wake")
	var from time.Time
	ps, r, err := s.wake(s.bob, func() error {
		from = time.Now()
		return s.post(ctx, s.alice, s.ch, t2)
	})
	if err != nil {
		return err
	}

	s.bell.text, s.bell.from, s.bell.to = t2, from, r.ended

	if err := wantPosts(ps, t2); err != nil {
		return err
	}

	if ps[0].channel != s.ch || ps[0].speaker != s.alice.user {
		return fmt.Errorf("woke with %+v, want [%s] from alice", ps[0], s.ch)
	}

	if !strings.Contains(r.out, "1 new posts.") {
		return fmt.Errorf("wake footer: %q", firstLines(r.out, 3))
	}

	return nil
}

// doorbell: wait-wakes was rung, not polled. Its wait held the member's
// event tail open through the trap (on by default since 2026-10-13,
// pkg/plugin/doorbell.go), the tail was answered 200, and a rows frame
// carrying the post flowed after the post was sent and before the wait
// exited. A broken tail that leaves the wake to the 2 s poll fails here.
func (s *suite) doorbell(context.Context) error {
	if s.bell.text == "" {
		return errors.New("wait-wakes did not record a wake to check")
	}

	at, ok, opened, ok200 := s.w.trap.rang(s.bell.text, s.bell.from, s.bell.to)
	switch {
	case opened == 0:
		return errors.New("no wait opened an event tail (GET .../events); every wake came from the 2 s poll")
	case ok200 == 0:
		return fmt.Errorf("%d event tails were opened and none was answered 200", opened)
	case !ok:
		return fmt.Errorf("no rows frame carrying %q reached the wait between the post and its exit (%d tails, %d answered 200): the wake came from the poll", s.bell.text, opened, ok200)
	}

	s.w.log.note(fmt.Sprintf("doorbell: rows frame %s after the post, wait exited %s after it", at.Sub(s.bell.from).Round(time.Millisecond), s.bell.to.Sub(at).Round(time.Millisecond)))
	return nil
}

// addressedSession pins today's addressing rule for an agent session
// (holdsTurn, pkg/plugin/shared.go): a comment addressed only to alice
// does not wake bob's session; it is kept as context for his next turn.
// The next post addressed to bob does wake it, with only that post.
func (s *suite) addressedSession(ctx context.Context) error {
	sid := "bob-session-" + s.tag
	bob := s.bob.in(sid)
	if err := s.join(ctx, bob, s.ch, s.chID); err != nil {
		return err
	}

	t3, t4 := s.text("for-alice"), s.text("for-bob")
	wt, err := bob.startWait("--timeout", "90s")
	if err != nil {
		return err
	}
	defer wt.kill()

	time.Sleep(settle)
	if err := s.post(ctx, s.alice, s.ch, t3, "--to", s.alice.user); err != nil {
		return err
	}

	time.Sleep(quiet)
	if !wt.running() {
		return fmt.Errorf("a post addressed only to alice woke bob's session: %s", firstLines(wt.res.out, 3))
	}

	if err := s.post(ctx, s.alice, s.ch, t4, "--to", s.bob.user); err != nil {
		return err
	}

	r, err := wt.finish(wakeLimit)
	if err != nil {
		return err
	}

	if !r.ok() {
		return fmt.Errorf("the session's wait exited %d (%v): %s", r.code, r.runErr, firstLines(r.both(), 3))
	}

	ps := parsePosts(r.out)
	if err := wantPosts(ps, t4); err != nil {
		return err
	}

	if ps[0].to != s.bob.user {
		return fmt.Errorf("woke with to=%q, want to=%s", ps[0].to, s.bob.user)
	}

	// Seen, not missed: the alice-only post is kept for the next turn.
	kept, _ := os.ReadFile(filepath.Join(bob.stateDir(), "context.jsonl"))
	if !strings.Contains(string(kept), t3) {
		return fmt.Errorf("the post to alice is not in bob's kept context (%d bytes): it was missed, not held back", len(kept))
	}

	return nil
}

// addressedTerminal pins the other half of the rule: a person at a
// terminal (no session) is woken by every post from someone else, even
// one addressed to alice. The terminal reads the machine record, whose
// cursor is the furthest any session has read (session.go, saveSub), so
// the session's wake above already moved it past both posts.
func (s *suite) addressedTerminal(ctx context.Context) error {
	h, err := s.head(ctx, s.ch)
	if err != nil {
		return err
	}

	r := s.bob.run(ctx, cmdLimit, "read", s.ch)
	if !r.ok() {
		return r.failed()
	}

	if ps := parsePosts(r.out); len(ps) > 0 || !strings.Contains(r.out, fmt.Sprintf("0 new rows; next position %d", h)) {
		return fmt.Errorf("the terminal, after the session read to the head @%d, read %q: %q", h, texts(ps), firstLines(r.out, 3))
	}

	t5 := s.text("for-alice-2")
	ps, _, err := s.wake(s.bob, func() error { return s.post(ctx, s.alice, s.ch, t5, "--to", s.alice.user) })
	if err != nil {
		return err
	}

	if err := wantPosts(ps, t5); err != nil {
		return err
	}

	if ps[0].to != s.alice.user {
		return fmt.Errorf("woke with to=%q, want to=%s", ps[0].to, s.alice.user)
	}

	return nil
}

// leave: bob follows a second channel and leaves the first; posts to the
// first no longer reach him, posts to the second still do.
func (s *suite) leave(ctx context.Context) error {
	s.ch2 = s.name("side")
	id2, err := s.create(ctx, s.ch2, s.bob)
	if err != nil {
		return err
	}

	if err := s.join(ctx, s.bob, s.ch2, id2); err != nil {
		return err
	}

	r := s.bob.run(ctx, cmdLimit, "leave", s.ch)
	if !r.ok() {
		return r.failed()
	}

	if strings.TrimSpace(r.out) != "left "+s.ch {
		return fmt.Errorf("leave printed %q", strings.TrimSpace(r.out))
	}

	t6 := s.text("after-leave")
	if err := s.post(ctx, s.alice, s.ch, t6); err != nil {
		return err
	}

	if err := s.noWake(ctx, s.bob, 8*time.Second, s.ch2); err != nil {
		return err
	}

	t7 := s.text("side")
	ps, _, err := s.wake(s.bob, func() error { return s.post(ctx, s.alice, s.ch2, t7) })
	if err != nil {
		return err
	}

	if err := wantPosts(ps, t7); err != nil {
		return err
	}

	if ps[0].channel != s.ch2 {
		return fmt.Errorf("woke on [%s], want [%s]", ps[0].channel, s.ch2)
	}

	return nil
}

// grants: carol holds no grant on the main channel and is refused every
// way in; given read only, she reads but still may not post.
func (s *suite) grants(ctx context.Context) error {
	// By name the channel is not even found: the directory lists only
	// what the caller may read.
	if err := refused(s.carol.run(ctx, cmdLimit, "join", s.ch), fmt.Sprintf("no shared conversation named %q in the tenant", s.ch)); err != nil {
		return fmt.Errorf("join without a grant: %w", err)
	}

	// By id, the member refuses the ticket.
	if err := refused(s.carol.run(ctx, cmdLimit, "read", s.chID, "--from", "0", "--peek"), "HTTP 403", "no grant covers read"); err != nil {
		return fmt.Errorf("read without a grant: %w", err)
	}

	sneak := s.text("carol-sneak")
	if err := refused(s.carol.run(ctx, cmdLimit, "post", s.chID, "--text", sneak), "HTTP 403", "no grant covers write"); err != nil {
		return fmt.Errorf("post without a grant: %w", err)
	}

	g := s.alice.run(ctx, cmdLimit, "grant", s.ch, "--user", s.carol.user, "--access", "read")
	if !g.ok() {
		return g.failed()
	}

	r := s.carol.run(ctx, cmdLimit, "read", s.chID, "--from", "0", "--peek")
	if !r.ok() {
		return fmt.Errorf("carol, granted read, could not read: %w", r.failed())
	}

	if ps := parsePosts(r.out); len(ps) == 0 || ps[0].text != s.text("hello") {
		return fmt.Errorf("carol, granted read, read %q", texts(ps))
	}

	sneak2 := s.text("carol-read-only")
	if err := refused(s.carol.run(ctx, cmdLimit, "post", s.chID, "--text", sneak2), "HTTP 403", "no grant covers write"); err != nil {
		return fmt.Errorf("post with a read-only grant: %w", err)
	}

	all, err := s.replay(ctx, s.alice, s.ch)
	if err != nil {
		return err
	}

	for _, t := range all {
		if t == sneak || t == sneak2 {
			return fmt.Errorf("a refused post of carol's is in the log: %q", t)
		}
	}

	return nil
}

// resume: posts made while no wait runs are delivered by the next wait,
// in order, once; a wait killed mid-listen loses nothing and repeats
// nothing.
func (s *suite) resume(ctx context.Context) error {
	ch := s.name("resume")
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return err
	}

	if err := s.join(ctx, s.bob, ch, id); err != nil {
		return err
	}

	// bob follows ch2 and ch3 now; only ch3 is posted to below.
	r1, r2, r3 := s.text("r1"), s.text("r2"), s.text("r3")
	for _, t := range []string{r1, r2, r3} {
		if err := s.post(ctx, s.alice, ch, t); err != nil {
			return err
		}
	}

	r := s.bob.run(ctx, wakeLimit, "wait", "--timeout", "30s")
	if !r.ok() {
		return r.failed()
	}

	ps := parsePosts(r.out)
	if err := wantPosts(ps, r1, r2, r3); err != nil {
		return fmt.Errorf("the first wait after three posts: %w", err)
	}

	// Restart: a wait killed while listening, then a post, then a new wait.
	wt, err := s.bob.startWait("--timeout", "90s")
	if err != nil {
		return err
	}

	time.Sleep(settle)
	if !wt.running() {
		return fmt.Errorf("the wait to be killed exited on its own: %s", firstLines(wt.res.out, 3))
	}

	wt.kill()
	r4 := s.text("r4")
	if err := s.post(ctx, s.alice, ch, r4); err != nil {
		return err
	}

	r = s.bob.run(ctx, wakeLimit, "wait", "--timeout", "30s")
	if !r.ok() {
		return r.failed()
	}

	if err := wantPosts(parsePosts(r.out), r4); err != nil {
		return fmt.Errorf("the wait after a killed wait: %w", err)
	}

	return s.noWake(ctx, s.bob, 6*time.Second, ch)
}

// ordering: n concurrent posts reach bob's waits exactly once each, in log
// order, however the wakes split them.
func (s *suite) ordering(ctx context.Context) error {
	ch := s.name("order")
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return err
	}

	if err := s.join(ctx, s.bob, ch, id); err != nil {
		return err
	}

	want := make([]string, s.n)
	for i := range want {
		want[i] = fmt.Sprintf("o%02d-%s", i, s.tag)
	}

	wt, err := s.bob.startWait("--timeout", "90s")
	if err != nil {
		return err
	}
	defer func() { wt.kill() }()

	time.Sleep(settle)
	errs := make([]error, s.n)
	var wg sync.WaitGroup
	for i := range want {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = s.post(ctx, s.alice, ch, want[i])
		}(i)
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("concurrent posts: %w", err)
	}

	var got []postLine
	wakes := 0
	deadline := time.Now().Add(2 * wakeLimit)
	for len(got) < s.n && time.Now().Before(deadline) {
		r, err := wt.finish(wakeLimit)
		if err != nil {
			return err
		}

		ps := parsePosts(r.out)
		if len(ps) == 0 {
			return fmt.Errorf("a wait ended with no posts: %q", firstLines(r.out, 2))
		}

		got = append(got, ps...)
		wakes++
		if len(got) >= s.n {
			break
		}

		if wt, err = s.bob.startWait("--timeout", "90s"); err != nil {
			return err
		}
	}

	seen := map[string]int{}
	for _, p := range got {
		seen[p.text]++
	}

	for _, t := range want {
		if seen[t] != 1 {
			return fmt.Errorf("%s was delivered %d times (got %d posts over %d wakes)", t, seen[t], len(got), wakes)
		}
	}

	if len(got) != s.n {
		return fmt.Errorf("delivered %d posts, want %d", len(got), s.n)
	}

	logOrder, err := s.replay(ctx, s.alice, ch)
	if err != nil {
		return err
	}

	if !slices.Equal(texts(got), logOrder) {
		return fmt.Errorf("delivery order %q differs from log order %q", texts(got), logOrder)
	}

	for i := 1; i < len(got); i++ {
		if got[i].pos <= got[i-1].pos {
			return fmt.Errorf("positions not increasing: @%d then @%d", got[i-1].pos, got[i].pos)
		}
	}

	if err := s.noWake(ctx, s.bob, 6*time.Second, ch); err != nil {
		return fmt.Errorf("after the burst: %w", err)
	}

	s.w.log.note(fmt.Sprintf("%d concurrent posts arrived over %d wakes", s.n, wakes))
	return nil
}

// replay returns the post texts of ch in log order (parley replay --json).
func (s *suite) replay(ctx context.Context, a *actor, ch string) ([]string, error) {
	r := a.run(ctx, cmdLimit, "replay", ch, "--json")
	if !r.ok() {
		return nil, r.failed()
	}

	var out []string
	sc := bufio.NewScanner(strings.NewReader(r.out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e struct {
			Kind    string `json:"kind"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || !strings.HasPrefix(e.Kind, "post.") {
			continue
		}

		out = append(out, e.Content.Text)
	}

	return out, nil
}

// ---- isolation ---------------------------------------------------------

// egress: nothing parley did so far asked for a host outside the demo.
func (s *suite) egress(context.Context) error {
	if refused := s.w.trap.refusedSince(0); len(refused) > 0 {
		return fmt.Errorf("parley tried to leave the demo: %s", strings.Join(refused, "; "))
	}

	s.w.log.note("forwarded to the demo: " + s.w.trap.allowedHosts())
	return nil
}

// trapControl proves two things. With STATEFS_AI_APP unset, an enrolled
// parley sends nothing to statefs.ai: statefs.ai has no default. With it
// set to app.statefs.ai, the env recipe's parley signs in for presence
// there, and the trap must see that request and refuse it: proof that the
// trap is in the path. With a profile (statefs.ai off unless its profile
// names it, loopback fence) nothing may reach the trap at all.
func (s *suite) trapControl(ctx context.Context) error {
	m := s.w.trap.mark()
	r := s.bob.with("-STATEFS_AI_APP").run(ctx, 40*time.Second, "wait", "--timeout", "8s")
	if !r.ok() {
		return r.failed()
	}

	if refused := s.w.trap.refusedSince(m); len(refused) > 0 {
		return fmt.Errorf("with STATEFS_AI_APP unset parley sent requests out to the trap: %s", strings.Join(refused, "; "))
	}

	m = s.w.trap.mark()
	r = s.bob.with("STATEFS_AI_APP=https://app.statefs.ai").run(ctx, 40*time.Second, "wait", "--timeout", "8s")
	if !r.ok() {
		return r.failed()
	}

	refused := s.w.trap.refusedSince(m)
	if s.w.mode == "profile" {
		if len(refused) > 0 {
			return fmt.Errorf("the loopback profile let requests out to the trap: %s", strings.Join(refused, "; "))
		}

		return nil
	}

	if !slices.Contains(refused, "CONNECT app.statefs.ai:443") {
		return fmt.Errorf("with STATEFS_AI_APP=https://app.statefs.ai the trap saw %q; want CONNECT app.statefs.ai:443 (presence): the trap may not be in the path", refused)
	}

	s.w.log.note("trap refused (control): " + strings.Join(refused, "; "))
	return nil
}

// fence: a loopback profile whose directory is not loopback is refused by
// parley itself, before anything reaches the network (or the trap).
func (s *suite) fence(ctx context.Context) error {
	if s.w.mode != "profile" {
		return skip("needs -mode profile (the loopback fence is a profile setting)")
	}

	f, err := s.w.newActor("fence")
	if err != nil {
		return err
	}

	r := f.run(ctx, cmdLimit, "profile", "create", "fence", "--directory", "https://directory.example.com", "--tenant", s.w.tenant, "--network", "loopback")
	m := s.w.trap.mark()
	if r.ok() {
		r = f.run(ctx, cmdLimit, "whoami")
		if r.ok() {
			return errors.New("whoami succeeded against a non-loopback directory in a loopback profile")
		}
	}

	if refused := s.w.trap.refusedSince(m); len(refused) > 0 {
		return fmt.Errorf("the fence let requests out to the trap: %s", strings.Join(refused, "; "))
	}

	return nil
}

// realHome: the real ~/.statefs-ai, ~/.statefs and ~/.parley gained no
// path of this run's. Live agent sessions on this machine keep writing
// there, so other changes are counted, not failed.
func (s *suite) realHome(before listing, home string) func(context.Context) error {
	return func(context.Context) error {
		after, err := listReal(home)
		if err != nil {
			return err
		}

		d := diffListings(before, after)
		marks := []string{s.tag, "alice", "bob", "carol", "dave", "mallory"}
		if ours := d.ours(marks); len(ours) > 0 {
			return fmt.Errorf("this run's paths appeared in the real HOME: %s", strings.Join(ours, ", "))
		}

		for _, p := range append(d.added, d.changed...) {
			if strings.HasPrefix(p, filepath.Join(home, ".statefs")+string(os.PathSeparator)) {
				s.w.log.note("real ~/.statefs changed during the run (not by this run's names): " + p)
			}
		}

		s.w.log.note("real HOME listing: " + d.summary() + " (live sessions write there)")
		return nil
	}
}

// throwawayHome: parley wrote nothing under HOME. Every path the recipe
// names is outside it, so a file here is a path that ignores the recipe
// and, without the HOME override, would have landed in the real HOME.
func (s *suite) throwawayHome(context.Context) error {
	if files := writtenUnder(s.w.home()); len(files) > 0 {
		return fmt.Errorf("parley wrote under HOME despite the recipe: %s", strings.Join(files, ", "))
	}

	return nil
}
