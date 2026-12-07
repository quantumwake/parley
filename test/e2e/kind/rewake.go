package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The Claude Code rewake hook, driven without Claude Code. `parley hook
// rewake` is started the way Claude Code starts an asyncRewake hook: the
// hook input on stdin, stderr captured, and the process's environment
// saying it runs under the interactive CLI (CLAUDECODE=1,
// CLAUDE_CODE_ENTRYPOINT=cli). The hook starts `parley listen` itself; the
// listener reads for the session and hands the hook its posts through the
// session's wake files (pkg/plugin/rewake.go). Exit 2 with the posts on
// stderr is the wake Claude Code would deliver.
//
// The listener is a detached child of the hook, so the harness stops it by
// its PID, found by its exact command line (this run's binary, `listen`):
// the binary's path is under this run's throwaway root, so no other
// parley on the machine can match.

// claudeShell is bob in an armed interactive Claude Code session that
// follows a fresh channel, and the post options that wake it there.
func (s *suite) claudeShell(ctx context.Context, what string) (bob *actor, ch string, extra []string, err error) {
	sid := "bob-" + what + "-" + s.tag
	bob = s.bob.in(sid).with("CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "CLAUDE_CODE_SESSION_ID="+sid)
	ch = s.name(what)
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return nil, "", nil, err
	}

	if err := s.join(ctx, bob, ch, id); err != nil {
		return nil, "", nil, err
	}

	// `parley arm` installs the host skills under HOME, by design. They go
	// to a HOME of their own, so throwaway-home still proves that nothing
	// else of parley's lands in HOME.
	skills := filepath.Join(bob.dir, "skills-home")
	if err := os.MkdirAll(skills, 0o700); err != nil {
		return nil, "", nil, err
	}

	if r := bob.with("HOME="+skills).run(ctx, cmdLimit, "arm"); !r.ok() {
		return nil, "", nil, r.failed()
	}

	return bob, ch, []string{"--to", s.bob.user}, nil
}

// runOutsideSeatbelt runs one parley command with stdin, outside the macOS
// sandbox-exec wrapper only, with the same env -i environment (throwaway
// HOME, the trap as its proxy). sandbox-exec refuses to exec the setuid
// /bin/ps, which the SIGTERM path needs to prove the pid is parley's hook
// (pkg/plugin/arm_unix.go waitCommand), so this is how the harness covers
// that path; the sandboxed run covers the ended marker. The Linux
// namespace runs ps, so the wrapper stays there. The trap and the
// real-home and throwaway-home scenarios still see what this command does.
func (a *actor) runOutsideSeatbelt(ctx context.Context, stdin string, args ...string) result {
	if a.w.box.kind != "macos" {
		return a.runInput(ctx, cmdLimit, stdin, args...)
	}

	ctx, cancel := context.WithTimeout(ctx, cmdLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, a.w.bin, args...)
	cmd.Env, cmd.Dir, cmd.Stdin = a.environ(), a.dir, strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	start := time.Now()
	err := cmd.Run()
	r := result{args: args, out: out.String(), err: errb.String(), took: time.Since(start), ended: time.Now()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		r.code, r.runErr = -1, err
	}

	a.w.log.cmd(a.name+" (outside sandbox-exec)", r)
	return r
}

// hookInput is the stdin Claude Code gives a hook for event.
func (a *actor) hookInput(event string, more map[string]any) string {
	in := map[string]any{"hook_event_name": event, "session_id": a.session(), "cwd": a.dir}
	for k, v := range more {
		in[k] = v
	}

	b, _ := json.Marshal(in)
	return string(b)
}

// startHook starts `parley hook rewake` for a's session with its stderr on
// stderr. When file is true stderr is a file the result is read back from
// (res.err); otherwise the caller owns it (a pipe).
func (a *actor) startHook(stderr *os.File, file bool) (*waiter, error) {
	argv := []string{"hook", "rewake"}
	cmd := a.command(context.Background(), argv...)
	cmd.Stdin = strings.NewReader(a.hookInput("Stop", nil))
	cmd.Stderr = stderr
	start := time.Now()
	if err := cmd.Start(); err != nil {
		stderr.Close()
		return nil, err
	}

	wt := &waiter{a: a, cmd: cmd, done: make(chan struct{})}
	a.w.track(wt)
	go func() {
		err := cmd.Wait()
		wt.exited = time.Now()
		stderr.Close()
		a.w.untrack(wt)
		var b []byte
		if file {
			b, _ = os.ReadFile(stderr.Name())
		}

		wt.res = result{args: argv, err: string(b), took: time.Since(start), ended: wt.exited}
		var ee *exec.ExitError
		switch {
		case errors.As(err, &ee):
			wt.res.code = ee.ExitCode()
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				wt.res.runErr = fmt.Errorf("signal: %s", ws.Signal())
			}
		case err != nil:
			wt.res.code, wt.res.runErr = -1, err
		}

		a.w.log.cmd(a.name, wt.res)
		close(wt.done)
	}()

	return wt, nil
}

// startHookFile is startHook with stderr in a file.
func (a *actor) startHookFile() (*waiter, error) {
	f, err := os.CreateTemp(a.dir, "hook-*.err")
	if err != nil {
		return nil, err
	}

	return a.startHook(f, true)
}

// hookWaiting waits until a's session is held by a running rewake hook:
// wait.json names wt's pid as a rewake waiter.
func hookWaiting(a *actor, wt *waiter, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	path := a.stateDir() + "/wait.json"
	for time.Now().Before(deadline) {
		var st struct {
			PID    int  `json:"pid"`
			Rewake bool `json:"rewake"`
		}
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &st) == nil && st.Rewake && st.PID == wt.cmd.Process.Pid {
			return nil
		}

		if !wt.running() {
			return fmt.Errorf("the rewake hook exited %d before it waited: %s", wt.res.code, firstLines(wt.res.err, 4))
		}

		time.Sleep(100 * time.Millisecond)
	}

	return fmt.Errorf("the rewake hook never held the session (%s)", path)
}

// listeners are the PIDs of this run's `parley listen` processes.
func (w *world) listeners() []int {
	out, err := exec.Command("ps", "-axo", "pid=,command=").Output()
	if err != nil {
		return nil
	}

	var pids []int
	for _, line := range strings.Split(string(out), "\n") {
		pid, cmd, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.TrimSpace(cmd) != w.bin+" listen" {
			continue
		}

		if n, err := strconv.Atoi(pid); err == nil {
			pids = append(pids, n)
		}
	}

	return pids
}

// stopListeners ends this run's listeners and waits until they are gone,
// so no later scenario finds one holding the poller lock.
func (w *world) stopListeners() error {
	for _, pid := range w.listeners() {
		_ = terminate(pid)
	}

	deadline := time.Now().Add(10 * time.Second)
	for len(w.listeners()) > 0 {
		if time.Now().After(deadline) {
			return fmt.Errorf("this run's parley listen did not end on SIGTERM: %v", w.listeners())
		}

		time.Sleep(100 * time.Millisecond)
	}

	return nil
}

// woke asserts a hook exited 2 with exactly want on stderr.
func woke(wt *waiter, want ...string) error {
	r, err := wt.finish(wakeLimit)
	if err != nil {
		return err
	}

	if r.code != 2 {
		return fmt.Errorf("the rewake hook exited %d, want 2 (the wake): %s", r.code, firstLines(r.err, 4))
	}

	return wantPosts(parsePosts(r.err), want...)
}

// rewakeHook: an armed session's rewake hook starts the listener, and a
// post addressed to the session wakes it through the listener, once. The
// next hook wakes it for the next post only. A hook sent SIGTERM (how
// Claude Code, `parley disarm` and parley's SessionEnd end it) exits 0
// with nothing written, and the post made after it waits for the next
// hook. parley's SessionEnd hook stops a running rewake hook, so a post
// after /clear is not taken by a hook whose wake Claude Code discards.
func (s *suite) rewakeHook(ctx context.Context) (err error) {
	bob, ch, extra, err := s.claudeShell(ctx, "rewake")
	if err != nil {
		return err
	}
	defer func() {
		if serr := s.w.stopListeners(); err == nil {
			err = serr
		}
	}()

	h, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h.kill()

	if err := hookWaiting(bob, h, 20*time.Second); err != nil {
		return err
	}

	time.Sleep(settle) // the listener the hook started has had its first round
	if len(s.w.listeners()) != 1 {
		return fmt.Errorf("the hook started %d listeners, want 1", len(s.w.listeners()))
	}

	one, two := s.text("rewake-one"), s.text("rewake-two")
	if err := s.post(ctx, s.alice, ch, one, extra...); err != nil {
		return err
	}

	if err := woke(h, one); err != nil {
		return fmt.Errorf("the first post: %w", err)
	}

	h2, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h2.kill()

	if err := hookWaiting(bob, h2, 20*time.Second); err != nil {
		return err
	}

	if err := s.post(ctx, s.alice, ch, two, extra...); err != nil {
		return err
	}

	if err := woke(h2, two); err != nil {
		return fmt.Errorf("the second post: %w", err)
	}

	// SIGTERM: exit 0, nothing on stderr.
	h3, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h3.kill()

	if err := hookWaiting(bob, h3, 20*time.Second); err != nil {
		return err
	}

	_ = h3.cmd.Process.Signal(syscall.SIGTERM)
	r, err := h3.finish(10 * time.Second)
	if err != nil {
		return err
	}

	if r.code != 0 || r.runErr != nil || strings.TrimSpace(r.err) != "" {
		return fmt.Errorf("a hook sent SIGTERM exits 0 quietly; got %d (%v) %q", r.code, r.runErr, firstLines(r.err, 3))
	}

	three := s.text("rewake-after-term")
	if err := s.post(ctx, s.alice, ch, three, extra...); err != nil {
		return err
	}

	// The post made while no hook listened waits for the next one.
	h4, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h4.kill()

	if err := woke(h4, three); err != nil {
		return fmt.Errorf("the post made while no hook listened: %w", err)
	}

	h5, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h5.kill()

	if err := hookWaiting(bob, h5, 20*time.Second); err != nil {
		return err
	}

	// SessionEnd (as at /clear) stops it through the real signal path,
	// which checks the pid's command line is parley's hook.
	end := bob.runOutsideSeatbelt(ctx, bob.hookInput("SessionEnd", map[string]any{"reason": "clear"}), "hook")
	if !end.ok() {
		return end.failed()
	}

	r, err = h5.finish(10 * time.Second)
	if err != nil {
		return fmt.Errorf("SessionEnd did not stop the rewake hook: %w", err)
	}

	if r.code != 0 || strings.TrimSpace(r.err) != "" {
		return fmt.Errorf("the hook SessionEnd stopped exits 0 quietly; got %d %q", r.code, firstLines(r.err, 3))
	}

	four := s.text("rewake-after-end")
	if err := s.post(ctx, s.alice, ch, four, extra...); err != nil {
		return err
	}

	time.Sleep(quiet)
	if holdsWake(bob.stateDir()) {
		return errors.New("after SessionEnd the listener still handed the session a post")
	}

	// The session resumed: its next hook delivers the post, once.
	h6, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h6.kill()

	if err := woke(h6, four); err != nil {
		return fmt.Errorf("after SessionEnd, the resumed session's hook: %w", err)
	}

	// The same, with SessionEnd inside the sandbox. Under sandbox-exec ps
	// cannot run, so no SIGTERM is sent: the ended marker alone must stop
	// the hook, and the failed check is logged.
	h7, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h7.kill()

	if err := hookWaiting(bob, h7, 20*time.Second); err != nil {
		return err
	}

	end = bob.runInput(ctx, cmdLimit, bob.hookInput("SessionEnd", map[string]any{"reason": "clear"}), "hook")
	if !end.ok() {
		return end.failed()
	}

	r, err = h7.finish(10 * time.Second)
	if err != nil {
		return fmt.Errorf("SessionEnd inside the sandbox did not stop the rewake hook: %w", err)
	}

	if r.code != 0 || r.runErr != nil || strings.TrimSpace(r.err) != "" {
		return fmt.Errorf("the hook the ended marker stopped exits 0 quietly; got %d (%v) %q", r.code, r.runErr, firstLines(r.err, 3))
	}

	if s.w.box.kind == "macos" {
		b, _ := os.ReadFile(filepath.Join(bob.dataDir(), "hooks.log"))
		if !strings.Contains(string(b), "not signalled") {
			return errors.New("under sandbox-exec the SessionEnd stop logged no failed ps check: the hook may have been stopped by a signal, not the marker")
		}
	}

	five := s.text("rewake-after-sandboxed-end")
	if err := s.post(ctx, s.alice, ch, five, extra...); err != nil {
		return err
	}

	time.Sleep(quiet)
	if holdsWake(bob.stateDir()) {
		return errors.New("after the sandboxed SessionEnd the listener still handed the session a post")
	}

	h8, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h8.kill()

	if err := woke(h8, five); err != nil {
		return fmt.Errorf("after the sandboxed SessionEnd, the resumed session's hook: %w", err)
	}

	return nil
}

// rewakeKillTaken: the hook is killed outright after it took its wake and
// while its write to stderr is blocked (a full pipe). Its take is left; the
// next hook adopts it once the killed pid is gone and delivers the post
// exactly once (the killed hook wrote none of it).
func (s *suite) rewakeKillTaken(ctx context.Context) (err error) {
	bob, ch, extra, err := s.claudeShell(ctx, "rewake-kill")
	if err != nil {
		return err
	}
	defer func() {
		if serr := s.w.stopListeners(); err == nil {
			err = serr
		}
	}()

	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()

	filled, err := fillPipe(pw)
	if err != nil {
		return err
	}

	h, err := bob.startHook(pw, false)
	if err != nil {
		return err
	}
	defer h.kill()

	if err := hookWaiting(bob, h, 20*time.Second); err != nil {
		return err
	}

	time.Sleep(settle)
	text := s.text("rewake-taken")
	if err := s.post(ctx, s.alice, ch, text, extra...); err != nil {
		return err
	}

	if err := takenBy(bob, h, 30*time.Second); err != nil {
		return err
	}

	h.kill()
	pr.SetReadDeadline(time.Now().Add(time.Second))
	out, _ := io.ReadAll(pr)
	if killed := parsePosts(string(out[min(filled, len(out)):])); len(killed) > 0 {
		return fmt.Errorf("the killed hook's pipe held %q: it was not blocked in its write", texts(killed))
	}

	next, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer next.kill()

	if err := woke(next, text); err != nil {
		return fmt.Errorf("after the kill, the next hook: %w", err)
	}

	return nil
}

// takenBy waits until wt holds a take of its own (wake.taken.<pid>.*) and
// is still running: it took the wake and is blocked writing it.
func takenBy(a *actor, wt *waiter, limit time.Duration) error {
	prefix := "wake.taken." + strconv.Itoa(wt.cmd.Process.Pid) + "."
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(a.stateDir())
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), prefix) {
				time.Sleep(time.Second)
				if !wt.running() {
					return fmt.Errorf("the hook exited %d although its stderr was full", wt.res.code)
				}

				return nil
			}
		}

		time.Sleep(100 * time.Millisecond)
	}

	var names bytes.Buffer
	entries, _ := os.ReadDir(a.stateDir())
	for _, e := range entries {
		names.WriteString(e.Name() + " ")
	}

	return fmt.Errorf("the hook never took a wake (%s holds: %s)", a.stateDir(), names.String())
}

// rewakeClearWindow: /clear with no resume, and a post in the window. The
// hook is held still (SIGSTOP) while the listener hands it a post: the
// claim is made, the session's copy written (wake.q.*), its cursor moved.
// Then the session ends (SessionEnd inside the sandbox: the ended marker)
// and the hook runs on. It must take nothing itself and hand the copy to
// the terminal, whose next `parley wait` prints it once. A resumed hook
// delivers nothing extra, and the terminal's next wait prints it no more.
func (s *suite) rewakeClearWindow(ctx context.Context) (err error) {
	bob, ch, extra, err := s.claudeShell(ctx, "rewake-window")
	if err != nil {
		return err
	}
	defer func() {
		if serr := s.w.stopListeners(); err == nil {
			err = serr
		}
	}()

	h, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h.kill()

	if err := hookWaiting(bob, h, 20*time.Second); err != nil {
		return err
	}

	time.Sleep(settle) // the listener has had its first round
	if err := pause(h.cmd.Process); err != nil {
		return err
	}
	defer resume(h.cmd.Process)

	text := s.text("rewake-window")
	if err := s.post(ctx, s.alice, ch, text, extra...); err != nil {
		return err
	}

	if err := wakeQueued(bob, 20*time.Second); err != nil {
		return err
	}

	end := bob.runInput(ctx, cmdLimit, bob.hookInput("SessionEnd", map[string]any{"reason": "clear"}), "hook")
	if !end.ok() {
		return end.failed()
	}

	if err := resume(h.cmd.Process); err != nil {
		return err
	}

	r, err := h.finish(15 * time.Second)
	if err != nil {
		return fmt.Errorf("the ended hook did not exit: %w", err)
	}

	if r.code != 0 || strings.TrimSpace(r.err) != "" {
		return fmt.Errorf("the ended hook takes nothing itself; got %d %q", r.code, firstLines(r.err, 3))
	}

	if holdsWake(bob.stateDir()) {
		return errors.New("the ended session still holds the copy: it was not handed to the terminal")
	}

	term := s.bob.run(ctx, cmdLimit, "wait", "--timeout", "20s")
	if !term.ok() {
		return term.failed()
	}

	if n := countText(parsePosts(term.out), text); n != 1 || !strings.Contains(term.out, "handed over from session "+bob.session()) {
		return fmt.Errorf("the terminal printed the handed-over post %d times, want once with where it came from: %s", n, firstLines(term.out, 6))
	}

	h2, err := bob.startHookFile()
	if err != nil {
		return err
	}
	defer h2.kill()

	if err := hookWaiting(bob, h2, 20*time.Second); err != nil {
		return err
	}

	time.Sleep(quiet)
	_ = h2.cmd.Process.Signal(syscall.SIGTERM)
	r, err = h2.finish(10 * time.Second)
	if err != nil {
		return err
	}

	if r.code != 0 || strings.TrimSpace(r.err) != "" {
		return fmt.Errorf("the resumed hook delivered something extra: %d %q", r.code, firstLines(r.err, 3))
	}

	again := s.bob.run(ctx, cmdLimit, "wait", "--timeout", "5s")
	if !again.ok() {
		return again.failed()
	}

	if n := countText(parsePosts(again.out), text); n != 0 {
		return fmt.Errorf("the terminal printed the post again (%d)", n)
	}

	return nil
}

// countText counts the posts in ps whose text is text.
func countText(ps []postLine, text string) int {
	n := 0
	for _, p := range ps {
		if p.text == text {
			n++
		}
	}

	return n
}

// wakeQueued waits until a's session holds a delivery the listener wrote
// (wake.q.*): the claim is made and the cursor moved.
func wakeQueued(a *actor, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		entries, _ := os.ReadDir(a.stateDir())
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "wake.q.") {
				return nil
			}
		}

		time.Sleep(100 * time.Millisecond)
	}

	return fmt.Errorf("the listener never handed the held-still hook its post (%s)", a.stateDir())
}
