package seat

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	maxLine = 64 << 20 // one message; a tool's output can be long
	tailLen = 2 << 10  // of stderr, for the error of a harness that ends
)

// How long an agent has to end by itself after its input is closed, and to
// end a turn that was interrupted. Tests shorten them.
var (
	stopGrace      = 10 * time.Second
	interruptGrace = 10 * time.Second
)

// bornAt is startOf. A test makes it fail.
var bornAt = startOf

// process is a harness that reads and writes one JSON message for each line.
type process struct {
	cmd  *exec.Cmd
	born string // when the guard started: its id is used again after it
	done chan struct{}
	errs tail

	writeMu sync.Mutex
	in      io.WriteCloser
	line    *os.File // open while parley lives: the guard's lifeline

	mu      sync.Mutex
	stopped bool
	err     error
}

// startProcess runs argv under a guard, which ends it when parley is gone, and
// gives onLine each line that it writes, in order.
func startProcess(spec Spec, argv []string, lock *os.File, onLine func([]byte)) (*process, error) {
	if !canGuard {
		return nil, errors.New("seat: background agents do not run on this system yet")
	}

	guarded := append([]string{GuardCommand}, argv...)
	p := &process{cmd: exec.Command(spec.Parley, guarded...), done: make(chan struct{})}
	p.cmd.Dir, p.cmd.Env = spec.Dir, spec.Env
	if p.cmd.Env == nil {
		p.cmd.Env = []string{} // nil would hand over parley's own
	}

	p.cmd.SysProcAttr = ownSession()
	p.cmd.Stderr = &p.errs
	if spec.Log != nil {
		p.cmd.Stderr = io.MultiWriter(&p.errs, spec.Log)
	}

	in, err := p.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	out, err := p.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	theirs, ours, err := os.Pipe()
	if err != nil {
		return nil, err
	}

	p.cmd.ExtraFiles = []*os.File{theirs, lock}
	err = p.cmd.Start()
	_ = theirs.Close()
	if err != nil {
		_ = ours.Close()
		return nil, fmt.Errorf("seat: start %s: %w", argv[0], err)
	}

	p.in, p.line, p.born = in, ours, bornAt(p.cmd.Process.Pid)
	if p.born == "" {
		// parley could not tell this guard from a later process with its id. The
		// guard ends the harness when its lifeline closes.
		_, _ = ours.Close(), in.Close()
		go func() { _ = p.cmd.Wait() }()
		return nil, errors.New("seat: cannot see the process of the agent")
	}

	// A grandchild that keeps stderr open must not keep Wait from its end.
	p.cmd.WaitDelay = time.Second
	go p.read(out, onLine)
	return p, nil
}

func (p *process) read(out io.Reader, onLine func([]byte)) {
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 0, 64<<10), maxLine)
	for lines.Scan() {
		onLine(lines.Bytes())
	}

	// No more to read: the harness ended, or it wrote a line past the limit
	// and nobody reads what comes after it.
	readErr := lines.Err()
	if readErr != nil {
		killTree(p.cmd.Process.Pid, p.born)
	}

	waitErr := p.cmd.Wait()
	// What the harness left behind when it ended by itself.
	killTree(p.cmd.Process.Pid, p.born)
	_ = p.line.Close()
	p.mu.Lock()
	switch {
	case p.stopped:
	case readErr != nil:
		p.err = fmt.Errorf("%w: read its output: %w", ErrEnded, readErr)
	default:
		p.err = fmt.Errorf("%w: %s", ErrEnded, p.errs.reason(waitErr))
	}
	p.mu.Unlock()
	close(p.done)
}

func (p *process) send(m any) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}

	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("%w: %w", ErrEnded, err)
	}

	return nil
}

func (p *process) Done() <-chan struct{} { return p.done }

func (p *process) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// ended is Err for a caller that found the process gone.
func (p *process) ended() error {
	if err := p.Err(); err != nil {
		return err
	}

	return ErrEnded
}

// Stop lets go of the guard, which closes the agent's input. Each harness takes
// that as the end of the session: it writes its transcript and runs its hooks.
// One that does not end is killed, with all that it started.
func (p *process) Stop() error {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	// Not under writeMu: a write to an agent that does not read holds it, and
	// the close is what ends that write.
	_, _ = p.line.Close(), p.in.Close()
	select {
	case <-p.done:
		return nil
	case <-time.After(stopGrace):
	}

	killTree(p.cmd.Process.Pid, p.born)
	select {
	case <-p.done:
		return nil
	case <-time.After(stopGrace):
		return errors.New("seat: the agent did not end")
	}
}

// turns lets one prompt at a time wait for the end of its turn.
type turns struct {
	mu  sync.Mutex
	end chan Turn // nil when the agent is idle
}

func (t *turns) begin() (<-chan Turn, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.end != nil {
		return nil, ErrBusy
	}

	t.end = make(chan Turn, 1)
	return t.end, nil
}

// finish ends the turn, if there is one: a harness can say more than it was
// asked.
func (t *turns) finish(turn Turn) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.end != nil {
		t.end <- turn
		t.end = nil
	}
}

// await is the turn that begin opened. interrupt asks the harness to end it.
func (p *process) await(ctx context.Context, end <-chan Turn, interrupt func() error) (Turn, error) {
	select {
	case turn := <-end:
		return turn, nil
	case <-p.done:
		return p.last(end)
	case <-ctx.Done():
	}

	if err := interrupt(); err == nil {
		select {
		case turn := <-end:
			return turn, ctx.Err()
		case <-p.done:
			return Turn{}, ctx.Err()
		case <-time.After(interruptGrace):
		}
	}

	_ = p.Stop()
	return Turn{}, ctx.Err()
}

// last is a turn that ended with the process.
func (p *process) last(end <-chan Turn) (Turn, error) {
	select {
	case turn := <-end:
		return turn, nil
	default:
		return Turn{}, p.ended()
	}
}

// tail keeps the last of what was written to it.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, b...)
	if n := len(t.b) - tailLen; n > 0 {
		t.b = append(t.b[:0], t.b[n:]...)
	}

	return len(b), nil
}

func (t *tail) reason(exit error) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	what := "exit 0"
	if exit != nil {
		what = exit.Error()
	}

	if len(t.b) > 0 {
		what += ": " + string(t.b)
	}

	return what
}
