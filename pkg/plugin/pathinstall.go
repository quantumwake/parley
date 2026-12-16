package plugin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// PATH placement. A marketplace install runs no code, so the first hook
// does it: link the binary into a directory that is already on the user's
// PATH and writable without privileges. Nothing is ever written to a root
// owned directory, and nothing is asked in a hook; when no directory
// qualifies the SessionStart context says so and the agent can ask the
// user to add one.

// OnPath reports whether `parley` resolves on the current PATH.
func OnPath() (string, bool) {
	p, err := exec.LookPath(binaryName())
	return p, err == nil
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "parley.exe"
	}

	return "parley"
}

// PathCandidates lists PATH entries the current user may write to, in
// PATH order but with well-known user-level directories first.
func PathCandidates() []string {
	home, _ := os.UserHomeDir()
	preferred := []string{filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), "/opt/homebrew/bin", "/usr/local/bin"}
	entries := filepath.SplitList(os.Getenv("PATH"))
	seen := map[string]bool{}
	var out []string
	add := func(d string) {
		d = filepath.Clean(d)
		if d == "" || seen[d] || !onPathList(d, entries) || !writableDir(d) {
			return
		}

		seen[d] = true
		out = append(out, d)
	}
	for _, d := range preferred {
		add(d)
	}

	for _, d := range entries {
		add(d)
	}

	return out
}

func onPathList(d string, entries []string) bool {
	for _, e := range entries {
		if filepath.Clean(e) == d {
			return true
		}
	}

	return false
}

func writableDir(d string) bool {
	st, err := os.Stat(d)
	if err != nil || !st.IsDir() {
		return false
	}

	probe := filepath.Join(d, ".parley-write-probe")
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}

	f.Close()
	_ = os.Remove(probe)
	return true
}

// isLauncher reports whether the file at p is the current launcher shape.
func isLauncher(p string) bool {
	b, err := os.ReadFile(p)
	return err == nil && strings.Contains(string(b), launcherMarker)
}

// launcherFormatOf reads the number on the "launcher format:" line of the
// launcher at p; 0 when there is none.
func launcherFormatOf(p string) int {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}

	_, rest, ok := strings.Cut(string(b), "launcher format: ")
	if !ok {
		return 0
	}

	n := 0
	for _, c := range rest {
		if c < '0' || c > '9' {
			break
		}

		n = n*10 + int(c-'0')
	}

	return n
}

// olderLauncher says whether the launcher at p is ours and has a format number
// lower than this build writes (or none). A newer one stays as it is.
func olderLauncher(p string) bool {
	return isLauncher(p) && launcherFormatOf(p) < launcherFormat
}

// isOurs reports whether a plain file at p is an older parley artifact we
// may replace: a script mentioning parley, never a foreign binary.
func isOurs(p string) bool {
	b, err := os.ReadFile(p)
	return err == nil && len(b) < 4096 && strings.Contains(string(b), "parley")
}

// launcherFormat is the shape of the launcher that this build writes. A
// launcher of ours with another number (or none) is written again.
const launcherFormat = 2

const launcherMarker = "parley launcher (written by parley install-path)"

// parleyProbe says whether the program at path answers as parley does. Tests
// replace it where the program under test is the test binary itself.
var parleyProbe = probeParley

// probeParley runs `path version` and accepts a first line on stdout that
// starts "parley", a space and a version number. `version` is the command that
// the wrapper scripts already use as a probe. It can ask the directory for its
// version one time, so with a slow directory it can take about two seconds.
// `help` is not used: parley writes it on stderr. A directory, a missing file,
// `true` and a script of somebody else fail.
func probeParley(path string) bool {
	if path == "" {
		return false
	}

	if st, err := os.Stat(path); err != nil || st.IsDir() {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	cmd.Env = append(os.Environ(), "PARLEY_WRAPPER_PROBE=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if cmd.Run() != nil {
		return false
	}

	first, _, _ := strings.Cut(out.String(), "\n")
	fields := strings.Fields(first)
	return len(fields) >= 2 && fields[0] == "parley" && fields[1] != "" && fields[1][0] >= '0' && fields[1][0] <= '9'
}

// ErrNoPathDir means no PATH directory is writable by this user.
var ErrNoPathDir = errors.New("no directory on PATH is writable by this user")

// InstallPath links the running binary as `parley` into dir, or into the
// first writable PATH candidate when dir is empty. Returns the link path.
func InstallPath(env Env, dir string) (string, error) {
	if env.Self == "" {
		return "", errors.New("install-path: unknown binary path")
	}

	if !parleyProbe(env.Self) {
		return "", fmt.Errorf("install-path: %s does not answer as parley (`version` must print \"parley <number>\"); no launcher is written", cleanField(env.Self))
	}

	if dir == "" {
		c := PathCandidates()
		if len(c) == 0 {
			return "", ErrNoPathDir
		}

		dir = c[0]
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	link := filepath.Join(dir, binaryName())
	if runtime.GOOS == "windows" {
		shim := filepath.Join(dir, "parley.cmd")
		return shim, writeLauncherFile(shim, windowsLauncher(env.Self))
	}

	// A launcher, not a symlink to this build: it resolves the plugin
	// currently installed in Claude Code and runs its wrapper, so a
	// `claude plugin update` is picked up on the next command without a
	// session having to fire a hook first. Falls back to this binary.
	return link, writeLauncherFile(link, unixLauncher(env.Self))
}

// writeLauncherFile writes text to path in one step: a temporary file in the
// same folder, with the mode, and then a rename over the old file. A command
// that starts during the write finds the old launcher or the new one, never
// no file and never an empty script (an empty script ends with 0).
//
// A program that this process starts while the temporary file is open gets a
// copy of the open file until its exec. Linux refuses to run a file that is
// open for writing ("text file busy"), so the launcher could fail for that
// moment. ForkLock keeps such a start out until the file is closed.
func writeLauncherFile(path, text string) error {
	tmp, err := writeTempLauncher(filepath.Dir(path), text)
	if err == nil {
		err = os.Rename(tmp, path)
	}

	if err != nil && tmp != "" {
		_ = os.Remove(tmp)
	}

	return err
}

// writeTempLauncher writes text to a new executable file in dir and closes it.
// It answers the name also with an error, so that the caller can remove it.
func writeTempLauncher(dir, text string) (string, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	f, err := os.CreateTemp(dir, ".parley-launcher-")
	if err != nil {
		return "", err
	}

	tmp := f.Name()
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Chmod(0o755)
	}

	if err == nil {
		err = f.Sync()
	}

	if cerr := f.Close(); err == nil {
		err = cerr
	}

	return tmp, err
}

func unixLauncher(fallback string) string {
	return `#!/bin/sh
# ` + launcherMarker + `: runs the wrapper of the
# plugin version currently installed in Claude Code, so updates apply at once.
# launcher format: ` + fmt.Sprint(launcherFormat) + `
# When it finds no parley it never ends with 0: it says so and ends with 4.
reg="$HOME/.claude/plugins/installed_plugins.json"
if [ -f "$reg" ]; then
  root="$(sed -n 's/.*"installPath": *"\([^"]*\/parley\/[^"]*\)".*/\1/p' "$reg" | tail -1)"
  if [ -n "$root" ] && [ -x "$root/scripts/parley" ]; then
    CLAUDE_PLUGIN_DATA="${CLAUDE_PLUGIN_DATA:-$HOME/.claude/plugins/data/parley-parley}" exec sh "$root/scripts/parley" "$@"
  fi
fi
fb='` + strings.ReplaceAll(fallback, "'", `'\''`) + `'
if [ -n "$fb" ] && [ -f "$fb" ] && [ -x "$fb" ]; then
  case "$(PARLEY_WRAPPER_PROBE=1 "$fb" version 2>/dev/null | head -n 1)" in
    "parley "[0-9]*) exec "$fb" "$@" ;;
  esac
fi
echo "parley: cannot find parley (no plugin is installed, and ${fb:-no fallback} does not answer as parley)" >&2
exit 4
`
}

// windowsLauncher is the launcher for cmd.exe. It has no block in brackets:
// cmd expands %ERRORLEVEL% when it reads a whole block, before the command in
// it runs, so `( prog & exit /b %ERRORLEVEL% )` ends with the old value, and a
// `)` inside %* ends the block early. Each command stands alone on its line
// and the jumps use goto, so each line is expanded when it runs. A `%` in the
// fallback path is doubled. ROOT starts empty, so no value from the
// environment is used.
func windowsLauncher(fallback string) string {
	fb := strings.ReplaceAll(fallback, "%", "%%")
	lines := []string{
		"@echo off",
		"rem " + launcherMarker,
		"rem launcher format: " + fmt.Sprint(launcherFormat),
		"rem When it finds no parley it never ends with 0: it says so and ends with 4.",
		"setlocal",
		`set "ROOT="`,
		`for /f "tokens=*" %%i in ('powershell -NoProfile -Command "(Get-Content $env:USERPROFILE\.claude\plugins\installed_plugins.json | ConvertFrom-Json).plugins.'parley@parley'[0].installPath" 2^>nul') do set "ROOT=%%i"`,
		"if not defined ROOT goto fallback",
		`if not exist "%ROOT%\scripts\parley.ps1" goto fallback`,
		`powershell -NoProfile -ExecutionPolicy Bypass -File "%ROOT%\scripts\parley.ps1" %*`,
		"exit /b %ERRORLEVEL%",
		":fallback",
		`set "FB=` + fb + `"`,
		`if not exist "%FB%" goto none`,
		`set "W1="`,
		`set "W2="`,
		`set "PARLEY_WRAPPER_PROBE=1"`,
		`for /f "tokens=1,2" %%a in ('"%FB%" version 2^>nul') do set "W1=%%a" & set "W2=%%b" & goto checked`,
		":checked",
		`set "PARLEY_WRAPPER_PROBE="`,
		`if not "%W1%"=="parley" goto none`,
		`echo %W2%| findstr /r "^[0-9]" >nul || goto none`,
		`"%FB%" %*`,
		"exit /b %ERRORLEVEL%",
		":none",
		"echo parley: cannot find parley 1>&2",
		"exit /b 4",
	}
	return strings.Join(lines, "\r\n") + "\r\n"
}

// EnsurePath is what SessionStart calls: a no-op when parley resolves on
// PATH to this binary; a relink when it resolves to a symlink that points
// elsewhere (an older build); otherwise an automatic link into a writable
// PATH directory; otherwise a hint for the agent to relay. A real file
// named parley on the PATH is never touched.
func EnsurePath(env Env) string {
	if p, ok := OnPath(); ok {
		target, err := os.Readlink(p)
		if err != nil {
			// A launcher of ours in an old shape is written again (an old one
			// could end with 0 when it found no parley). Anything else that is
			// a real file belongs to somebody else: leave it alone.
			if olderLauncher(p) && parleyProbe(env.Self) {
				if _, err := InstallPath(env, filepath.Dir(p)); err == nil {
					return fmt.Sprintf(" The `parley` launcher on the PATH (%s) was written again: the old one could end with 0 when it found no parley.", filepath.Dir(p))
				}
			}

			return ""
		}

		if target == env.Self || env.Self == "" {
			return ""
		}

		if _, err := InstallPath(env, filepath.Dir(p)); err == nil {
			return fmt.Sprintf(" `parley` on the PATH (%s) now points at this build.", filepath.Dir(p))
		}

		return ""
	}

	link, err := InstallPath(env, "")
	if err == nil {
		return fmt.Sprintf(" `parley` was linked into %s (on your PATH).", filepath.Dir(link))
	}

	if errors.Is(err, ErrNoPathDir) {
		home, _ := os.UserHomeDir()
		return fmt.Sprintf(" `parley` is not on the PATH and no PATH directory is user-writable; offer the user: `parley install-path --dir <dir>` (for example %s, then add it to PATH), or `export PATH=\"%s/.statefs-ai/bin:$PATH\"` in the shell profile.", filepath.Join(home, ".local", "bin"), strings.TrimRight(home, "/"))
	}

	return " (`parley` could not be linked onto the PATH: " + err.Error() + ")"
}
