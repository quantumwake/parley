//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package seat

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// lifeline is the guard's end of a pipe that parley holds and never writes. It
// closes when parley stops the agent, and when parley is gone, however it went.
const lifeline = 3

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
// harness, and looks before it closes it.
func GuardMain(argv []string) int {
	if len(argv) == 0 {
		fmt.Fprintln(os.Stderr, "parley: seat-guard wants a command")
		return 2
	}

	line := os.NewFile(lifeline, "lifeline")
	syscall.CloseOnExec(lifeline)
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
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "parley:", err)
		return 127
	}

	// Only the harness is to hold it: its end is how parley sees the end.
	_ = os.Stdout.Close()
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
		code := 1
		select {
		case err := <-ended:
			code = exitCode(err)
		case <-time.After(endGrace):
		}

		mine.end(os.Getpid())
		return code
	}
}

func exitCode(err error) int {
	var exit *exec.ExitError
	switch {
	case err == nil:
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
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,lstart=").Output()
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
// that can still be found under it.
func killTree(pid int) {
	family{}.end(pid)
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

// ownSession makes the guard the leader of a session and of a group.
func ownSession() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
