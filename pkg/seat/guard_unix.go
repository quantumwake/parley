//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package seat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// lifeline is the guard's end of a pipe that parley holds and never writes. It
// closes when parley stops the agent, and when parley is gone, however it went.
const lifeline = 3

// stateLock is the lock of the agent's state. The guard only holds it: a second
// agent with that state cannot start before the first one's guard is gone.
const stateLock = 4

const (
	// endGrace is how long a harness may take to end its session by itself. It
	// is less than parley waits for the guard.
	endGrace = 8 * time.Second
	// lookEvery is how often the guard looks at what the agent started.
	lookEvery = time.Second
)

const canGuard = true

// GuardMain is `parley seat-guard <harness> <args>`. It runs the harness, and
// ends all that the harness started when the harness ends or parley is gone.
//
// A harness gives a command a session of its own. When the harness is gone,
// nothing says whose that command was. So the guard holds the input of the
// harness, and looks before it closes it. It also carries what the harness
// says: one that speaks as it ends, with no parley to read it, must not die of
// that, and nor must the guard.
func GuardMain(argv []string) int {
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "parley: seat-guard wants a command")
		return 2
	}

	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE) // a write says it
	line := os.NewFile(lifeline, "lifeline")
	syscall.CloseOnExec(lifeline)
	syscall.CloseOnExec(stateLock)
	gone := make(chan struct{})
	go func() {
		_, _ = line.Read(make([]byte, 1))
		close(gone)
	}()
	mine := family{}
	if err := mine.look(os.Getpid()); err != nil {
		fmt.Fprintln(os.Stderr, "parley: cannot see the processes of an agent:", err)
		return 2
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = carrier{os.Stdout}, carrier{os.Stderr}
	// A command can hold the output open after its harness is gone.
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "parley:", err)
		return 127
	}

	go func() { _, _ = io.Copy(in, os.Stdin) }()
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	tick := time.NewTicker(lookEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			_ = mine.look(os.Getpid())
			continue
		case err := <-ended:
			mine.end(os.Getpid())
			return exitCode(err)
		case <-gone:
		}

		_ = mine.look(os.Getpid())
		_ = in.Close()
		late := errors.New("it did not end by itself")
		select {
		case late = <-ended:
		case <-time.After(endGrace):
		}

		mine.end(os.Getpid())
		return exitCode(late)
	}
}

// carrier passes on what the harness says while somebody reads it.
type carrier struct{ to *os.File }

func (c carrier) Write(b []byte) (int, error) {
	_, _ = c.to.Write(b)
	return len(b), nil
}

// exitCode is for after the family has ended: it can say something.
func exitCode(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return 0
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode()
	}

	fmt.Fprintln(os.Stderr, "parley: the harness ended:", err)
	return 1
}

// family is the processes that an agent started, each with the time of its
// start: a process id is used again.
type family map[int]string

// look adds what runs now under pid, or in the session that pid leads.
func (f family) look(pid int) error {
	now, parents, err := processes()
	if err != nil {
		return err
	}

	children := map[int][]int{}
	for child, parent := range parents {
		children[parent] = append(children[parent], child)
	}

	next := append([]int(nil), children[pid]...)
	for child := range now {
		if sid, err := unix.Getsid(child); err == nil && sid == pid && child != pid {
			next = append(next, child)
		}
	}

	// And what those seen before have started since.
	for known, start := range f {
		if now[known] == start {
			next = append(next, children[known]...)
		}
	}

	seen := map[int]bool{pid: true}
	for len(next) > 0 {
		child := next[0]
		next = next[1:]
		if !seen[child] {
			seen[child] = true
			f[child] = now[child]
			next = append(next, children[child]...)
		}
	}

	return nil
}

// end kills them. It looks again after that, for what one of them started in
// between.
func (f family) end(pid int) {
	for range 3 {
		_ = f.look(pid)
		now, _, err := processes()
		if err != nil {
			return
		}

		left := false
		for child, start := range f {
			if now[child] == start {
				left = syscall.Kill(child, syscall.SIGKILL) == nil || left
			}
		}

		if !left {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// processes gives the start and the parent of each process.
func processes() (starts map[int]string, parents map[int]int, err error) {
	out, err := exec.Command("/bin/ps", // not of a PATH that the agent can write to
		"-axo", "pid=,ppid=,lstart=").Output()
	if err != nil {
		return nil, nil, err
	}

	starts, parents = map[int]string{}, map[int]int{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}

		child, err1 := strconv.Atoi(f[0])
		parent, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			starts[child], parents[child] = strings.Join(f[2:], " "), parent
		}
	}

	if len(starts) == 0 {
		return nil, nil, errors.New("ps names no process")
	}

	return starts, parents, nil
}

// killTree is for a guard that did not do its work: it ends the guard and all
// that can still be found under it. born is the start of the guard: when pid
// belongs to another process now, that one and its children are left alone.
func killTree(pid int, born string) {
	now := startOf(pid)
	if born == "" || (now != "" && now != born) {
		return
	}

	family{}.end(pid)
	if now != "" {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

// startOf is when pid started, or "" when it does not run.
func startOf(pid int) string {
	starts, _, err := processes()
	if err != nil {
		return ""
	}

	return starts[pid]
}

const lockFile = "lock"

// lockWait is how long a start waits for the guard of the last one.
var lockWait = endGrace + 4*time.Second

func lockState(ctx context.Context, state string) (*os.File, error) {
	if !filepath.IsAbs(state) {
		return nil, fmt.Errorf("seat: %q is not an absolute path", state)
	}

	if err := os.MkdirAll(state, 0o700); err != nil {
		return nil, err
	}

	f, err := os.OpenFile(filepath.Join(state, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	for end := time.Now().Add(lockWait); ; {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, nil
		}

		if ctx.Err() != nil || time.Now().After(end) {
			_ = f.Close()
			return nil, fmt.Errorf("seat: an agent with this state runs: %w", errors.Join(err, ctx.Err()))
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// ownSession makes the guard the leader of a session and of a group.
func ownSession() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
