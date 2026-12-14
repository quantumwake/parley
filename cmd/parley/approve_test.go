package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

// A command that is not understood is never a yes and never a no: exit 2,
// one line, and nothing is read.
func TestApproveCheckUsageIsNeverAYes(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"check"},
		{"check", "01Q"},
		{"check", "--channel", "platform"},
		{"check", "01Q", "--channel", "platform", "--needs", "deploy"},
		{"check", "01Q", "01R", "--channel", "platform"},
		{"check", "01Q", "--channel", "platform", "--bogus"},
		{"approve", "01Q", "--channel", "platform"},
		{"check", "01Q", "--channel"},
	} {
		var w bytes.Buffer
		code, err := cmdApprove(context.Background(), args, plugin.Env{}, &w)
		if err != nil || code != plugin.ApproveNoProof {
			t.Errorf("%q: exit %d, error %v", args, code, err)
		}

		if got := w.String(); !strings.HasPrefix(got, "no proof, do not act: ") || strings.Count(got, "\n") != 1 {
			t.Errorf("%q: the line is %q", args, got)
		}
	}
}

// The question id and the flags can stand in either order.
func TestApproveCheckTakesFlagsOnEitherSide(t *testing.T) {
	for _, args := range [][]string{
		{"check", "01Q", "--channel", "no-such-channel-xyz", "--needs", "merge"},
		{"check", "--channel", "no-such-channel-xyz", "--needs", "merge", "01Q"},
		{"check", "--channel", "no-such-channel-xyz", "01Q", "--needs", "merge"},
	} {
		t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
		var w bytes.Buffer
		_, err := cmdApprove(context.Background(), args, plugin.Env{DataDir: t.TempDir()}, &w)
		// The channel is read: it does not exist, so the command fails (exit 4), it is not a usage line.
		if err == nil || strings.Contains(w.String(), "usage:") {
			t.Errorf("%q: error %v, output %q", args, err, w.String())
		}
	}
}

// builtParley builds the real binary once for a test.
func builtParley(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "parley")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	return bin
}

// runParley runs the binary with an empty home, and answers the exit code.
func runParley(t *testing.T, bin string, stdout *os.File, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "STATEFS_AI_STORE=file:" + t.TempDir()}
	var buf bytes.Buffer
	if stdout != nil {
		cmd.Stdout = stdout
	} else {
		cmd.Stdout = &buf
	}

	cmd.Stderr = &buf
	err := cmd.Run()
	if err == nil {
		return 0, buf.String()
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), buf.String()
	}

	t.Fatal(err)
	return -1, ""
}

// Exit 0 is possible only from a true answer. Help, version, a missing
// argument, an unknown flag, a value that looks like a flag, and a closed
// stdout all end in a code that is not 0, at every place in the line.
func TestApproveCheckNeverEndsInZeroByHelp(t *testing.T) {
	bin := builtParley(t)
	flags := []string{"-h", "-help", "--help", "help", "--version", "-version", "version", "--bogus", "-x", "--", "--needs=--help", "--channel=-h"}
	var table [][]string
	table = append(table, []string{"approve"}, []string{"approve", "check"}, []string{"approve", "help"}, []string{"approve", "--help"}, []string{"approve", "-h"}, []string{"approve", "--version"}, []string{"approve", "version"})
	for _, f := range flags {
		table = append(table,
			[]string{"approve", f},
			[]string{"approve", "check", f},
			[]string{"approve", "check", "01Q", f},
			[]string{"approve", "check", "01Q", "--channel", "platform", f},
			[]string{"approve", "check", "01Q", "--channel", "platform", "--needs", "merge", f},
			[]string{"approve", "check", f, "01Q", "--channel", "platform", "--needs", "merge"},
			[]string{"approve", "check", "01Q", "--channel", f},
			[]string{"approve", "check", "01Q", "--channel", "platform", "--needs", f},
			[]string{"approve", "check", "01Q", f, "platform"},
		)
	}

	for _, args := range table {
		code, out := runParley(t, bin, nil, args...)
		if code == 0 {
			t.Errorf("%q ended with exit 0:\n%s", args, out)
		}

		if strings.HasPrefix(args[0], "approve") && len(args) > 1 && args[1] == "check" && code != 2 && code != 3 && code != 4 {
			t.Errorf("%q: exit %d", args, code)
		}
	}

	// Help in front of, or around, the command: with check among the
	// arguments, help ends with 2. `parley help approve` alone may show help.
	for _, args := range [][]string{
		{"--help", "approve", "check", "01Q", "--channel", "platform"},
		{"-h", "approve", "check", "01Q"},
		{"help", "approve", "check", "01Q", "--channel", "platform"},
		{"help", "approve", "check"},
		{"--profile", "x", "--help", "approve", "check", "01Q"},
		{"--profile", "x", "help", "approve", "check", "01Q"},
		{"conversation", "approve", "check", "01Q", "--channel", "platform", "-h"},
		{"conversation", "approve", "check", "--help"},
		{"approve", "check", "help"},
		{"check", "approve", "--help"},
	} {
		if code, out := runParley(t, bin, nil, args...); code != 2 {
			t.Errorf("%q: exit %d, want 2:\n%s", args, code, out)
		}
	}

	// What the guide says about help, against the built program: these show
	// the general help and end with 0 (a 0 that is not a yes); the others end
	// with 2. Keep this and the guide the same.
	for _, args := range [][]string{{"help", "approve"}, {"--help", "approve"}, {"-h", "approve"}} {
		if code, out := runParley(t, bin, nil, args...); code != 0 {
			t.Errorf("%q: exit %d, the guide says 0:\n%s", args, code, out)
		}
	}

	// The same with the option on a profile flag in front.
	if code, _ := runParley(t, bin, nil, "--profile", "x", "approve", "check", "01Q", "--help"); code == 0 {
		t.Errorf("a profile flag in front gave exit 0")
	}

	// A closed standard output: the line cannot be read, so there is no yes.
	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}

	closed.Close()
	if code, _ := runParley(t, bin, closed, "approve", "check", "01Q", "--channel", "platform", "--needs", "merge"); code == 0 {
		t.Errorf("a closed stdout gave exit 0")
	}
}

// An error is never exit 0 inside the command, so a caller that forgets the
// error is safe. A cancelled context is an error.
func TestApproveCheckErrorsAreNeverZero(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	t.Setenv("STATEFS_AI_STORE", "file:"+t.TempDir())
	for _, args := range [][]string{
		{"check", "01Q", "--channel", "platform", "--needs", "merge"},
		{"check", "01Q", "--channel", "platform"},
	} {
		var w bytes.Buffer
		code, err := cmdApprove(ctx, args, plugin.Env{DataDir: t.TempDir()}, &w)
		if code == 0 || !errors.Is(err, context.Canceled) {
			t.Errorf("%q: exit %d, error %v", args, code, err)
		}
	}

	// An error from the channel read: the code is not 0 either.
	var w bytes.Buffer
	code, err := cmdApprove(context.Background(), []string{"check", "01Q", "--channel", "no-such-channel-xyz"}, plugin.Env{DataDir: t.TempDir()}, &w)
	if code == 0 || err == nil {
		t.Errorf("a channel that is not there: exit %d, error %v", code, err)
	}
}
