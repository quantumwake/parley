package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// waitExecutable is the path this process was started from. Tests point it
// at a stand-in so a wait can be shown exiting when that file is replaced.
var waitExecutable = os.Executable

// binaryStamp is the size and the whole-second mtime of one file. The
// second is the resolution a review settled on: several filesystems, including
// the ones a release is copied onto, do not keep a finer fraction.
type binaryStamp struct {
	size int64
	sec  int64
}

func stampFile(path string) (binaryStamp, error) {
	st, err := os.Stat(path)
	if err != nil {
		return binaryStamp{}, err
	}

	return binaryStamp{size: st.Size(), sec: st.ModTime().Unix()}, nil
}

// binaryWatch is one wait's view of its own executable. probed is the
// stamp last handed to `version`. A foreign file keeps that stamp, so later
// rounds do not run the probe again until the file changes. A probe that
// timed out is tried once more at retryAt, with a longer limit: on a loaded
// machine a real parley can be slow to answer, and a wait that never asked
// again would stay on the old binary until the next release.
type binaryWatch struct {
	path    string
	started binaryStamp
	ok      bool
	probed  binaryStamp
	seen    bool
	retryAt time.Time // zero: no retry is due for probed
}

// The probe's limits: the first try, and the one retry after a time-out.
var (
	probeFirst      = 2 * time.Second
	probeRetry      = 10 * time.Second
	probeRetryDelay = 30 * time.Second
)

// errProbeTimedOut is a probe that did not answer within its limit.
var errProbeTimedOut = errors.New("the version probe timed out")

func newBinaryWatch() binaryWatch {
	var w binaryWatch
	path, err := waitExecutable()
	if err != nil {
		return w
	}

	st, err := stampFile(path)
	if err != nil {
		return w
	}

	w.path, w.started, w.ok = path, st, true
	return w
}

// updated answers the version the executable now holds, when it was
// replaced by a parley that answers `version`.
//
// A stat that fails, a file that does not answer `parley version`, or a
// probe of a stamp we already tried, leaves the wait running. A stamp whose
// first probe timed out is probed once more, probeRetryDelay later, within
// probeRetry; then it is tried no more until the file changes.
func (b *binaryWatch) updated() (string, bool) {
	if !b.ok {
		return "", false
	}

	now, err := stampFile(b.path)
	if err != nil || now == b.started {
		return "", false
	}

	within := probeFirst
	if b.seen && now == b.probed {
		if b.retryAt.IsZero() || time.Now().Before(b.retryAt) {
			return "", false
		}

		b.retryAt, within = time.Time{}, probeRetry
	} else {
		b.probed, b.seen, b.retryAt = now, true, time.Time{}
	}

	ver, err := probeVersion(b.path, within)
	if errors.Is(err, errProbeTimedOut) && within == probeFirst {
		b.retryAt = time.Now().Add(probeRetryDelay)
	}
	if err != nil || ver == "" {
		return "", false
	}

	return ver, true
}

// fromVersion is this process's version for the update line.
func fromVersion() string {
	if from := strings.TrimSpace(ClientVersion); from != "" {
		return from
	}

	return "unknown"
}

// waitUntilEnv carries a wait's deadline across a re-exec, so the wait on
// the new binary ends when the first one would have: a Claude seat's Bash
// timeout counts from the task's start, not from the exec.
const waitUntilEnv = "PARLEY_WAIT_UNTIL_MS"

// reexecWait runs the new binary in this process: same pid, same output,
// so the harness's task goes on and nobody has to re-arm. It answers the
// error when the exec could not happen, and the caller exits as before.
func reexecWait(path string, until, since time.Time) error {
	env := os.Environ()
	if !since.IsZero() {
		env = append(withoutEnv(env, waitSinceEnv), waitSinceEnv+"="+strconv.FormatInt(since.UnixNano(), 10))
	}

	if !until.IsZero() {
		env = append(withoutEnv(env, waitUntilEnv), waitUntilEnv+"="+strconv.FormatInt(until.UnixMilli(), 10))
	}

	return waitExec(path, os.Args, env)
}

func withoutEnv(env []string, name string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, name+"=") {
			out = append(out, kv)
		}
	}

	return out
}

// waitSinceEnv carries when a wait began over its re-exec: it is still the
// same wait, and older than one that claimed the session meanwhile.
const waitSinceEnv = "PARLEY_WAIT_SINCE_NS"

// inheritedSince is when this wait began, now unless a re-exec carried it
// over. It is forgotten, so a child of this wait does not inherit it.
func inheritedSince(now time.Time) time.Time {
	v := os.Getenv(waitSinceEnv)
	_ = os.Unsetenv(waitSinceEnv)
	ns, err := strconv.ParseInt(v, 10, 64)
	if err != nil || ns <= 0 || ns > now.UnixNano() {
		return now
	}

	return time.Unix(0, ns)
}

// inheritedLifetime shortens lifetime to the deadline a re-exec carried
// over, and forgets it so a child of this wait does not inherit it.
func inheritedLifetime(lifetime time.Duration, now time.Time) time.Duration {
	v := os.Getenv(waitUntilEnv)
	if v == "" {
		return lifetime
	}

	_ = os.Unsetenv(waitUntilEnv)
	ms, err := strconv.ParseInt(v, 10, 64)
	if err != nil || lifetime <= 0 {
		return lifetime
	}

	left := time.UnixMilli(ms).Sub(now)
	if left < time.Second {
		left = time.Second
	}

	if left < lifetime {
		return left
	}

	return lifetime
}

// probeVersion is how a wait asks a replaced file its version. A test whose
// point is not the probe sets one that answers at once: under a loaded
// machine a shell stand-in can take longer than the probe's timeout.
var probeVersion = versionAt

func versionAt(path string, within time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	// Kill grandchildren that keep stdout open after the timeout. Without
	// this, Output waits on their pipe for the child's whole life.
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", errProbeTimedOut
	}
	if err != nil {
		return "", err
	}

	line := strings.TrimSpace(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}

	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "parley" {
		return "", fmt.Errorf("not a parley version")
	}

	return fields[1], nil
}
