package plugin

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// These tests run the real PATH launcher (cmd.exe) and the real
// scripts/parley.ps1 (PowerShell) on Windows, and are skipped everywhere
// else. The CI job windows-launcher runs them on a windows runner. The code
// of the program must come out of every layer: program, parley.ps1, powershell
// -File, the launcher, cmd /c.

// fakeSource is a program that answers as parley does: `version` prints one
// line on stdout, `help` prints many lines on stderr (like the true one),
// anything else prints a
// line and ends with the code in FAKE_EXIT.
const fakeSource = `package main

import (
	"fmt"
	"os"
	"strconv"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("parley 9.9.9")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "help" {
		for i := 0; i < 40; i++ {
			fmt.Fprintln(os.Stderr, "parley 9.9.9 help line", i)
		}
		return
	}
	fmt.Println("fake ran", os.Args[1:])
	n, _ := strconv.Atoi(os.Getenv("FAKE_EXIT"))
	os.Exit(n)
}
`

func needWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("needs cmd.exe and PowerShell")
	}
}

// goBuild builds a package into out with the repo's own go tool.
func goBuild(t *testing.T, dir, out string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", append([]string{"build", "-o", out}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=vendor")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, b)
	}
}

func buildFake(t *testing.T) string {
	t.Helper()
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte(fakeSource), 0o644)
	_ = os.WriteFile(filepath.Join(src, "go.mod"), []byte("module fake\n\ngo 1.21\n"), 0o644)
	out := filepath.Join(t.TempDir(), "parley.exe")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fake: %v\n%s", err, b)
	}

	return out
}

func buildTrueParley(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "parley.exe")
	goBuild(t, "../..", out, "./cmd/parley")
	return out
}

func codeOf(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	b, err := cmd.CombinedOutput()
	if err == nil {
		return 0, string(b)
	}

	ee, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("%v", err)
	}

	return ee.ExitCode(), string(b)
}

// pluginRoot lays out a plugin root with the real parley.ps1, and a data
// directory whose bin\parley.exe is prog (copied; "" leaves none).
func pluginRoot(t *testing.T, prog string) (root, data string) {
	t.Helper()
	root, data = t.TempDir(), t.TempDir()
	for _, d := range []string{filepath.Join(root, "scripts"), filepath.Join(root, "cmd", "parley"), filepath.Join(data, "bin")} {
		_ = os.MkdirAll(d, 0o755)
	}

	ps1, err := os.ReadFile("../../scripts/parley.ps1")
	if err != nil {
		t.Fatal(err)
	}

	_ = os.WriteFile(filepath.Join(root, "scripts", "parley.ps1"), ps1, 0o644)
	_ = os.WriteFile(filepath.Join(root, "cmd", "parley", "VERSION"), []byte("0.0.1\n"), 0o644)
	if prog != "" {
		b, err := os.ReadFile(prog)
		if err != nil {
			t.Fatal(err)
		}

		_ = os.WriteFile(filepath.Join(data, "bin", "parley.exe"), b, 0o755)
	}

	return root, data
}

func winEnv(home, data string, extra ...string) []string {
	env := append(os.Environ(), "USERPROFILE="+home, "HOME="+home, "CLAUDE_PLUGIN_DATA="+data)
	return append(env, extra...)
}

// powershell -File parley.ps1 gives the code of the program.
func TestWindowsPowerShellWrapperGivesTheCodeOfTheProgram(t *testing.T) {
	needWindows(t)
	fake := buildFake(t)
	for _, want := range []int{0, 1, 2, 4} {
		root, data := pluginRoot(t, fake)
		cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", filepath.Join(root, "scripts", "parley.ps1"), "approve", "check", "x")
		cmd.Env = winEnv(t.TempDir(), data, "FAKE_EXIT="+strconv.Itoa(want))
		if code, out := codeOf(t, cmd); code != want || !strings.Contains(out, "fake ran") {
			t.Errorf("exit %d, want %d: %s", code, want, out)
		}
	}
}

// fakeGH is gh when it is not signed in: it writes on stderr and ends with 1.
const fakeGH = `package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "You are not logged into any GitHub hosts. To log in, run: gh auth login")
	os.Exit(1)
}
`

// buildFakeGH builds gh.exe into a new directory and returns the directory.
func buildFakeGH(t *testing.T) string {
	t.Helper()
	src, bin := t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte(fakeGH), 0o644)
	_ = os.WriteFile(filepath.Join(src, "go.mod"), []byte("module fakegh\n\ngo 1.21\n"), 0o644)
	cmd := exec.Command("go", "build", "-o", filepath.Join(bin, "gh.exe"), ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build gh: %v\n%s", err, b)
	}

	return bin
}

// closedRun runs parley.ps1 with the network closed and returns its code and
// output. The released script has no switch for an address (that would move
// the program and its checksums together), so the test closes the way in from
// outside: a function Invoke-WebRequest that fails stands in front of the
// cmdlet (a script run with & sees the functions of its caller), and gh, when
// it is on the PATH, is the fake that is not signed in. The script runs with
// the same parameters as the others, from -Command in place of -File only for
// this reason.
func closedRun(t *testing.T, root, data string, withGH bool, extra ...string) (int, string) {
	t.Helper()
	env := winEnv(t.TempDir(), data, extra...)
	if withGH {
		env = append(env, "PATH="+buildFakeGH(t)+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	script := "function Invoke-WebRequest { throw 'the network is closed in this test' }; " +
		"& '" + filepath.Join(root, "scripts", "parley.ps1") + "' approve check x; exit $LASTEXITCODE"
	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.Env = env
	return codeOf(t, cmd)
}

// A program that cannot start, and no program at all, never end with 0; and
// "no program" ends with 4 although gh is on the PATH and not signed in
// (Windows PowerShell 5 makes an error of its stderr text, and under Stop the
// script ended with 1, which means "a true no" to `approve check`).
func TestWindowsPowerShellWrapperNeverEndsWithZeroWithoutAProgram(t *testing.T) {
	needWindows(t)
	t.Run("cannot start", func(t *testing.T) {
		root, data := pluginRoot(t, "")
		_ = os.WriteFile(filepath.Join(data, "bin", "parley.exe"), []byte("this is not a program"), 0o755)
		if code, out := closedRun(t, root, data, true); code != 4 {
			t.Errorf("a program that cannot start: exit %d, want 4: %s", code, out)
		}
	})
	t.Run("no program, gh not signed in", func(t *testing.T) {
		root, data := pluginRoot(t, "")
		_ = os.WriteFile(filepath.Join(root, "cmd", "parley", "VERSION"), []byte("999.0.0\n"), 0o644)
		if code, out := closedRun(t, root, data, true); code != 4 {
			t.Errorf("no program: exit %d, want 4: %s", code, out)
		}
	})
	t.Run("no program, no gh", func(t *testing.T) {
		root, data := pluginRoot(t, "")
		_ = os.WriteFile(filepath.Join(root, "cmd", "parley", "VERSION"), []byte("999.0.0\n"), 0o644)
		if code, out := closedRun(t, root, data, false); code != 4 {
			t.Errorf("no program, no gh: exit %d, want 4: %s", code, out)
		}
	})
	t.Run("an older program, the way without gh", func(t *testing.T) {
		// gh is not signed in and the network is closed, so the script runs
		// the installed older parley (the fake says 9.9.9) and passes its code.
		root, data := pluginRoot(t, buildFake(t))
		_ = os.WriteFile(filepath.Join(root, "cmd", "parley", "VERSION"), []byte("999.0.0\n"), 0o644)
		if code, out := closedRun(t, root, data, true, "FAKE_EXIT=2"); code != 2 || !strings.Contains(out, "fake ran") {
			t.Errorf("older program: exit %d, want 2: %s", code, out)
		}
	})
}

// registry writes the Claude plugin list of home, naming root.
func registry(t *testing.T, home, root string) {
	t.Helper()
	dir := filepath.Join(home, ".claude", "plugins")
	_ = os.MkdirAll(dir, 0o755)
	b, _ := json.Marshal(map[string]any{"plugins": map[string]any{"parley@parley": []any{map[string]string{"installPath": root}}}})
	_ = os.WriteFile(filepath.Join(dir, "installed_plugins.json"), b, 0o644)
}

func writeLauncher(t *testing.T, fallback string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "parley.cmd")
	_ = os.WriteFile(p, []byte(windowsLauncher(fallback)), 0o755)
	return p
}

// cmd /c launcher: through the plugin (launcher, parley.ps1, program).
func TestWindowsLauncherGivesTheCodeThroughThePlugin(t *testing.T) {
	needWindows(t)
	fake := buildFake(t)
	for _, want := range []int{0, 1, 2, 4} {
		home := t.TempDir()
		root, data := pluginRoot(t, fake)
		registry(t, home, root)
		launcher := writeLauncher(t, filepath.Join(t.TempDir(), "missing.exe"))
		cmd := exec.Command("cmd", "/c", launcher, "approve", "check", "x")
		cmd.Env = winEnv(home, data, "FAKE_EXIT="+strconv.Itoa(want), "ROOT=C:\\from\\the\\environment")
		if code, out := codeOf(t, cmd); code != want || !strings.Contains(out, "fake ran") {
			t.Errorf("through the plugin: exit %d, want %d: %s", code, want, out)
		}
	}
}

// cmd /c launcher: through the fallback, which must answer help (with many
// lines) as parley does. Tried with the fake and with the true parley.exe.
func TestWindowsLauncherGivesTheCodeThroughTheFallback(t *testing.T) {
	needWindows(t)
	fake := buildFake(t)
	for _, want := range []int{0, 1, 2, 4} {
		launcher := writeLauncher(t, fake)
		cmd := exec.Command("cmd", "/c", launcher, "approve", "check", "x")
		cmd.Env = winEnv(t.TempDir(), t.TempDir(), "FAKE_EXIT="+strconv.Itoa(want))
		if code, out := codeOf(t, cmd); code != want || !strings.Contains(out, "fake ran") {
			t.Errorf("through the fallback: exit %d, want %d: %s", code, want, out)
		}
	}

	// The true parley.exe: the launcher must pass its own answer, whatever it
	// is. With no sign-in `approve check` is never a yes.
	real := buildTrueParley(t)
	home := t.TempDir()
	direct := exec.Command(real, "approve", "check", "x", "--channel", "c")
	direct.Env = winEnv(home, t.TempDir())
	want, out := codeOf(t, direct)
	if want == 0 {
		t.Fatalf("the true parley said yes with no sign-in: %s", out)
	}

	// `version` can end only with 0 and "parley <number>" in the true program.
	ver := exec.Command("cmd", "/c", writeLauncher(t, real), "version")
	ver.Env = winEnv(home, t.TempDir())
	if code, vout := codeOf(t, ver); code != 0 || !strings.HasPrefix(vout, "parley ") {
		t.Errorf("true parley version through the launcher: exit %d: %s", code, vout)
	}

	via := exec.Command("cmd", "/c", writeLauncher(t, real), "approve", "check", "x", "--channel", "c")
	via.Env = winEnv(home, t.TempDir())
	// "Not signed in" and "no parley found" are both 4, so the text decides:
	// the output through the launcher must be the true program's own.
	if code, out2 := codeOf(t, via); code != want || out2 != out || strings.Contains(out2, "cannot find parley") {
		t.Errorf("true parley through the fallback: exit %d, want %d; output %q, direct %q", code, want, out2, out)
	}
}

// When no parley is found the launcher ends with 4, never 0.
func TestWindowsLauncherRefusesWhatIsNotParley(t *testing.T) {
	needWindows(t)
	dir := t.TempDir()
	notParley := filepath.Join(dir, "x.cmd")
	_ = os.WriteFile(notParley, []byte("@echo off\r\nexit /b 0\r\n"), 0o755)
	for name, fb := range map[string]string{"missing": filepath.Join(dir, "missing.exe"), "not parley": notParley} {
		cmd := exec.Command("cmd", "/c", writeLauncher(t, fb), "approve", "check", "x")
		cmd.Env = winEnv(t.TempDir(), t.TempDir())
		if code, out := codeOf(t, cmd); code != 4 {
			t.Errorf("%s: exit %d, want 4: %s", name, code, out)
		}
	}
}
