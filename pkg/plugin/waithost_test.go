package plugin

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeProc struct {
	ppid  int
	start string
	comm  string
}

// fakeProcs installs a process table for procInfo.
func fakeProcs(t *testing.T, table map[int]fakeProc) *sync.Mutex {
	t.Helper()
	var mu sync.Mutex
	prev := procInfo
	procInfo = func(pid int) (int, string, string, bool) {
		mu.Lock()
		defer mu.Unlock()
		p, ok := table[pid]
		return p.ppid, p.start, p.comm, ok
	}
	t.Cleanup(func() { procInfo = prev })
	return &mu
}

// The host is the nearest agent above the wait: shells and wrappers made
// for each command sit in between (two `timeout` hosts on one VM once
// refused their own agent's re-arm).
func TestTheHostIsTheNearestAgent(t *testing.T) {
	fakeProcs(t, map[int]fakeProc{
		90: {ppid: 80, start: "s90", comm: "/bin/bash"},
		80: {ppid: 70, start: "s80", comm: "-zsh"},
		70: {ppid: 1, start: "s70", comm: "claude"},

		// Claude Code sandboxed on Linux, re-armed under timeout.
		99: {ppid: 98, start: "s99", comm: "timeout"},
		98: {ppid: 97, start: "s98", comm: "bash"},
		97: {ppid: 96, start: "s97", comm: "bwrap"},
		96: {ppid: 95, start: "s96", comm: "nohup"},
		95: {ppid: 1, start: "s95", comm: "/home/me/.local/bin/claude"},

		// Codex, with its sandbox helper cut short by Linux's ps.
		49: {ppid: 48, start: "s49", comm: "bash"},
		48: {ppid: 47, start: "s48", comm: "codex-linux-san"},
		47: {ppid: 1, start: "s47", comm: "codex"},

		// Cursor's agent and Grok, as ps shows them on a Mac.
		39: {ppid: 38, start: "s39", comm: "/bin/zsh"},
		38: {ppid: 1, start: "s38", comm: "/Users/me/.local/bin/cursor-agent"},
		29: {ppid: 28, start: "s29", comm: "zsh"},
		28: {ppid: 1, start: "s28", comm: "grok"},

		// No agent above: a wait run by hand under a wrapper.
		19: {ppid: 18, start: "s19", comm: "timeout"},
		18: {ppid: 17, start: "s18", comm: "zsh"},
		17: {ppid: 1, start: "s17", comm: "login"},
	})

	for _, c := range []struct {
		from, want int
		command    string
	}{
		{90, 70, "claude"},
		{99, 95, "/home/me/.local/bin/claude"},
		{49, 47, "codex"},
		{39, 38, "/Users/me/.local/bin/cursor-agent"},
		{29, 28, "grok"},
	} {
		h := hostFrom(c.from)
		if h == nil || h.PID != c.want || h.Start != fmt.Sprintf("s%d", c.want) || h.Command != c.command {
			t.Errorf("from %d: host %+v, want pid %d (%s)", c.from, h, c.want, c.command)
		}
	}

	if h := hostFrom(19); h != nil {
		t.Fatalf("with no agent above, there is no host (the check is off): %+v", h)
	}

	if h := hostFrom(55); h != nil {
		t.Fatalf("a process that cannot be read has no host: %+v", h)
	}
}

// Each command's own wrapper is not the agent: two re-arms by one agent
// through two `timeout` processes serve the same host, so the second
// replaces the first instead of being refused.
func TestWrappersMadePerCommandShareTheirAgent(t *testing.T) {
	fakeProcs(t, map[int]fakeProc{
		2700779: {ppid: 500, start: "s1", comm: "timeout"},
		2700780: {ppid: 501, start: "s2", comm: "timeout"},
		500:     {ppid: 400, start: "s500", comm: "bash"},
		501:     {ppid: 400, start: "s501", comm: "bash"},
		400:     {ppid: 1, start: "s400", comm: "claude"},
	})

	first, second := hostFrom(2700779), hostFrom(2700780)
	if first == nil || second == nil || first.PID != 400 || second.PID != 400 {
		t.Fatalf("hosts %+v and %+v, want both pid 400", first, second)
	}

	if other := servesElsewhere(WaitState{Host: first}, second); other != nil {
		t.Fatalf("the same agent's second re-arm is refused for %v", other)
	}
}

func TestIsAgent(t *testing.T) {
	for comm, want := range map[string]bool{
		"claude": true, "-claude": true, "/usr/local/bin/codex": true, "cursor-agent": true, "Cursor Helper": true, "grok": true,
		"codex-x86_64-unknown-linux-musl": true,
		"bash":                            false, "timeout": false, "env": false, "nohup": false, "script": false, "bwrap": false, "sandbox-exec": false,
		"codex-linux-sandbox": false, "codex-linux-san": false, "node": false, "go": false, "": false,
	} {
		if got := isAgent(comm); got != want {
			t.Errorf("isAgent(%q) = %v, want %v", comm, got, want)
		}
	}
}

func TestServesElsewhere(t *testing.T) {
	fakeProcs(t, map[int]fakeProc{
		70: {start: "s70", comm: "claude"},
		71: {start: "s71", comm: "claude"},
	})
	a := &HostProc{PID: 70, Start: "s70"}
	b := &HostProc{PID: 71, Start: "s71"}
	for _, c := range []struct {
		name     string
		recorded *HostProc
		me       *HostProc
		want     *HostProc
	}{
		{"same process", a, &HostProc{PID: 70, Start: "s70"}, nil},
		{"another live process", a, b, a},
		{"the other has exited", &HostProc{PID: 72, Start: "s72"}, b, nil},
		{"its pid was reused", &HostProc{PID: 71, Start: "earlier"}, a, nil},
		{"no host recorded", nil, b, nil},
		{"my host unknown", a, nil, nil},
	} {
		if got := servesElsewhere(WaitState{Host: c.recorded}, c.me); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// Two agent processes on one session (a second `claude --resume <id>`) no
// longer take each other's listener: a wait from the
// other process is refused and the running one keeps going; the same
// process re-arming still replaces its own wait, and --take-over moves it.
func TestASecondProcessOnTheSessionDoesNotTakeItsWait(t *testing.T) {
	fakeProcs(t, map[int]fakeProc{
		1302:  {start: "Mon Oct 13 06:00:00 2026", comm: "claude"},
		21404: {start: "Mon Oct 13 06:30:00 2026", comm: "claude"},
	})
	first := &HostProc{PID: 1302, Start: "Mon Oct 13 06:00:00 2026", Command: "claude"}
	second := &HostProc{PID: 21404, Start: "Mon Oct 13 06:30:00 2026", Command: "claude"}
	var host atomic.Pointer[HostProc]
	host.Store(first)
	prev := waitHost
	waitHost = func() *HostProc { return host.Load() }
	t.Cleanup(func() { waitHost = prev })

	a := followIssues(t)
	withWaitStore(t, a)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	start := func() chan string {
		done := make(chan string, 1)
		go func() {
			var out bytes.Buffer
			err := Wait(ctx, a, nil, 0, &out)
			done <- fmt.Sprint(out.String(), err)
		}()
		return done
	}

	running := start()
	waitUntil(t, func() bool { return WaitLive(a) }, "the first process's wait is live")

	// From the second process: status says so, and its wait is refused.
	host.Store(second)
	if state, waiting, elsewhere, err := ArmStatus(a); err != nil || !waiting || elsewhere == nil || elsewhere.PID != 1302 {
		t.Fatalf("status from the second process: %s waiting=%v elsewhere=%v err=%v", state, waiting, elsewhere, err)
	}

	err := Wait(ctx, a, nil, 0, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "attached to another live agent process, pid 1302 (claude)") || !strings.Contains(err.Error(), "--take-over") {
		t.Fatalf("the second process's wait: %v", err)
	}

	select {
	case got := <-running:
		t.Fatalf("the first process's wait was ended: %q", got)
	case <-time.After(3 * WaitPoll):
	}

	// From the first process: its own wait, so nothing elsewhere, and a
	// re-arm replaces it as before.
	host.Store(first)
	if _, _, elsewhere, _ := ArmStatus(a); elsewhere != nil {
		t.Fatalf("status from the wait's own process names %v", elsewhere)
	}

	again := start()
	select {
	case got := <-running:
		if !strings.Contains(got, "replaced by a newer") {
			t.Fatalf("the same process's re-arm replaces its wait: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the same process's re-arm did not replace its wait")
	}

	// --take-over from the second process moves the listener there.
	waitUntil(t, func() bool { return WaitLive(a) }, "the re-armed wait is live")
	host.Store(second)
	WaitTakeOver = true
	t.Cleanup(func() { WaitTakeOver = false })
	moved := start()
	select {
	case got := <-again:
		if !strings.Contains(got, "replaced by a newer") {
			t.Fatalf("--take-over replaces the other process's wait: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("--take-over did not replace the other process's wait")
	}

	cancel()
	<-moved
}
