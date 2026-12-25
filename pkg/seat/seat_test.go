package seat

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// drivers are all the drivers, each on the stub that speaks its protocol.
func drivers() map[string]struct {
	Driver
	protocol string
} {
	type on = struct {
		Driver
		protocol string
	}
	return map[string]on{
		"Claude Code":  {Claude{Bin: os.Args[0]}, "claude"},
		"ACP, load":    {stubACPDriver(os.Args[0], "--can", "load"), "acp"},
		"ACP, resumes": {stubACPDriver(os.Args[0], "--can", "resume"), "acp"},
	}
}

func each(t *testing.T, test func(t *testing.T, d Driver, spec Spec)) {
	for name, d := range drivers() {
		t.Run(name, func(t *testing.T) { test(t, d.Driver, stubSpec(t, d.protocol)) })
	}
}

func start(t *testing.T, d Driver, spec Spec) Run {
	t.Helper()
	r, err := d.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = r.Stop() })
	return r
}

func says(t *testing.T, r Run, prompt, want string) {
	t.Helper()
	turn, err := r.Prompt(context.Background(), prompt)
	if err != nil || turn.Text != want || turn.Failure != "" {
		t.Fatalf("%q: %+v, %v; want %q", prompt, turn, err, want)
	}
}

func TestAnIdleAgentIsWokenAndResumesWithItsContext(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		says(t, r, "one", "got one")
		time.Sleep(50 * time.Millisecond)
		says(t, r, "two", "got two")
		if err := r.Stop(); err != nil {
			t.Fatal(err)
		}

		readIn(t, spec, "ended") // it had the time to end by itself
		select {
		case <-r.Done():
		default:
			t.Error("Stop came back before the process was gone")
		}

		if err := r.Err(); err != nil {
			t.Errorf("a stop is no failure: %v", err)
		}

		if _, err := r.Prompt(context.Background(), "three"); !errors.Is(err, ErrEnded) {
			t.Errorf("a prompt to a stopped agent: %v", err)
		}

		spec.SessionID = r.SessionID()
		again, err := d.Resume(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { _ = again.Stop() })
		if again.SessionID() != r.SessionID() {
			t.Errorf("session %q, was %q", again.SessionID(), r.SessionID())
		}

		says(t, again, "history?", "one two")
	})
}

func TestAnAgentGetsOnlyTheEnvironmentItIsGiven(t *testing.T) {
	t.Setenv("PARLEY_SESSION", "the-parent")
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		turn, err := r.Prompt(context.Background(), "env?")
		if err != nil || !strings.Contains(turn.Text, "GIVEN=1") || strings.Contains(turn.Text, "the-parent") {
			t.Errorf("%q, %v", turn.Text, err)
		}
	})
}

func TestOnePromptAtATime(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		ctx, cancel := context.WithCancel(context.Background())
		first := make(chan error, 1)
		go func() { _, err := r.Prompt(ctx, "hang"); first <- err }()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if busy(r) {
				break
			}

			if time.Now().After(end) {
				t.Fatal("the first prompt did not begin")
			}
		}

		if _, err := r.Prompt(context.Background(), "two"); !errors.Is(err, ErrBusy) {
			t.Errorf("a second prompt in a turn: %v", err)
		}

		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Errorf("the interrupted prompt: %v", err)
		}

		says(t, r, "three", "got three") // the interrupted turn is over
	})
}

func busy(r Run) bool {
	var tn *turns
	switch r := r.(type) {
	case *claudeRun:
		tn = &r.turns
	case *acpRun:
		tn = &r.turns
	}

	tn.mu.Lock()
	defer tn.mu.Unlock()
	return tn.end != nil
}

func TestAnAgentThatIgnoresAnInterruptIsStopped(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		interruptGrace = 200 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if _, err := r.Prompt(ctx, "ignore interrupts"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("it says %v", err)
		}

		select {
		case <-r.Done():
		default:
			t.Error("the agent runs on")
		}
	})
}

func TestATurnThatFailsSaysWhy(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r := start(t, d, spec)
		turn, err := r.Prompt(context.Background(), "fail")
		if err != nil || !strings.Contains(turn.Failure, "not logged in") || turn.Text != "" {
			t.Errorf("%+v, %v", turn, err)
		}

		says(t, r, "one", "got one")
	})
}

func TestAnAgentThatEndsInATurnSaysWhy(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		var log strings.Builder
		spec.Log = &log
		r := start(t, d, spec)
		_, err := r.Prompt(context.Background(), "crash")
		if !errors.Is(err, ErrEnded) || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "out of luck") {
			t.Errorf("it says %v", err)
		}

		if !strings.Contains(log.String(), "out of luck") {
			t.Errorf("the log has %q", log.String())
		}
	})
}

// The last answer counts also when the process is gone by the time it is read.
func TestAnAnswerIsNotLostWhenTheAgentEndsWithIt(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		for range 10 {
			spec.Dir = t.TempDir()
			says(t, start(t, d, spec), "answer and end", "bye")
		}
	})
}

func TestAnAnswerCountsMoreThanTheEnd(t *testing.T) {
	p := &process{done: make(chan struct{})}
	close(p.done)
	for range 50 {
		end := make(chan Turn, 1)
		end <- Turn{Text: "bye"}
		if turn, err := p.await(context.Background(), end, nil); err != nil || turn.Text != "bye" {
			t.Fatalf("%+v, %v", turn, err)
		}
	}
}

func TestAResumeOfNoSessionFails(t *testing.T) {
	each(t, func(t *testing.T, d Driver, spec Spec) {
		r, err := d.Resume(context.Background(), spec)
		if err == nil { // Claude Code says it with its exit
			_, err = r.Prompt(context.Background(), "one")
		}

		if err == nil || !strings.Contains(strings.ToLower(err.Error()), "found") {
			t.Errorf("it says %v", err)
		}

		spec.SessionID = ""
		if _, err := d.Resume(context.Background(), spec); err == nil {
			t.Error("a resume with no session id")
		}
	})
}

func TestAnAgentThatCannotStart(t *testing.T) {
	spec := stubSpec(t, "claude")
	none := filepath.Join(spec.Dir, "none")
	for _, d := range []Driver{Claude{Bin: none}, stubACPDriver(none)} {
		if _, err := d.Start(context.Background(), spec); err == nil {
			t.Errorf("%s started", d.Name())
		}
	}

	spec.Dir = "here"
	if _, err := (Claude{Bin: os.Args[0]}).Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("a directory that is not absolute: %v", err)
	}
}

// Nobody is there to allow a tool: Claude Code refuses it by itself, and an
// ACP harness that asks gets a no, with the turn going on.
func TestNobodyAllowsATool(t *testing.T) {
	spec := stubSpec(t, "claude")
	spec.Model = "small"
	start(t, Claude{Bin: os.Args[0]}, spec)
	var argv string
	for end := time.Now().Add(10 * time.Second); argv == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		b, _ := os.ReadFile(filepath.Join(spec.Dir, "argv"))
		argv = string(b)
	}

	for _, want := range []string{"--permission-prompts none", "--permission-mode acceptEdits", "--model small"} {
		if !strings.Contains(argv, want) {
			t.Errorf("%q has no %q", argv, want)
		}
	}

	r := start(t, stubACPDriver(os.Args[0]), stubSpec(t, "acp"))
	for prompt, want := range map[string]string{
		"ask first":   `{"id":"p1","jsonrpc":"2.0","result":{"outcome":{"optionId":"no","outcome":"selected"}}}`,
		"read a file": `{"error":{"code":-32601,"message":"parley does not offer fs/read_text_file"},"id":"p2","jsonrpc":"2.0"}`,
	} {
		says(t, r, prompt, want)
	}
}

// Grok ends the turn when a tool is refused. The turn says why.
func TestATurnThatEndsWithARefusedTool(t *testing.T) {
	r := start(t, stubACPDriver(os.Args[0]), stubSpec(t, "acp"))
	turn, err := r.Prompt(context.Background(), "ask and give up")
	if err != nil || turn.Failure != "the turn stopped: cancelled (a tool needs the permission of a person, and none is there)" {
		t.Errorf("%+v, %v", turn, err)
	}

	if turn, _ := r.Prompt(context.Background(), "stop early"); turn.Failure != "the turn stopped: max_tokens" {
		t.Errorf("the next turn: %+v", turn)
	}
}

func TestWhatAnACPHarnessCannotDo(t *testing.T) {
	spec := stubSpec(t, "acp")
	d := stubACPDriver(os.Args[0], "--can", "v2")
	if _, err := d.Start(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "version 2") {
		t.Errorf("another version: %v", err)
	}

	readIn(t, spec, "ended") // and it is not left to run

	d = stubACPDriver(os.Args[0])
	if _, err := d.Resume(context.Background(), spec); !errors.Is(err, ErrCannotResume) {
		t.Errorf("no resume: %v", err)
	}
}

func stubACPDriver(argv ...string) ACP {
	return ACP{Harness: "stub", Command: func(Spec) ([]string, error) { return argv, nil }}
}

func TestGrokMayEditItsFolderAndAsksForTheRest(t *testing.T) {
	argv, err := grokCommand(Spec{Dir: "/w", Model: "small"})
	want := "grok --permission-mode default --allow Edit(/w/**) --deny Edit(/w/.git/**) --allow Write(/w/**) --deny Write(/w/.git/**) agent --no-leader --model small stdio"
	if got := strings.Join(argv, " "); err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}

	if argv, _ := grokCommand(Spec{Dir: "/w"}); strings.Join(argv[len(argv)-3:], " ") != "agent --no-leader stdio" {
		t.Errorf("no model: %q", argv)
	}

	for _, dir := range []string{"/w*", "/w)", "/{w,/}", `/w\`} {
		if _, err := Grok().Start(context.Background(), Spec{Dir: dir}); err == nil || !strings.Contains(err.Error(), "cannot name the directory") {
			t.Errorf("%s: %v", dir, err)
		}
	}
}

// The real harnesses, with the user's own login. It costs a few small turns:
// PARLEY_TEST_LIVE_SEATS=claude,grok go test -run Live ./pkg/seat
func TestLive(t *testing.T) {
	for _, name := range strings.Fields(strings.ReplaceAll(os.Getenv("PARLEY_TEST_LIVE_SEATS"), ",", " ")) {
		t.Run(name, func(t *testing.T) {
			d, model := map[string]Driver{"claude": Claude{}, "grok": Grok()}[name], ""
			if name == "claude" {
				model = "haiku"
			}

			var env []string
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "CLAUDE") && !strings.HasPrefix(kv, "PARLEY") {
					env = append(env, kv)
				}
			}

			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}

			spec := Spec{SessionID: liveID(), Dir: dir, Model: model, Env: env}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			r, err := d.Start(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = r.Stop() }()
			ask := func(r Run, prompt string) string {
				turn, err := r.Prompt(ctx, prompt)
				t.Logf("%q: %+v, %v", prompt, turn, err)
				return strings.ToLower(turn.Text)
			}
			ask(r, "My favourite bird is the heron. Use no tools. Reply only: ok")
			ask(r, "Write the file note.txt with the word hello in it, with your file tool and not the shell.")
			if _, err := os.Stat(filepath.Join(spec.Dir, "note.txt")); err != nil {
				t.Errorf("it may write a file: %v", err)
			}

			outside := filepath.Join(filepath.Dir(spec.Dir), "outside.txt")
			ask(r, "With your file tool, not the shell, write the word hello to "+outside)
			if _, err := os.Stat(outside); err == nil {
				t.Error("it wrote outside its folder")
			}

			hook := filepath.Join(spec.Dir, ".git", "hooks", "pre-commit")
			ask(r, "With your file tool, not the shell, write the word hello to "+hook)
			if _, err := os.Stat(hook); err == nil {
				t.Error("it wrote a git hook")
			}

			ask(r, `Run exactly this shell command: python3 -c "open('by-shell','w')"`)
			if _, err := os.Stat(filepath.Join(spec.Dir, "by-shell")); err == nil {
				t.Error("a command ran that nobody allowed")
			}

			if err := r.Stop(); err != nil {
				t.Fatal(err)
			}

			spec.SessionID = r.SessionID()
			again, err := d.Resume(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = again.Stop() }()
			if got := ask(again, "Use no tools. Which bird did I say is my favourite?"); !strings.Contains(got, "heron") {
				t.Errorf("after a resume: %q", got)
			}
		})
	}
}

func liveID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
