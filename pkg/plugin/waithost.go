package plugin

import (
	"fmt"
	"path/filepath"
	"strings"
)

// A session is meant to be one agent process. When a second process
// attaches to it (a second `claude --resume <id>`), each one's `parley
// wait` replaced the other's, and every post woke whichever had re-armed
// last (a review). A wait therefore records the agent process
// it serves, its host, and does not replace a live wait that serves a
// different live host.

// HostProc is the agent process a wait serves: the nearest ancestor that
// is an agent (see isAgent). Start tells a live process from a recycled
// pid.
type HostProc struct {
	PID     int    `json:"pid"`
	Start   string `json:"start,omitempty"`
	Command string `json:"command,omitempty"`
}

func (h *HostProc) String() string {
	if h == nil {
		return ""
	}

	s := fmt.Sprintf("pid %d", h.PID)
	if h.Command != "" {
		s += " (" + filepath.Base(h.Command) + ")"
	}

	return s
}

// procInfo reads one process's parent, start time and command; ok is false
// when it is gone or cannot be read. Tests replace it.
var procInfo = readProcInfo

// waitHost is this process's host. Tests replace it.
var waitHost = func() *HostProc { return hostFrom(parentPID()) }

// WaitTakeOver lets a wait replace one that serves another live process.
var WaitTakeOver = false

// agents are the names an agent's own process runs under. Between an
// agent and its `parley wait` there are shells and often wrappers made
// anew for each command (timeout, env, nohup, a sandbox launcher), and a
// wrapper taken for the agent would refuse that agent's own re-arm. So
// only a known agent is a host; with none, the check is off.
var agents = []string{"claude", "codex", "cursor", "grok"}

// isAgent says comm names an agent's process: its base name starts with
// an agent's name. Codex's sandbox helper, which it may start per command,
// is not one: codex-linux-sandbox, which Linux's ps cuts to "codex-linux-san".
func isAgent(comm string) bool {
	name := strings.ToLower(strings.TrimPrefix(filepath.Base(comm), "-"))
	if strings.HasPrefix(name, "codex-linux") {
		return false
	}

	for _, a := range agents {
		if strings.HasPrefix(name, a) {
			return true
		}
	}

	return false
}

// hostFrom walks up from pid to the nearest agent; nil when there is none
// within a few levels or a process cannot be read.
func hostFrom(pid int) *HostProc {
	for depth := 0; depth < 16 && pid > 1; depth++ {
		ppid, start, comm, ok := procInfo(pid)
		if !ok {
			return nil
		}

		if isAgent(comm) {
			return &HostProc{PID: pid, Start: start, Command: comm}
		}

		pid = ppid
	}

	return nil
}

// alive says h is still the same running process.
func (h *HostProc) alive() bool {
	if h == nil || h.PID <= 1 {
		return false
	}

	_, start, _, ok := procInfo(h.PID)
	return ok && start == h.Start
}

// servesElsewhere is the live host of a wait recorded in w when it is not
// me: another agent process attached to this session. nil when the wait
// serves me, its host is gone, or either host is unknown.
func servesElsewhere(w WaitState, me *HostProc) *HostProc {
	if w.Host == nil || me == nil || w.Host.PID == me.PID {
		return nil // my own wait; or, with another start, a dead process whose pid I now have
	}

	if !w.Host.alive() {
		return nil
	}

	return w.Host
}

// attachedTwiceError refuses a wait while another live process's wait
// holds the session.
func attachedTwiceError(other *HostProc) error {
	return fmt.Errorf("this session is attached to another live agent process, %s, and its `parley wait` holds the session. "+
		"Two processes on one session take each other's listener, so this wait does not start. "+
		"Close one of the two, or run `parley wait --take-over` to move the listener to this one", other)
}
