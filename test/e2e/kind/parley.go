package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// buildParley compiles ./cmd/parley from repo into dir. It never installs
// it: the binary on PATH and in the Claude plugin directory serve live
// sessions and are not touched.
func buildParley(ctx context.Context, repo, dir string) (string, error) {
	bin := filepath.Join(dir, "parley")
	cmd := exec.CommandContext(ctx, "go", "build", "-mod=vendor", "-o", bin, "./cmd/parley")
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go build: %v\n%s", err, out)
	}

	return bin, nil
}

// world is what every actor shares: the binary, the throwaway root, the
// trap and the mode.
type world struct {
	bin       string
	root      string // throwaway; HOME is <root>/home
	trap      *trap
	directory string
	tenant    string
	mode      string // env | profile
	auth      string // enroll | oidc
	issuer    string // the demo's identity provider (auth oidc)
	box       *sandbox

	mu    sync.Mutex
	waits map[*waiter]bool // waits this harness started, and only those
	log   *transcript
}

// home is the throwaway HOME every parley process runs under.
func (w *world) home() string { return filepath.Join(w.root, "home") }

// actor is one identity with its own config, data dir and key file.
type actor struct {
	w    *world
	name string
	// user is the directory's username for this actor: name when it
	// enrolled a key, the seat the directory gave its sign-in (demo.<name>
	// on the demo) under -auth oidc. Grants, speakers and addresses use it.
	user string
	dir  string
	// extra environment for every command (PARLEY_SESSION, overrides).
	extra []string
}

func (w *world) newActor(name string) (*actor, error) {
	a := &actor{w: w, name: name, user: name, dir: filepath.Join(w.root, name)}
	return a, os.MkdirAll(filepath.Join(a.dir, "data"), 0o700)
}

// keyFile is the identity file the env recipe points at.
func (a *actor) keyFile() string { return filepath.Join(a.dir, "identity") }

// dataDir is where parley keeps this actor's subscriptions and spool:
// STATEFS_AI_DATA in env mode, the profile's data directory otherwise
// (pkg/profile PathsFor: <PARLEY_HOME>/profiles/<name>/data).
func (a *actor) dataDir() string {
	if a.w.mode == "profile" {
		return filepath.Join(a.dir, "parley-home", "profiles", a.name, "data")
	}

	return filepath.Join(a.dir, "data")
}

// session is the PARLEY_SESSION this actor runs under, "" at a terminal.
func (a *actor) session() string {
	for _, kv := range a.extra {
		if v, ok := strings.CutPrefix(kv, "PARLEY_SESSION="); ok {
			return v
		}
	}

	return ""
}

// stateDir is the session's state directory: wait.json, delivering.jsonl,
// context.jsonl (pkg/plugin/waitstate.go waitDir).
func (a *actor) stateDir() string {
	sid := a.session()
	if sid == "" {
		sid = "_terminal"
	}

	return filepath.Join(a.dataDir(), "subscriptions", ".sessions", sid)
}

// in returns a copy of a that runs every command with session as
// PARLEY_SESSION: an agent session rather than a person at a terminal.
func (a *actor) in(session string) *actor {
	c := *a
	c.extra = append(append([]string{}, a.extra...), "PARLEY_SESSION="+session)
	return &c
}

// with returns a copy of a with more environment (later entries win).
func (a *actor) with(kv ...string) *actor {
	c := *a
	c.extra = append(append([]string{}, a.extra...), kv...)
	return &c
}

// environ is the whole environment of a parley process: nothing is
// inherited from the harness (env -i), so no CLAUDE_*, STATEFS_* or
// PARLEY_* of the session running the harness can leak in.
func (a *actor) environ() []string {
	w := a.w
	env := []string{
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"HOME=" + w.home(),
		"TMPDIR=" + filepath.Join(w.root, "tmp"),
		"LANG=C",
		// The trap resolves the demo's names and refuses everything else.
		"HTTP_PROXY=" + w.trap.URL(), "HTTPS_PROXY=" + w.trap.URL(),
		"http_proxy=" + w.trap.URL(), "https_proxy=" + w.trap.URL(),
		"NO_PROXY=", "no_proxy=",
	}

	switch w.mode {
	case "profile":
		env = append(env,
			"PARLEY_HOME="+filepath.Join(a.dir, "parley-home"),
			"PARLEY_PROFILE="+a.name,
		)
	default:
		env = append(env,
			"STATEFS_AI_CONFIG="+filepath.Join(a.dir, "config.json"),
			"STATEFS_AI_DATA="+a.dataDir(),
			"STATEFS_DIRECTORY="+w.directory,
			"STATEFS_TENANT="+w.tenant,
			"STATEFS_KEY_FILE="+a.keyFile(),
			// A dead loopback port: presence fails fast and backs off.
			"STATEFS_AI_APP=http://127.0.0.1:9",
		)
	}

	return mergeEnv(env, a.extra)
}

// mergeEnv applies over to base; "KEY=" with no value and a leading "-"
// ("-KEY") removes KEY.
func mergeEnv(base, over []string) []string {
	idx := map[string]int{}
	out := append([]string{}, base...)
	for i, kv := range out {
		k, _, _ := strings.Cut(kv, "=")
		idx[k] = i
	}

	for _, kv := range over {
		if k, ok := strings.CutPrefix(kv, "-"); ok {
			if i, ok := idx[k]; ok {
				out[i] = ""
			}
			continue
		}

		k, _, _ := strings.Cut(kv, "=")
		if i, ok := idx[k]; ok {
			out[i] = kv
			continue
		}

		idx[k] = len(out)
		out = append(out, kv)
	}

	kept := out[:0]
	for _, kv := range out {
		if kv != "" {
			kept = append(kept, kv)
		}
	}

	return kept
}

// result is one finished parley command.
type result struct {
	args   []string
	out    string
	err    string
	code   int
	took   time.Duration
	ended  time.Time
	runErr error
}

func (r result) ok() bool { return r.runErr == nil && r.code == 0 }

// both is stdout and stderr together, for messages.
func (r result) both() string { return strings.TrimSpace(r.out + "\n" + r.err) }

// failed describes a command that should have worked.
func (r result) failed() error {
	return fmt.Errorf("`parley %s` exited %d: %s", redactArgs(r.args), r.code, firstLines(r.both(), 6))
}

// run runs one parley command to completion, bounded by limit.
func (a *actor) run(ctx context.Context, limit time.Duration, args ...string) result {
	return a.runInput(ctx, limit, "", args...)
}

func (a *actor) runInput(ctx context.Context, limit time.Duration, stdin string, args ...string) result {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	cmd := a.command(ctx, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}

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

	if ctx.Err() != nil {
		r.runErr = fmt.Errorf("timed out after %s", limit)
	}

	a.w.log.cmd(a.name, r)
	return r
}

// command is parley args... inside the sandbox, with the actor's
// environment and directory.
func (a *actor) command(ctx context.Context, args ...string) *exec.Cmd {
	argv := a.w.box.wrap(append([]string{a.w.bin}, args...))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = a.environ()
	cmd.Dir = a.dir
	return cmd
}

// waiter is a `parley wait` this harness started in the background.
type waiter struct {
	a      *actor
	cmd    *exec.Cmd
	out    string // stdout file; "" when stdout is the caller's
	done   chan struct{}
	res    result
	exited time.Time
}

// startWait starts `parley wait args...` with its stdout in a file (as a
// Claude Code background task has it) and the harness as its parent.
func (a *actor) startWait(args ...string) (*waiter, error) {
	f, err := os.CreateTemp(a.dir, "wait-*.out")
	if err != nil {
		return nil, err
	}

	return a.startWaitTo(f, true, args...)
}

// startWaitTo starts `parley wait args...` writing to stdout. When file is
// true, stdout is a file the result is read back from; otherwise the
// caller owns it (a pipe) and the result's out is empty.
func (a *actor) startWaitTo(stdout *os.File, file bool, args ...string) (*waiter, error) {
	argv := append([]string{"wait"}, args...)
	cmd := a.command(context.Background(), argv...)
	cmd.Stdout = stdout
	var errb bytes.Buffer
	cmd.Stderr = &errb
	start := time.Now()
	if err := cmd.Start(); err != nil {
		stdout.Close()
		return nil, err
	}

	wt := &waiter{a: a, cmd: cmd, done: make(chan struct{})}
	if file {
		wt.out = stdout.Name()
	}

	a.w.track(wt)
	go func() {
		err := cmd.Wait()
		wt.exited = time.Now()
		stdout.Close()
		a.w.untrack(wt)
		var b []byte
		if wt.out != "" {
			b, _ = os.ReadFile(wt.out)
		}

		wt.res = result{args: argv, out: string(b), err: errb.String(), took: time.Since(start), ended: wt.exited}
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

// running is true while the wait has not exited.
func (wt *waiter) running() bool {
	select {
	case <-wt.done:
		return false
	default:
		return true
	}
}

// finish waits up to limit for the wait to exit on its own.
func (wt *waiter) finish(limit time.Duration) (result, error) {
	select {
	case <-wt.done:
		return wt.res, nil
	case <-time.After(limit):
		wt.kill()
		return wt.res, fmt.Errorf("`parley %s` did not exit within %s", strings.Join(wt.res.args, " "), limit)
	}
}

// kill stops this wait (and only this one: its own PID).
func (wt *waiter) kill() {
	if !wt.running() {
		return
	}

	// Process.Kill, not a raw kill(2): once Wait has reaped the process
	// its PID may belong to someone else, and os.Process knows that.
	_ = wt.cmd.Process.Kill()
	<-wt.done
}

func (w *world) track(wt *waiter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.waits[wt] = true
}

func (w *world) untrack(wt *waiter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.waits, wt)
}

// stopOwn kills the waits this harness started that are still running.
// It never looks for other `parley wait` processes: those belong to live
// agent sessions.
func (w *world) stopOwn() {
	w.mu.Lock()
	waits := make([]*waiter, 0, len(w.waits))
	for wt := range w.waits {
		waits = append(waits, wt)
	}
	w.mu.Unlock()
	for _, wt := range waits {
		wt.kill()
	}
}

// postLine is one post as `parley read` and `parley wait` print it.
type postLine struct {
	channel string // [name] prefix on a wake; "" for read
	kind    string
	speaker string
	to      string
	id      string
	pos     int
	text    string
}

// postRe matches formatPost's single-line form, as read prints it and as
// a wake prints it (with the channel and, for work, where it stands):
// "[chan] [question: unanswered, unclaimed] post.question alice to:bob (01J...) @3: text".
var postRe = regexp.MustCompile(`^(?:\[([^\]]+)\] )?(?:\[[^\]]*\] )?(post\.[a-z]+) (.+?)( to:\S+)? \(([0-9A-Z]{26})\) @(\d+): (.*)$`)

// parsePosts reads every single-line post out of output.
func parsePosts(output string) []postLine {
	var out []postLine
	for _, line := range strings.Split(output, "\n") {
		m := postRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}

		var pos int
		fmt.Sscanf(m[6], "%d", &pos)
		out = append(out, postLine{channel: m[1], kind: m[2], speaker: m[3], to: strings.TrimPrefix(strings.TrimSpace(m[4]), "to:"), id: m[5], pos: pos, text: m[7]})
	}

	return out
}

// texts lists the posts' texts in order.
func texts(ps []postLine) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.text
	}

	return out
}

// The secrets a transcript could carry: an enrollment URL's fragment (the
// token), a bare en_/in_ token, which is base64url, and a JWT (an id_token
// or an acting token, should any output ever carry one).
var (
	fragmentRe = regexp.MustCompile(`(/enroll\S*?)#\S+`)
	tokenRe    = regexp.MustCompile(`\b(en|in)_[A-Za-z0-9_-]{16,}`)
	jwtRe      = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
)

// redact blanks the secrets in one string.
func redact(s string) string { return redactArgs([]string{s}) }

// redactArgs prints args with enrollment tokens blanked.
func redactArgs(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		a = fragmentRe.ReplaceAllString(a, "$1#<redacted>")
		a = jwtRe.ReplaceAllString(a, "<jwt>")
		out[i] = tokenRe.ReplaceAllString(a, "<redacted>")
	}

	return strings.Join(out, " ")
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = append(lines[:n], fmt.Sprintf("... (%d more lines)", len(lines)-n))
	}

	return strings.Join(lines, " | ")
}
