package plugin

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	trueOnce sync.Once
	truePath string
	trueErr  error
)

// trueParley builds the real parley program once for the package. A fake that
// stands for parley is never the only proof: the true program writes `help` on
// stderr, which a fake that writes on stdout hid (PR 5, review of 2026-12-14).
func trueParley(t *testing.T) string {
	t.Helper()
	trueOnce.Do(func() {
		dir, err := os.MkdirTemp("", "parley-true-")
		if err != nil {
			trueErr = err
			return
		}

		name := "parley"
		if runtime.GOOS == "windows" {
			name = "parley.exe"
		}

		truePath = filepath.Join(dir, name)
		cmd := exec.Command("go", "build", "-o", truePath, "./cmd/parley")
		cmd.Dir = "../.."
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=vendor")
		if b, err := cmd.CombinedOutput(); err != nil {
			trueErr = &buildError{err, string(b)}
		}
	})
	if trueErr != nil {
		t.Fatal(trueErr)
	}

	return truePath
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return "go build ./cmd/parley: " + e.err.Error() + "\n" + e.out }

// runCmd runs a command with the given env and returns its code and output.
func runCmd(t *testing.T, env []string, name string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = env
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	code := 0
	if err := cmd.Run(); err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("%v", err)
		}

		code = ee.ExitCode()
	}

	return code, o.String(), e.String()
}

func TestTheTrueParleyAnswersTheProbe(t *testing.T) {
	if !probeParley(trueParley(t)) {
		t.Fatal("the true parley does not pass the probe that install-path uses")
	}
}

// With the true parley: InstallPath writes the launcher, and the launcher in
// sh runs `version`, which in the true program can end only with 0 and the
// text "parley <number>".
func TestInstallPathWithTheTrueParley(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	real := trueParley(t)
	dir := t.TempDir()
	link, err := InstallPath(Env{Self: real}, dir)
	if err != nil {
		t.Fatalf("the true parley was refused: %v", err)
	}

	home := t.TempDir()
	code, out, errText := runCmd(t, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, "/bin/sh", link, "version")
	if code != 0 || !strings.HasPrefix(out, "parley ") {
		t.Fatalf("the launcher with the true parley: exit %d, %q, %q", code, out, errText)
	}

	// And a command that only the true program knows: it must reach it.
	code, out, _ = runCmd(t, []string{"HOME=" + home, "PATH=/usr/bin:/bin"}, "/bin/sh", link, "approve", "check", "x", "--channel", "c")
	if code == 0 || code == 4 && strings.Contains(out+errText, "cannot find parley") {
		t.Fatalf("approve check through the launcher: exit %d %q", code, out)
	}
}

// With the true parley: EnsurePath repairs the copy of the old launcher whose
// fallback is /usr/bin/true (the file the first review found on a real disk).
func TestEnsurePathRepairsTheOldLauncherWithTheTrueParley(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	real := trueParley(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	old := "#!/bin/sh\n# parley launcher (written by parley install-path): runs the wrapper of the\n" +
		"# plugin version currently installed in Claude Code, so updates apply at once.\n" +
		"reg=\"$HOME/.claude/plugins/installed_plugins.json\"\nexec \"/usr/bin/true\" \"$@\"\n"
	link := filepath.Join(dir, "parley")
	_ = os.WriteFile(link, []byte(old), 0o755)
	if msg := EnsurePath(Env{Self: real}); msg == "" {
		t.Fatal("the old launcher was not repaired with the true parley")
	}

	b, _ := os.ReadFile(link)
	if string(b) != unixLauncher(real) {
		t.Fatalf("the launcher is not the present one:\n%s", b)
	}

	code, out, _ := runCmd(t, []string{"HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}, "/bin/sh", link, "version")
	if code != 0 || !strings.HasPrefix(out, "parley ") {
		t.Fatalf("after the repair: exit %d %q", code, out)
	}
}
