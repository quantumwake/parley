package plugin

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// RunningSession is an agent session that runs on this machine now.
type RunningSession struct {
	ID      string
	Program string // Claude Code, Grok, Codex or Cursor
	Dir     string // where it works, "" when unknown
	Handle  string // what it speaks under, "" when it chose none
	At      time.Time
}

// programs are the names people know the agents by.
var programs = map[string]string{"claude": "Claude Code", "codex": "Codex", "cursor": "Cursor", "grok": "Grok"}

// RunningSessions is every agent session of any profile that parley's hooks
// saw and whose process still runs, the last one to act first. A session where
// parley is off is not known. One program runs one session at a time, so an
// older session of the same process is over (/clear), or was another process
// with that number. It reads files and the process list only.
func RunningSessions() []RunningSession {
	newest := map[int]RunningSession{} // by the agent's process
	for _, src := range carrySources(Env{}) {
		env := Env{DataDir: src.Data}
		entries, _ := os.ReadDir(sessionsDir(env))
		for _, e := range entries {
			if s, pid := runningSession(envForSession(env, e.Name()), e.Name()); pid != 0 && !s.At.Before(newest[pid].At) {
				newest[pid] = s
			}
		}
	}

	out := make([]RunningSession, 0, len(newest))
	for _, s := range newest {
		out = append(out, s)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}

		return out[i].ID < out[j].ID
	})
	return out
}

// runningSession is one session and its agent's process, 0 when it is over.
func runningSession(env Env, id string) (RunningSession, int) {
	p := readPresence(env)
	if p.OwnerPID == 0 || profile.SessionPinPath(id) == "" || seatIsViewer(env, id) || !processAlive(p.OwnerPID) {
		return RunningSession{}, 0
	}

	// A pid can belong to another program by now, so it must be an agent.
	host := hostFrom(p.OwnerPID)
	if host == nil {
		return RunningSession{}, 0
	}

	s := RunningSession{ID: id, Program: programOf(host.Command), Dir: p.CWD, At: time.UnixMilli(p.AtMs), Handle: seatOf(env, id, "").Handle}
	if s.Dir == "" { // recorded by an older parley
		s.Dir = transcriptCWD(transcriptPath(ClaudeDir(), id))
	}

	return s, host.PID
}

func programOf(command string) string {
	name := strings.ToLower(strings.TrimPrefix(filepath.Base(command), "-"))
	for prefix, known := range programs {
		if strings.HasPrefix(name, prefix) {
			return known
		}
	}

	return name
}
