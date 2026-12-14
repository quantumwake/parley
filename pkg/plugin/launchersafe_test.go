package plugin

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// fakeParleyScript is a script that answers as parley does: `version` prints
// one line on stdout, `help` prints on STDERR (as cmd/parley/main.go does), and
// anything else prints line and ends with code. A fake is never the only
// proof: trueParley builds the real program for the tests that need it.
func fakeParleyScript(t *testing.T, dir, name, line string, code int) string {
	t.Helper()
	p := filepath.Join(dir, name)
	body := "#!/bin/sh\ncase \"$1\" in version) echo 'parley 9.9.9'; exit 0;; help) echo 'parley 9.9.9  (agent sessions and org channels on statefs)' >&2; exit 0;; esac\n"
	if line != "" {
		body += "echo '" + line + "'\n"
	}

	body += "exit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	return p
}

// runInstallLauncher writes the launcher with this fallback and runs `parley approve
// check x` with a home that holds the given plugin list.
func runInstallLauncher(t *testing.T, fallback string, plugins *string, pluginExit int) (int, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	home := t.TempDir()
	dir := t.TempDir()
	script := filepath.Join(dir, "parley")
	if err := os.WriteFile(script, []byte(unixLauncher(fallback)), 0o755); err != nil {
		t.Fatal(err)
	}

	if plugins != nil {
		root := filepath.Join(home, ".claude", "plugins", "cache", "parley", "parley", "9.9.9")
		reg := strings.ReplaceAll(*plugins, "ROOT", root)
		_ = os.MkdirAll(filepath.Join(home, ".claude", "plugins"), 0o755)
		_ = os.WriteFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), []byte(reg), 0o644)
		if pluginExit >= 0 {
			_ = os.MkdirAll(filepath.Join(root, "scripts"), 0o755)
			fakeParleyScript(t, filepath.Join(root, "scripts"), "parley", "approved: dana approved X.", pluginExit)
		}
	}

	cmd := exec.Command("/bin/sh", script, "approve", "check", "x", "--channel", "c")
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !asExit(err, &ee) {
			t.Fatal(err)
		}

		code = ee.ExitCode()
	}

	return code, out.String(), errb.String()
}

func asExit(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	*target = ee
	return ok
}

// The launcher never ends with 0 when it does not find parley.
func TestLauncherNeverSaysYesWithoutParley(t *testing.T) {
	good := `{"plugins":{"parley@parley":[{"installPath":"ROOT"}]}}`
	broken := `{"plugins": [`
	empty := ``
	other := `{"plugins":{"other@x":[{"installPath":"/nowhere/other"}]}}`
	bin := t.TempDir()
	parley := fakeParleyScript(t, bin, "parley-good", "no proof, do not act: x", 2)
	notParley := filepath.Join(bin, "not-parley")
	_ = os.WriteFile(notParley, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	silent := filepath.Join(bin, "silent")
	_ = os.WriteFile(silent, []byte("#!/bin/sh\necho hello\nexit 0\n"), 0o755)

	// The plugin is there: its wrapper runs.
	if code, out, _ := runInstallLauncher(t, "/usr/bin/true", &good, 0); code != 0 || !strings.Contains(out, "approved: dana") {
		t.Fatalf("the plugin did not run: %d %q", code, out)
	}

	for name, c := range map[string]struct {
		fallback string
		plugins  *string
		pluginEx int
	}{
		"the plugin was removed":        {parley, &good, -1},
		"no plugin list":                {parley, nil, -1},
		"a broken list":                 {parley, &broken, -1},
		"an empty list":                 {parley, &empty, -1},
		"no parley in the list":         {parley, &other, -1},
		"the fallback is not there":     {filepath.Join(bin, "missing"), &broken, -1},
		"the fallback is true":          {"/usr/bin/true", &broken, -1},
		"the fallback is not parley":    {notParley, nil, -1},
		"the fallback says hello":       {silent, &empty, -1},
		"the fallback is a folder":      {bin, nil, -1},
		"no fallback named":             {"", nil, -1},
		"the plugin is gone, no parley": {filepath.Join(bin, "missing"), &good, -1},
	} {
		code, out, errText := runInstallLauncher(t, c.fallback, c.plugins, c.pluginEx)
		switch {
		case c.fallback == parley:
			if code != 2 || !strings.Contains(out, "no proof") {
				t.Errorf("%s: the fallback did not run: %d %q", name, code, out)
			}
		default:
			if code != 4 || out != "" || strings.Count(strings.TrimSpace(errText), "\n") != 0 || errText == "" {
				t.Errorf("%s: exit %d, stdout %q, stderr %q; want 4, no stdout, one line", name, code, out, errText)
			}
		}
	}
}

// InstallPath and EnsurePath refuse a program that is not parley.
func TestInstallPathRefusesAProgramThatIsNotParley(t *testing.T) {
	dir := t.TempDir()
	for _, self := range []string{"/usr/bin/true", "/bin/echo", filepath.Join(dir, "missing")} {
		target := t.TempDir()
		if _, err := InstallPath(Env{Self: self}, target); err == nil {
			t.Errorf("%s was installed as parley", self)
		}

		if _, err := os.Stat(filepath.Join(target, "parley")); err == nil {
			t.Errorf("%s: a launcher was written", self)
		}
	}

	good := fakeParleyScript(t, dir, "parley", "", 0)
	target := t.TempDir()
	link, err := InstallPath(Env{Self: good}, target)
	if err != nil || !isLauncher(link) {
		t.Fatalf("%v", err)
	}
}

// An old launcher of ours (it has the marker) is written again; a script of
// somebody else is not touched. A program that is not parley repairs nothing.
func TestEnsurePathRepairsOurOldLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	old := "#!/bin/sh\n# parley launcher (written by parley install-path): runs the wrapper of the\nexit_old=1\nexec \"/usr/bin/true\" \"$@\"\n"
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	link := filepath.Join(dir, "parley")
	good := fakeParleyScript(t, t.TempDir(), "parley", "", 0)

	_ = os.WriteFile(link, []byte(old), 0o755)
	if msg := EnsurePath(Env{Self: "/usr/bin/true"}); msg != "" {
		t.Errorf("a program that is not parley: %q", msg)
	}

	if b, _ := os.ReadFile(link); string(b) != old {
		t.Fatal("the old launcher was changed by a program that is not parley")
	}

	if msg := EnsurePath(Env{Self: good}); msg == "" {
		t.Error("the repair is silent")
	}

	b, _ := os.ReadFile(link)
	if string(b) != unixLauncher(good) || strings.Contains(string(b), "/usr/bin/true") {
		t.Fatalf("the old launcher was not written again:\n%s", b)
	}

	if msg := EnsurePath(Env{Self: good}); msg != "" {
		t.Errorf("a launcher of the present format is left alone: %q", msg)
	}

	mine := "#!/bin/sh\n# my own script about parley\nexec /usr/bin/true\n"
	_ = os.WriteFile(link, []byte(mine), 0o755)
	_ = EnsurePath(Env{Self: good})
	if b, _ := os.ReadFile(link); string(b) != mine {
		t.Fatal("a script of somebody else was changed")
	}
}

// The windows launcher has the marker, no block in brackets, and never puts
// %ERRORLEVEL% on the line of the command whose code it reports: cmd expands a
// whole block before it runs the commands in it, so the code would be the old
// one (usually 0). This runs on every system; the next test runs cmd.exe.
func TestWindowsLauncherText(t *testing.T) {
	for _, fb := range []string{`C:\bin\parley.exe`, `C:\100%\a (x86)\parley.exe`} {
		s := windowsLauncher(fb)
		if !strings.Contains(s, launcherMarker) || !strings.Contains(s, "exit /b 4") {
			t.Fatalf("%s", s)
		}

		if strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") || !strings.HasSuffix(s, "\r\n") {
			t.Errorf("the lines must end with CR LF only")
		}

		for _, line := range strings.Split(strings.TrimSuffix(s, "\r\n"), "\r\n") {
			if strings.HasPrefix(line, "rem ") || strings.HasPrefix(line, "for /f") {
				continue
			}

			if strings.ContainsAny(line, "()") && !strings.HasPrefix(line, "set \"FB=") {
				t.Errorf("a bracket on a line of the launcher: %q", line)
			}

			if strings.Contains(line, "%ERRORLEVEL%") && line != "exit /b %ERRORLEVEL%" {
				t.Errorf("%%ERRORLEVEL%% on the line of a command: %q", line)
			}
		}

		if strings.Contains(s, "set ROOT=") || !strings.Contains(s, "set \"ROOT=\"\r\n") {
			t.Errorf("ROOT must start empty")
		}

		if strings.Contains(fb, "%") && (strings.Contains(s, "100%\\") || !strings.Contains(s, "100%%\\")) {
			t.Errorf("a %% in the fallback path must be doubled")
		}
	}
}

// The form that the guide teaches, run with sh and with zsh. A pipe hides the
// exit code, and an empty output is not a yes, so the output must start with
// "approved: ".
const guideForm = `out="$(parley approve check 01JABC --channel platform --needs merge)" &&
  [ "${out#approved: }" != "$out" ] &&
  gh pr merge 42 --match-head-commit 154bec2deadbeef`

func TestTheGuideFormActsOnlyOnAYes(t *testing.T) {
	for _, shell := range []string{"sh", "zsh"} {
		if _, err := exec.LookPath(shell); err != nil {
			t.Logf("no %s here", shell)
			continue
		}

		for name, c := range map[string]struct {
			script string // the body of the fake parley
			acts   bool
		}{
			"a yes":                    {"echo 'approved: dana approved 01JABC (needs merge).'; exit 0", true},
			"a no":                     {"echo 'refused: dana refused 01JABC. Do not act.'; exit 1", false},
			"no proof":                 {"echo 'no proof, do not act: x'; exit 2", false},
			"an empty output with 0":   {"exit 0", false},
			"another text with 0":      {"echo 'hello'; exit 0", false},
			"a yes word in the middle": {"echo 'no proof: approved: x'; exit 0", false},
			"a yes and then an error":  {"echo 'approved: x'; exit 4", false},
			"the command is not there": {"", false},
		} {
			bin := t.TempDir()
			if c.script != "" {
				_ = os.WriteFile(filepath.Join(bin, "parley"), []byte("#!/bin/sh\n"+c.script+"\n"), 0o755)
			}

			log := filepath.Join(t.TempDir(), "gh.log")
			_ = os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755)
			cmd := exec.Command(shell, "-c", guideForm)
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + t.TempDir()}
			_ = cmd.Run()
			b, _ := os.ReadFile(log)
			ran := strings.Contains(string(b), "pr merge 42 --match-head-commit 154bec2deadbeef")
			if ran != c.acts {
				t.Errorf("%s, %s: gh ran=%v, want %v (%q)", shell, name, ran, c.acts, b)
			}
		}
	}
}

// scripts/parley.ps1 must not end with `exit $LASTEXITCODE` right after it
// ran a program: when the program did not start, $LASTEXITCODE is empty or old
// and the script would end with 0. Every run goes through Invoke-Parley.
func TestPowerShellWrapperChecksTheCodeOfAProgramThatDidNotStart(t *testing.T) {
	b, err := os.ReadFile("../../scripts/parley.ps1")
	if err != nil {
		t.Fatal(err)
	}

	s := string(b)
	for n, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "*> $null") || strings.Contains(line, "gh auth status *>") {
			t.Errorf("parley.ps1:%d runs a native program under Stop: %s", n+1, line)
		}

		if strings.Contains(line, "@args; exit $LASTEXITCODE") {
			t.Errorf("parley.ps1:%d runs a program and ends with its $LASTEXITCODE: %s", n+1, line)
		}
	}

	// No switch moves the address of the program: it would move the program and
	// its checksums together, and the checksum would protect nothing.
	if strings.Contains(s, "PARLEY_RELEASE") || strings.Contains(s, "$env:PARLEY") {
		t.Error("parley.ps1 has a switch for the release address")
	}

	for _, want := range []string{"$global:LASTEXITCODE = $null", "if ($null -eq $global:LASTEXITCODE)", "exit 4"} {
		if !strings.Contains(s, want) {
			t.Errorf("parley.ps1 lacks %q", want)
		}
	}
}

// A launcher with a higher format number stays; a lower or none is written
// again.
func TestEnsurePathWritesOnlyAnOlderLauncher(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	link := filepath.Join(dir, "parley")
	good := fakeParleyScript(t, t.TempDir(), "parley", "", 0)
	head := "#!/bin/sh\n# " + launcherMarker + ": x\n"
	for name, c := range map[string]struct {
		text    string
		rewrite bool
	}{
		"no number": {head + "exec /usr/bin/true\n", true},
		"lower":     {head + "# launcher format: " + strconv.Itoa(launcherFormat-1) + "\nexec /usr/bin/true\n", true},
		"same":      {head + "# launcher format: " + strconv.Itoa(launcherFormat) + "\nexec /usr/bin/true\n", false},
		"newer":     {head + "# launcher format: " + strconv.Itoa(launcherFormat+1) + "\nexec /usr/bin/true\n", false},
		"newer 10x": {head + "# launcher format: " + strconv.Itoa(launcherFormat*10+1) + "\nexec /usr/bin/true\n", false},
	} {
		_ = os.WriteFile(link, []byte(c.text), 0o755)
		_ = EnsurePath(Env{Self: good})
		b, _ := os.ReadFile(link)
		if (string(b) != c.text) != c.rewrite {
			t.Errorf("%s: rewritten=%v, want %v", name, string(b) != c.text, c.rewrite)
		}
	}
}

// While InstallPath writes the launcher again and again, commands that start
// find the old launcher or the new one: never no file, never an empty script
// (which ends with 0). Each run must end with the code of the program, 2.
func TestTheLauncherIsNeverMissingOrEmptyWhileItIsWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell launcher")
	}

	dir := t.TempDir()
	good := fakeParleyScript(t, t.TempDir(), "parley", "no proof", 2)
	link, err := InstallPath(Env{Self: good}, dir)
	if err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if _, err := InstallPath(Env{Self: good}, dir); err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()

	home := t.TempDir()
	bad := 0
	for i := 0; i < 150; i++ {
		cmd := exec.Command(link, "approve", "check", "x")
		cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		err := cmd.Run()
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 2 {
			bad++
			t.Errorf("run %d: %v, want exit 2", i, err)
			if bad > 5 {
				break
			}
		}
	}

	close(stop)
	<-done
}
