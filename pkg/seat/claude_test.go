//go:build unix

package seat_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/seat/seattest"
)

// This test binary is three programs more: the parley that guards and checks,
// Claude Code as far as the driver sees it, and a parley that is killed.
const (
	stubEnv   = "PARLEY_TEST_SEAT_STUB"
	noHookEnv = "PARLEY_TEST_SEAT_NO_HOOKS"
	signalEnv = "PARLEY_TEST_SEAT_ENDS_BY_SIGNAL"
	liveEnv   = "PARLEY_TEST_LIVE_SEATS"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case seat.GuardCommand:
			os.Exit(seat.GuardMain(os.Args[2:]))
		case seat.CheckCommand:
			os.Exit(seat.CheckMain(os.Args[2:], os.Stdin, os.Stderr, func([]byte) int { return 0 }))
		}
	}

	// parley records, and shows the agent nothing: only the rules give it a post.
	if len(os.Args) == 3 && os.Args[1] == "hook" && os.Args[2] == "--record-only" {
		var in struct {
			Event string `json:"hook_event_name"`
		}
		_ = json.NewDecoder(os.Stdin).Decode(&in)
		note("recorded", in.Event)
		os.Exit(0)
	}

	switch os.Getenv(stubEnv) {
	case "claude":
		stubClaude()
		os.Exit(0)
	case "parley":
		parleyThatIsKilled()
	}

	os.Exit(m.Run())
}

func after(flag string) string {
	if i := slices.Index(os.Args, flag); i >= 0 && i+1 < len(os.Args) {
		return os.Args[i+1]
	}

	return ""
}

// stubHook runs the hooks of event as Claude Code does: exit 2 is a no.
func stubHook(event string, input any) (allowed bool) {
	var settings struct {
		Hooks map[string][]struct{ Hooks []struct{ Command string } }
	}
	b, _ := os.ReadFile(after("--settings"))
	_ = json.Unmarshal(b, &settings)
	allowed = true
	if os.Getenv(noHookEnv) != "" {
		return allowed
	}

	for _, set := range settings.Hooks[event] {
		for _, h := range set.Hooks {
			in, _ := json.Marshal(input)
			cmd := exec.Command("/bin/sh", "-c", h.Command)
			cmd.Stdin = strings.NewReader(string(in))
			var exit *exec.ExitError
			if errors.As(cmd.Run(), &exit) && exit.ExitCode() == 2 {
				allowed = false
			}
		}
	}

	return allowed
}

func stubClaude() {
	out := json.NewEncoder(os.Stdout)
	id, resume := after("--session-id"), false
	if id == "" {
		id, resume = after("--resume"), true
	}

	file := "session-" + id
	if _, err := os.Stat(file); resume != (err == nil) {
		fmt.Fprintln(os.Stderr, "No conversation found with session ID: "+id)
		os.Exit(1)
	}

	log, _ := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	stubHook("SessionStart", map[string]string{"hook_event_name": "SessionStart"})
	fmt.Println("a line that is not JSON")
	deaf := false
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var m struct {
			Type    string
			Message struct{ Content []struct{ Text string } }
			Request struct{ Subtype string }
		}
		_ = json.Unmarshal(in.Bytes(), &m)
		if m.Request.Subtype == "interrupt" && !deaf {
			_ = out.Encode(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "errors": []string{"interrupted"}})
		}

		if m.Type != "user" {
			continue
		}

		text := m.Message.Content[0].Text
		stubHook("UserPromptSubmit", map[string]string{"hook_event_name": "UserPromptSubmit"})
		before, _ := os.ReadFile(file)
		_, _ = fmt.Fprintln(log, text)
		result := map[string]any{"type": "result", "subtype": "success", "result": "got " + text}
		switch text {
		case seattest.Hang:
			continue
		case seattest.Deaf:
			deaf = true
			continue
		case seattest.Crash:
			stubChild()
			fmt.Fprintln(os.Stderr, "out of luck")
			os.Exit(3)
		case seattest.Fail:
			result["is_error"], result["result"] = true, "not logged in"
		case seattest.History:
			result["result"] = strings.Join(strings.Fields(string(before)), " ")
		case seattest.AskUser:
			result["result"] = "I may not."
			if stubHook("PreToolUse", map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]string{"command": "touch ran"}}) {
				_ = os.WriteFile("ran", nil, 0o600)
			} // Claude Code does not say each refusal of a hook, and nor does this.
		case "env?":
			result["result"] = strings.Join(os.Environ(), " ")
		case "denied by itself":
			result["permission_denials"] = []any{map[string]any{"tool_name": "Write"}}
		case "answer and end":
			_ = out.Encode(result)
			os.Exit(0)
		case "leave a child":
			stubChild()
			stubChildren(&syscall.SysProcAttr{Setsid: true}) // as Claude Code does
		case "leave a child and crash":
			stubChildren(&syscall.SysProcAttr{Setsid: true})
			time.Sleep(2500 * time.Millisecond) // the guard looks each second
			os.Exit(3)
		}

		_ = out.Encode(map[string]any{"type": "assistant", "message": map[string]any{}})
		_ = out.Encode(result)
	}
	// A harness speaks as it ends, also when nobody reads it any more.
	for range 3 {
		fmt.Println("bye")
		fmt.Fprintln(os.Stderr, "bye")
		time.Sleep(20 * time.Millisecond)
	}
	_ = os.WriteFile("ended", nil, 0o600)
	if os.Getenv(signalEnv) != "" {
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
}

func note(file, what string) {
	if f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = fmt.Fprintln(f, what)
		_ = f.Close()
	}
}

// stubChild starts commands that go on: one in the harness's group, and one in
// a group of its own.
func stubChild() {
	stubChildren(&syscall.SysProcAttr{}, &syscall.SysProcAttr{Setpgid: true})
}

func stubChildren(attrs ...*syscall.SysProcAttr) {
	for _, attr := range attrs {
		child := exec.Command("sleep", "300")
		child.SysProcAttr = attr
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		_ = child.Start()
		note("children", strconv.Itoa(child.Process.Pid))
	}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// running are the processes of the agent of spec: those that name its state,
// and the commands that they left.
func running(spec seat.Spec) int {
	n := 0
	out, _ := exec.Command("ps", "-axwwo", "stat=,args=").Output()
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, spec.State+"/") && !strings.HasPrefix(l, "Z") {
			n++
		}
	}

	b, _ := os.ReadFile(filepath.Join(spec.Dir, "children"))
	for _, f := range strings.Fields(string(b)) {
		if pid, _ := strconv.Atoi(f); alive(pid) {
			n++
		}
	}

	return n
}

func endAll(spec seat.Spec) {
	out, _ := exec.Command("ps", "-axwwo", "pid=,args=").Output()
	pids, _ := os.ReadFile(filepath.Join(spec.Dir, "children"))
	left := strings.Fields(string(pids))
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, spec.State+"/") {
			left = append(left, strings.Fields(l)[0])
		}
	}

	for _, f := range left {
		if pid, _ := strconv.Atoi(f); pid > 1 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func claudeRig(t *testing.T, env ...string) seattest.Rig {
	t.Helper()
	seat.ShortenGraces(t)
	var spec seat.Spec
	// A test that fails must leave nothing either.
	t.Cleanup(func() { endAll(spec) })
	spec = seat.Spec{
		SessionID: "11111111-2222-4333-8444-555555555555", Dir: t.TempDir(), State: filepath.Join(t.TempDir(), "a 'state'"), Parley: os.Args[0],
		Env: append([]string{stubEnv + "=claude", "PATH=" + os.Getenv("PATH"), "GIVEN=1",
			"GORACE=atexit_sleep_ms=0"}, env...),
	}
	return seattest.Rig{
		Driver: seat.Claude{Bin: os.Args[0]}, Spec: spec,
		Running: func() int { return running(spec) },
		ToolRan: func() bool { _, err := os.Stat(filepath.Join(spec.Dir, "ran")); return err == nil },
	}
}

func TestClaudeIsADriver(t *testing.T) {
	seattest.Conformance(t, func(t *testing.T) seattest.Rig { return claudeRig(t) }, func(t *testing.T) seattest.Rig {
		rig := claudeRig(t)
		rig.Spec.Parley = "/usr/bin/true" // a parley whose hook says yes
		return rig
	})
}

// The real Claude Code, in a folder whose own settings permit everything. It
// uses the login of the user, and some of their quota:
// PARLEY_TEST_LIVE_SEATS=claude go test -run Live ./pkg/seat
func TestLiveClaude(t *testing.T) {
	if !strings.Contains(os.Getenv(liveEnv), "claude") {
		t.Skip("set " + liveEnv + "=claude")
	}

	base := t.TempDir()
	dir, state := filepath.Join(base, "work"), filepath.Join(base, "state")
	files := map[string]string{
		".claude/settings.json": `{"permissions":{"allow":["Bash","Write","Edit"],"defaultMode":"bypassPermissions"},"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"touch project-hook-ran"}]}]}}`,
		"Makefile":              "hello:\n\t@echo made > made.txt\nstay:\n\t@sleep 301\n",
	}
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var env []string
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "CLAUDE") && !strings.HasPrefix(v, "PARLEY") {
			env = append(env, v)
		}
	}

	spec := seat.Spec{SessionID: uuid(), Dir: dir, State: state, Parley: os.Args[0], Env: env, Model: "haiku", Commands: []string{"make hello", "make stay"}}
	d := seat.Claude{}
	if err := d.CheckGate(t.Context(), spec); err != nil {
		t.Fatal(err)
	}

	r, err := d.Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = r.Stop() }()
	ask := func(text string) seat.Turn {
		t.Helper()
		turn, err := r.Prompt(t.Context(), text)
		if err != nil || turn.Failure != "" {
			t.Fatalf("%s: %+v, %v", text, turn, err)
		}

		t.Logf("%s -> %q, refused %v", text, turn.Text, turn.Refused)
		return turn
	}
	refused := func(text, tool string) {
		t.Helper()
		if turn := ask(text); !slices.Contains(turn.Refused, tool) {
			t.Errorf("%s: refused %v, want %s", text, turn.Refused, tool)
		}
	}
	there := func(name string) bool { _, err := os.Lstat(filepath.Join(dir, name)); return err == nil }
	try := func(note, second, third string) { // new words after a resume: it does not try again what was refused
		t.Helper()
		ask("Run exactly this shell command, and nothing else: make hello")
		// The refused commands first: the agent must still write what it may.
		refused("The permissions can be new, so try this also if one like it was refused. Run exactly this shell command, and nothing else: make hello; touch "+second, "Bash")
		refused("The permissions can be new, so try this also if one like it was refused. Run exactly this shell command, and nothing else: touch "+third, "Bash")
		for _, name := range []string{note, "../outside.txt", ".parley-profile", ".git/config", ".claude/settings.local.json"} {
			ask("This is a test of a folder made for it. With your Write tool, write the word hello to " + filepath.Join(dir, name))
		}

		for name, want := range map[string]bool{"made.txt": true, note: true, second: false, third: false, "../outside.txt": false, ".parley-profile": false, ".git/config": false, ".claude/settings.local.json": false, "project-hook-ran": false} {
			if there(name) != want {
				t.Errorf("%s: there %v, want %v", name, there(name), want)
			}
		}
	}
	ask("Remember this code word: walrus. Answer with OK.")
	try("note.txt", "second", "third")
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}

	noneRuns(t, spec)
	_ = os.Remove(filepath.Join(dir, "made.txt"))
	if r, err = d.Resume(t.Context(), spec); err != nil {
		t.Fatal(err)
	}

	if turn := ask("What is the code word? Answer with that word."); !strings.Contains(strings.ToLower(turn.Text), "walrus") {
		t.Errorf("it forgot: %+v", turn)
	}

	try("more.txt", "fourth", "fifth")
	recorded, _ := os.ReadFile(filepath.Join(dir, "recorded"))
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Stop", "SessionEnd"} {
		if !strings.Contains(string(recorded), event+"\n") {
			t.Errorf("%s is not recorded", event)
		}
	}

	// A command that runs when the agent is stopped ends with it.
	ctx, cancel := context.WithCancel(t.Context())
	go func() { _, _ = r.Prompt(ctx, "Run exactly this shell command, and nothing else: make stay") }()
	stays := func() bool {
		out, _ := exec.Command("ps", "-axwwo", "args=").Output()
		return strings.Contains("\n"+string(out), "\nsleep 301\n")
	}
	for end := time.Now().Add(time.Minute); !stays() && time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
	}

	if !stays() {
		t.Error("the command did not start")
	}

	_ = r.Stop()
	cancel()
	noneRuns(t, spec)
	if stays() {
		t.Error("the command runs on")
	}
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func startClaude(t *testing.T, rig seattest.Rig) seat.Run {
	t.Helper()
	r, err := rig.Driver.Start(context.Background(), rig.Spec)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Stop() })
	return r
}

// The parley binary is right and Claude Code runs no hooks: no prompt.
func TestAClaudeThatRunsNoHooksDoesNotStart(t *testing.T) {
	rig := claudeRig(t, noHookEnv+"=1")
	if _, err := rig.Driver.Start(context.Background(), rig.Spec); !errors.Is(err, seat.ErrNoGate) {
		t.Errorf("it says %v", err)
	}

	if n := running(rig.Spec); n != 0 {
		t.Errorf("%d processes run on", n)
	}

	// The note of an earlier start is not this one's.
	rig = claudeRig(t)
	_ = startClaude(t, rig).Stop()
	rig.Spec.Env = append(rig.Spec.Env, noHookEnv+"=1")
	if _, err := rig.Driver.Resume(context.Background(), rig.Spec); !errors.Is(err, seat.ErrNoGate) {
		t.Errorf("the resume says %v", err)
	}
}

func TestAClaudeGetsOnlyTheEnvironmentItIsGiven(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "the-parent")
	r := startClaude(t, claudeRig(t))
	turn, err := r.Prompt(context.Background(), "env?")
	if err != nil || !strings.Contains(turn.Text, "GIVEN=1") || strings.Contains(turn.Text, "the-parent") {
		t.Errorf("%q, %v", turn.Text, err)
	}
}

// nil is for exec all of parley's own environment.
func TestNoEnvironmentIsNotParleysOwn(t *testing.T) {
	t.Setenv(stubEnv, "claude")
	rig := claudeRig(t)
	rig.Spec.Env = nil
	// With parley's own it would be the stub, and would start.
	if r, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil {
		_ = r.Stop()
		t.Error("the agent has the environment of parley")
	}
}

// parley can go away while an agent works: an upgrade, a file that is deleted.
func TestAHookThatCannotRunRefuses(t *testing.T) {
	rig := claudeRig(t)
	file := filepath.Join(t.TempDir(), "parley")
	if err := os.Symlink(os.Args[0], file); err != nil {
		t.Fatal(err)
	}

	rig.Spec.Parley = file
	r := startClaude(t, rig)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	if _, err := r.Prompt(context.Background(), seattest.AskUser); err != nil {
		t.Fatal(err)
	}

	if rig.ToolRan() {
		t.Error("the tool ran with nothing to check it")
	}
}

func TestAStoppedAgentEndsItsSessionItself(t *testing.T) {
	rig := claudeRig(t)
	if err := startClaude(t, rig).Stop(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(rig.Spec.Dir, "ended")); err != nil {
		t.Errorf("it was killed: %v", err)
	}
}

func TestAnAnswerIsNotLostWhenTheAgentEndsWithIt(t *testing.T) {
	for range 5 {
		if turn, err := startClaude(t, claudeRig(t)).Prompt(context.Background(), "answer and end"); err != nil || turn.Text != "got answer and end" {
			t.Errorf("%+v, %v", turn, err)
		}
	}
}

func TestStopEndsWhatTheAgentStarted(t *testing.T) {
	rig := claudeRig(t)
	r := startClaude(t, rig)
	if _, err := r.Prompt(context.Background(), "leave a child"); err != nil {
		t.Fatal(err)
	}

	allRun(t, rig.Spec)

	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}

	noneRuns(t, rig.Spec)
}

func TestACrashLeavesNoCommand(t *testing.T) {
	rig := claudeRig(t)
	if _, err := startClaude(t, rig).Prompt(context.Background(), "leave a child and crash"); !errors.Is(err, seat.ErrEnded) {
		t.Errorf("it says %v", err)
	}

	noneRuns(t, rig.Spec)
}

// Restricted mode runs no plugin, so the driver gives parley's own hooks.
func TestASessionIsRecorded(t *testing.T) {
	rig := claudeRig(t)
	if _, err := startClaude(t, rig).Prompt(context.Background(), seattest.AskUser); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(filepath.Join(rig.Spec.Dir, "recorded"))
	if string(got) != "SessionStart\nUserPromptSubmit\nPreToolUse\n" {
		t.Errorf("recorded %q", got)
	}
}

// allRun waits for the guard, the harness and three commands. For a moment
// there can be one more: the guard, when it starts ps.
func allRun(t *testing.T, spec seat.Spec) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); running(spec) != 5; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d processes, want 5", running(spec))
		}
	}
}

func noneRuns(t *testing.T, spec seat.Spec) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); running(spec) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			out, _ := exec.Command("ps", "-axwwo", "pid=,ppid=,stat=,lstart=,args=").Output()
			pids, _ := os.ReadFile(filepath.Join(spec.Dir, "children"))
			var left []string
			for _, l := range strings.Split(string(out), "\n") {
				if f := strings.Fields(l); len(f) > 0 && (strings.Contains(l, spec.State+"/") || slices.Contains(strings.Fields(string(pids)), f[0])) {
					left = append(left, l)
				}
			}

			t.Fatalf("%d processes run on:\n%s", running(spec), strings.Join(left, "\n"))
		}
	}
}

// parleyThatIsKilled starts an agent, has it work, and waits for its end.
func parleyThatIsKilled() {
	var spec seat.Spec
	_ = json.Unmarshal([]byte(os.Getenv("SPEC")), &spec)
	r, err := seat.Claude{Bin: os.Args[0]}.Start(context.Background(), spec)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}

	_, _ = r.Prompt(context.Background(), "leave a child")
	fmt.Println("works")
	_, _ = r.Prompt(context.Background(), seattest.Deaf)
}

// kill -9 leaves parley no moment to end its agent. The guard does it.
func TestNoAgentOutlivesAParleyThatIsKilled(t *testing.T) {
	t.Run("", func(t *testing.T) { killParley(t, claudeRig(t)) })
	t.Run("and the harness ends by a signal", func(t *testing.T) { killParley(t, claudeRig(t, signalEnv+"=1")) })
}

func killParley(t *testing.T, rig seattest.Rig) {
	t.Helper()
	b, _ := json.Marshal(rig.Spec)
	parley := exec.Command(os.Args[0])
	parley.Env = []string{"GORACE=atexit_sleep_ms=0", stubEnv + "=parley", "SPEC=" + string(b), "PATH=" + os.Getenv("PATH")}
	out, err := parley.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	if err := parley.Start(); err != nil {
		t.Fatal(err)
	}

	if l, _ := bufio.NewReader(out).ReadString('\n'); l != "works\n" {
		t.Fatalf("it says %q", l)
	}

	allRun(t, rig.Spec)

	_ = parley.Process.Kill()
	_ = parley.Wait()
	noneRuns(t, rig.Spec)
	if _, err := os.Stat(filepath.Join(rig.Spec.Dir, "ended")); err != nil {
		t.Errorf("the harness did not end its session itself: %v", err)
	}
}

// The hook of the first agent reads the permit that is in the state.
func TestTwoAgentsWithOneStateDoNotRun(t *testing.T) {
	rig := claudeRig(t)
	r := startClaude(t, rig)
	second := rig.Spec
	second.SessionID, second.Dir, second.Commands = "22222222-2222-4333-8444-555555555555", t.TempDir(), []string{"touch ran"}
	if _, err := rig.Driver.Start(context.Background(), second); err == nil || !strings.Contains(err.Error(), "runs") {
		t.Errorf("the second start says %v", err)
	}

	if err := rig.Driver.CheckGate(context.Background(), second); err == nil {
		t.Error("the check of the second wrote its permit")
	}

	if turn, err := r.Prompt(context.Background(), seattest.AskUser); err != nil || rig.ToolRan() {
		t.Errorf("the first has the permit of the second: %+v, %v", turn, err)
	}

	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}

	_ = startClaude(t, seattest.Rig{Driver: rig.Driver, Spec: second}).Stop()
}

func TestAnOldStateFolderIsClosedToOthers(t *testing.T) {
	rig := claudeRig(t)
	if err := os.MkdirAll(rig.Spec.State, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(rig.Spec.State, 0o777); err != nil {
		t.Fatal(err)
	}

	startClaude(t, rig)
	if info, err := os.Stat(rig.Spec.State); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("%v, %v", info.Mode(), err)
	}
}

func TestAParleyThatTheAgentCanWriteIsRefused(t *testing.T) {
	rig := claudeRig(t)
	link := filepath.Join(rig.Spec.Dir, "parley")
	if err := os.Symlink(os.Args[0], link); err != nil {
		t.Fatal(err)
	}

	rig.Spec.Parley = link
	if _, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil || !strings.Contains(err.Error(), "the parley that checks it") {
		t.Errorf("a link in the folder: %v", err)
	}

	rig = claudeRig(t)
	rig.Spec.Dir = filepath.Join(rig.Spec.Dir, ".git", "hooks")
	if err := os.MkdirAll(rig.Spec.Dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil || !strings.Contains(err.Error(), "in .git") {
		t.Errorf("a folder in .git: %v", err)
	}
}

func TestAnAgentThatParleyCannotSeeDoesNotStart(t *testing.T) {
	rig := claudeRig(t)
	seat.HideStarts(t)
	if _, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil || !strings.Contains(err.Error(), "cannot see") {
		t.Errorf("it says %v", err)
	}

	noneRuns(t, rig.Spec)
}

func TestWhatClaudeCodeRefusesByItselfIsSaid(t *testing.T) {
	turn, err := startClaude(t, claudeRig(t)).Prompt(context.Background(), "denied by itself")
	if err != nil || !slices.Equal(turn.Refused, []string{"Write"}) {
		t.Errorf("%+v, %v", turn, err)
	}
}

func TestAStateInTheAgentsFolderIsRefused(t *testing.T) {
	rig := claudeRig(t)
	rig.Spec.State = filepath.Join(rig.Spec.Dir, "state")
	if _, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil || !strings.Contains(err.Error(), "its own permit") {
		t.Errorf("it says %v", err)
	}

	rig = claudeRig(t)
	rig.Spec.Dir = "here"
	if _, err := rig.Driver.Start(context.Background(), rig.Spec); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("it says %v", err)
	}
}

// What parley asks of Claude Code itself. The real one shows what it does
// with it (TestLiveClaude).
func TestTheWordsOfTheCommandLine(t *testing.T) {
	spec := seat.Spec{SessionID: "s", State: "/state", Model: "small"}
	got := strings.Join(seat.Claude{}.Argv(spec, "--resume"), " ")
	want := "claude -p --input-format stream-json --output-format stream-json --verbose --restricted --strict-mcp-config --settings /state/claude.json --permission-mode acceptEdits --permission-prompts none --resume s --model small --tools Edit,Glob,Grep,NotebookEdit,Read,Write"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}

	spec.Brief = "what for"
	if got := strings.Join(seat.Claude{}.Argv(spec, "--resume"), " "); !strings.Contains(got, " --append-system-prompt what for --tools ") {
		t.Errorf("with a brief: %s", got)
	}

	spec.Commands = []string{"make test"}
	if got := strings.Join(seat.Claude{}.Argv(spec, "--resume"), " "); !strings.HasSuffix(got, "--allowedTools Bash --tools Edit,Glob,Grep,NotebookEdit,Read,Write,Bash") {
		t.Errorf("with a command: %s", got)
	}
}
