package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/capture"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/spool"
)

// DaemonOptions describe one session's capture daemon.
type DaemonOptions struct {
	SessionID      string
	TranscriptPath string
	CWD            string
	IdleTimeout    time.Duration // exit after the spool has not grown for this long (default 4 h)
}

// quietWindow is how long the transcript must stop growing after a
// SessionEnd before session.end is delivered.
var quietWindow = 1500 * time.Millisecond

// errLocked means another process holds the session's daemon lock.
var errLocked = errors.New("plugin: capture daemon lock is held")

// RunDaemon tails the transcript into the spool and pushes the spool to
// the store. It is the long-lived half of capture; hooks are the
// short-lived half.
//
// One daemon per session, enforced by an exclusive lock the OS releases
// when the process dies. A resumed Claude Code session keeps its session
// id, transcript and spool, so the daemon does not stop at session.end
// while a resume follows it, and after its last session.end it hands the
// session off: it releases the lock, then exits only if no row was spooled
// since. The hooks append their row before they check the lock, so every
// resume is seen either by this daemon or by the one its hook starts.
func RunDaemon(ctx context.Context, env Env, o DaemonOptions) error {
	path, err := runDaemon(ctx, env, o)
	if err != nil || path == "" {
		return err
	}

	// The binary was replaced by a new release. The lock, the relay and the
	// tailers are let go by now, so the new file takes this session over in
	// the same process and resumes from the ack offset (daemons from
	// before 0.3.90 kept the old code for hours).
	fmt.Printf("%s parley was updated (%s); continuing on the new binary\n", time.Now().UTC().Format(time.RFC3339), fromVersion())
	if err := waitExec(path, os.Args, os.Environ()); err != nil {
		// The session's next hook starts a daemon on the new file.
		fmt.Printf("%s could not run the new binary: %v\n", time.Now().UTC().Format(time.RFC3339), err)
	}

	return nil
}

// tooOldRetry is how long a daemon that is too old for its directory waits
// before it tries again.
const tooOldRetry = 5 * time.Minute

// daemonBinaryTick is how often a daemon checks whether its own binary was
// replaced. A check is one stat; `version` runs only when the file changed.
var daemonBinaryTick = 30 * time.Second

// watchDaemonBinary cancels ctx when the daemon's executable is replaced
// by a parley that answers `version`; updated answers that file's path.
// stop ends the watch.
func watchDaemonBinary(ctx context.Context) (_ context.Context, stop context.CancelFunc, updated func() string) {
	ctx, cancel := context.WithCancel(ctx)
	bins := newBinaryWatch()
	tick := daemonBinaryTick // read here: the goroutine outlives a test that sets it
	var mu sync.Mutex
	path := ""
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(tick):
			}

			if _, ok := bins.updated(); ok {
				mu.Lock()
				path = bins.path
				mu.Unlock()
				return
			}
		}
	}()

	return ctx, cancel, func() string {
		mu.Lock()
		defer mu.Unlock()
		return path
	}
}

// runDaemon is RunDaemon up to the hand-over: it answers the new binary's
// path when the daemon stopped because its executable was replaced.
func runDaemon(ctx context.Context, env Env, o DaemonOptions) (string, error) {
	if o.IdleTimeout <= 0 {
		o.IdleTimeout = 4 * time.Hour
	}

	lock, err := lockDaemon(env, o.SessionID, time.Second)
	if errors.Is(err, errLocked) {
		return "", nil // another daemon has this session
	}

	if err != nil {
		return "", err
	}

	defer func() {
		if lock != nil {
			lock.Close()
		}
	}()
	writeDaemonPid(env, o.SessionID)

	st, err := StoreFromEnv(env)
	if err != nil {
		return "", err
	}

	if stop, err := startSessionRelay(ctx, env, o.SessionID, st); err == nil && stop != nil {
		defer stop()
	}

	author := authorOf(env)
	if author == "" {
		author = "anonymous"
	}

	sp := spool.Session{Dir: SpoolDir(env), ID: o.SessionID}
	ctx, stopWatch, updated := watchDaemonBinary(ctx)
	defer stopWatch()
	ctx, cancel := idleContext(ctx, sp.Path(), o.IdleTimeout)
	defer cancel()

	// A daemon started for a resumed session re-reads the transcript from
	// the start; blocks an earlier daemon already spooled are skipped.
	seen := spooledTranscriptIDs(sp)
	var seenMu sync.Mutex // the session's tailer and its subagents' tailers share it
	senv := env
	senv.Session = o.SessionID // the switch is this session's, whatever the process env says
	off := watchRecording(senv, o.CWD)
	ctx, stopAway := stopWhenAway(ctx, off, sp) // the session went to another profile
	defer stopAway()
	emit := func(e capture.Event) error {
		if off.skip(e) {
			return nil // happened while this session's recording was off
		}

		seenMu.Lock()
		defer seenMu.Unlock()
		if _, dup := seen[e.ID]; dup {
			return nil
		}

		seen[e.ID] = struct{}{}
		return sp.Append(e, false)
	}
	tailer := &capture.Tailer{Path: o.TranscriptPath, Author: author, CaptureThinking: env.Thinking, SessionID: o.SessionID, Emit: emit}
	subs := newSubagents(sp, o.TranscriptPath, author, env.Thinking, emit)

	var active activity
	newPusher := func() *capture.Pusher {
		p := &capture.Pusher{
			Store: st, Session: sp, Agent: author, Name: nameFrom(o.CWD, o.SessionID),
			Redact: redactFromEnv(),
			BeforeEnd: func(ctx context.Context) {
				waitQuiet(ctx, o.TranscriptPath, quietWindow, 10*time.Second)
				subs.BeforeEnd(ctx)
			},
			OnBadLine: func(bad *spool.BadLine, qerr error) {
				saved := "kept in " + sp.BadPath()
				if qerr != nil {
					saved = "not kept: " + qerr.Error()
				}

				fmt.Printf("%s skipped unparseable spool line at %d (%d bytes, resuming at %d; %s): %v\n", time.Now().UTC().Format(time.RFC3339), bad.Start, len(bad.Line), bad.Next, saved, bad.Err)
			},
			OnDelivered: func(seq int64, e capture.Event, pos capture.Position) {
				fmt.Printf("%s delivered seq=%d kind=%s pos=%d\n", time.Now().UTC().Format(time.RFC3339), seq, e.Kind, pos)
				active.touch(env, e.TSMs)
			},
		}
		p.OnOpen = func(displayName, id string) {
			NamesPut(env, displayName, id)
			active.opened(displayName)
		}
		return p
	}

	pusher := newPusher()
	backoff := time.Second
	for {
		tailCtx, stopTail := context.WithCancel(ctx)
		tailDone := make(chan error, 1)
		subsDone := make(chan struct{})
		go func() { tailDone <- tailer.Run(tailCtx) }()
		go func() { subs.Run(tailCtx); close(subsDone) }()
		err := pusher.Run(ctx) // returns when a session.end is delivered with nothing after it
		stopTail()
		<-tailDone
		<-subsDone
		if ctx.Err() != nil {
			// Idle, interrupted, or a new binary; what is spooled waits for
			// the next daemon, or for this one on the new file.
			return updated(), nil
		}

		if err != nil {
			// A store error is not the end of the session: retry with a
			// fresh pusher (it reopens and continues seq from the head).
			fmt.Printf("%s push failed, retrying in %s: %v\n", time.Now().UTC().Format(time.RFC3339), backoff, err)
			select {
			case <-ctx.Done():
				return updated(), nil
			case <-time.After(backoff):
			}

			backoff = min(2*backoff, 30*time.Second)
			if clientver.IsTooOld(err) {
				// Too old for the directory: it stays so until parley is
				// updated, and an update replaces this binary, which ends
				// the wait above at once (watchDaemonBinary). The spool
				// keeps every row meanwhile.
				backoff = tooOldRetry
			}

			pusher = newPusher()
			continue
		}

		backoff = time.Second
		// The tailer may have appended final blocks after the push saw
		// session.end; deliver anything still spooled.
		if err := pusher.Once(ctx); err != nil {
			fmt.Printf("%s push failed: %v\n", time.Now().UTC().Format(time.RFC3339), err)
			select {
			case <-ctx.Done():
				return updated(), nil
			case <-time.After(backoff):
			}
			continue
		}

		if !pusher.Ended() {
			select {
			case <-ctx.Done():
				return updated(), nil
			case <-time.After(200 * time.Millisecond):
			}
			continue // a resume was already spooled and delivered after the end
		}

		// Hand off: release the lock, then look for rows spooled since. Only
		// hooks append now (the tailer is stopped), so a row means a resume.
		lock.Close()
		lock = nil
		if !unacked(sp) {
			return "", nil
		}

		if lock, err = lockDaemon(env, o.SessionID, time.Second); err != nil {
			lock = nil
			return "", nil // the resume's own daemon has it
		}

		writeDaemonPid(env, o.SessionID)
	}
}

// ensureDaemon starts a capture daemon for the hook's session unless one
// holds the session's lock. The hook has already spooled its row.
func ensureDaemon(env Env, in Input) error {
	if env.Self == "" || in.SessionID == "" {
		return errors.New("no executable path or session id")
	}

	// The legacy check first: probing the lock creates the lock file.
	if legacyDaemonRunning(env, in.SessionID) || daemonRunning(env, in.SessionID) {
		return nil
	}

	return daemonSpawn(env, in)
}

// legacyDaemonRunning covers a daemon started by a parley from before the
// lock (it wrote only a pid file) that is still recording when the plugin
// updates, so the new hook does not start a second pusher beside it. Once
// a lock file exists for the session, the pid file is not consulted.
func legacyDaemonRunning(env Env, session string) bool {
	if _, err := os.Stat(daemonLockPath(env, session)); err == nil {
		return false
	}

	b, err := os.ReadFile(filepath.Join(env.DataDir, "daemon-"+session+".pid"))
	if err != nil {
		return false
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && pid > 0 && processAlive(pid)
}

func daemonLockPath(env Env, session string) string {
	return filepath.Join(env.DataDir, "daemon-"+session+".lock")
}

// lockDaemon takes the session's daemon lock, retrying for up to wait so a
// hook's momentary probe never makes a real daemon give up.
func lockDaemon(env Env, session string, wait time.Duration) (*os.File, error) {
	_ = os.MkdirAll(env.DataDir, 0o700)
	deadline := time.Now().Add(wait)
	for {
		f, err := tryLock(daemonLockPath(env, session))
		if !errors.Is(err, errLocked) || time.Now().After(deadline) {
			return f, err
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// DaemonRunning reports whether a live capture daemon holds the session's
// lock (`parley status`).
func DaemonRunning(env Env, session string) bool { return daemonRunning(env, session) }

// daemonRunning reports whether a live daemon holds the session's lock.
func daemonRunning(env Env, session string) bool {
	f, err := tryLock(daemonLockPath(env, session))
	if err != nil {
		return errors.Is(err, errLocked)
	}

	f.Close()
	return false
}

// writeDaemonPid records this daemon for `parley status`.
func writeDaemonPid(env Env, session string) {
	_ = os.WriteFile(filepath.Join(env.DataDir, "daemon-"+session+".pid"), []byte(strconv.Itoa(os.Getpid())), 0o600)
}

// unacked reports whether the spool holds rows past the ack offset.
func unacked(sp spool.Session) bool {
	n, err := fileSize(sp.Path())
	return err == nil && n > sp.AckOffset()
}

// spooledTranscriptIDs is the set of transcript block ids already spooled.
func spooledTranscriptIDs(sp spool.Session) map[string]struct{} {
	seen := map[string]struct{}{}
	for entry, err := range sp.Read(0) {
		if err != nil {
			continue
		}

		k := entry.Event.Kind
		if k == event.KindAssistantText || k == event.KindAssistantThinking || (k == event.KindUserMessage && entry.Event.AgentID != "") {
			seen[entry.Event.ID] = struct{}{}
		}
	}

	return seen
}

// idleContext is ctx, cancelled once path has not grown for idle.
func idleContext(ctx context.Context, path string, idle time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	tick := min(idle/4, time.Minute)
	go func() {
		last, _ := fileSize(path)
		since := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(tick):
			}

			if n, _ := fileSize(path); n != last {
				last, since = n, time.Now()
				continue
			}

			if time.Since(since) >= idle {
				cancel()
				return
			}
		}
	}()
	return ctx, cancel
}

// activity keeps the conversation's names record stamped with the time of
// the newest delivered row, so `parley status` and the TUI can order
// sessions by last activity without reading the store.
type activity struct {
	mu     sync.Mutex
	name   string
	lastMs int64
}

func (a *activity) opened(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.name, a.lastMs = name, 0
}

func (a *activity) touch(env Env, tsMs int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.name == "" || tsMs <= a.lastMs {
		return
	}

	a.lastMs = tsMs
	NamesTouch(env, a.name, time.UnixMilli(tsMs))
}

// waitQuiet returns once path has not grown for quiet, or after max.
func waitQuiet(ctx context.Context, path string, quiet, max time.Duration) {
	deadline := time.Now().Add(max)
	last, _ := fileSize(path)
	stable := time.Now()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}

		n, _ := fileSize(path)
		if n != last {
			last, stable = n, time.Now()
			continue
		}

		if time.Since(stable) >= quiet {
			return
		}
	}
}

func fileSize(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}

	return st.Size(), nil
}

func nameFrom(cwd, session string) string {
	if cwd != "" {
		return filepath.Base(cwd)
	}

	return session
}

// redactFromEnv reads STATEFS_AI_REDACT: a "|"-separated list of regexes.
func redactFromEnv() []*regexp.Regexp {
	v := os.Getenv("STATEFS_AI_REDACT")
	if v == "" {
		return nil
	}

	var out []*regexp.Regexp
	for _, p := range strings.Split(v, "|") {
		if re, err := regexp.Compile(p); err == nil {
			out = append(out, re)
		}
	}

	return out
}
