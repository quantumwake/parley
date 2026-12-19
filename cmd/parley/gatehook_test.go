package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The Claude plugin's scripts/parley-gate and the script that `parley setup`
// writes for Codex, Cursor and Grok are one file.
func TestGateHookScriptIsThePluginsScript(t *testing.T) {
	b, err := os.ReadFile("../../scripts/parley-gate")
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(b, gateHookScript) {
		t.Fatal("scripts/parley-gate differs from cmd/parley/parley-gate.sh: copy one over the other")
	}
}

const (
	oldParley = "#!/bin/sh\n# a parley from before the gate: an unknown command prints the usage\necho 'usage: parley <command> [flags]' >&2\nexit 2\n"
	newParley = `#!/bin/sh
# a parley with the gate: it denies a line that holds "merge"
[ "$1 $2 $3 $4" = "gate check -- true" ] && { echo '{"allow":true,"reason":"not a gated command"}'; exit 0; }
in="$(cat)"
case "$in" in *merge*) echo "parley gate: new binary denies" >&2; exit 2 ;; esac
exit 0
`
)

// gateHookRig is a temp dir with a parley on PATH, the Claude plugin's
// layout (scripts/parley-gate beside scripts/parley, which runs the parley
// on PATH), and the script that setup writes for the other CLIs.
func gateHookRig(t *testing.T, parley string) (pluginScript, setupScript, exe string, env []string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	scripts := filepath.Join(dir, "plugin", "scripts")
	for _, d := range []string{bin, scripts} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	exe = filepath.Join(bin, "parley")
	files := map[string]string{
		exe:                                   parley,
		filepath.Join(scripts, "parley"):      "#!/bin/sh\nexec parley \"$@\"\n",
		filepath.Join(scripts, "parley-gate"): string(gateHookScript),
	}
	for p, text := range files {
		if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	command, err := gateHookCommand(dir, exe, "codex")
	if err != nil || !strings.Contains(command, `/.parley/hooks/parley-gate" codex "`) {
		t.Fatalf("%q %v", command, err)
	}

	env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+"/usr/bin:/bin")
	return filepath.Join(scripts, "parley-gate"), filepath.Join(dir, ".parley", "hooks", "parley-gate"), exe, env
}

// runGateHook runs a hook script as a CLI does: the hook JSON on stdin.
func runGateHook(t *testing.T, env []string, argv []string, command string) (int, string, string) {
	t.Helper()
	in, _ := json.Marshal(map[string]any{"session_id": "s", "hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}})
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin = env, bytes.NewReader(in)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	if e, ok := err.(*exec.ExitError); ok {
		code = e.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}

	return code, out.String(), errOut.String()
}

// With a parley that has no gate command, the hook of each CLI refuses the
// gated forms and lets every other command run.
func TestGateHookWithAnOldParley(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook script is sh")
	}

	plugin, setup, exe, env := gateHookRig(t, oldParley)
	adapters := map[string][]string{
		"claude": {plugin, "claude"},
		"codex":  {setup, "codex", exe},
		"cursor": {setup, "cursor", exe},
		"grok":   {setup, "grok", exe},
	}

	gatedForms := []string{
		"gh pr merge 31 -R acme/app --squash",
		"cd x && gh pr merge 31",
		"PARLEY_APPROVAL=1 PARLEY_CHANNEL=c gh pr merge 31",
		"gh release create v1 -R a/b", "gh release edit v1", "gh release delete v1 -y",
		"gh repo delete a/b --yes", "gh workflow run release.yml",
		"gh api -X DELETE repos/a/b/git/refs/heads/x", "gh api --method=PUT repos/a/b/pulls/1/merge",
		"gh api repos/a/b/pulls/1/merge -f sha=x",
		"git push origin main", "git push origin HEAD:master", "git -C /x push origin main",
		"git push --tags", "git push origin --delete old", "git push origin :old", "git push -f origin x", "git push origin +x",
		"git tag v1.2.3", "git -c a=b tag v1",
		"kubectl get pods", "bash -c 'helm list'", "echo ok\ngh pr merge 1",
	}
	plain := []string{"ls", "git status", "git push origin feature", "git push -u origin main-fix", "git commit -m 'add tag'", "go test ./...", "cat helmet.txt", "gh pr view 31"}

	for name, argv := range adapters {
		for _, c := range gatedForms {
			code, out, errOut := runGateHook(t, env, argv, c)
			if code != 2 || !strings.Contains(errOut, "parley is older than the plugin: upgrade parley; gated commands are refused until then") {
				t.Errorf("%s %q: exit %d, stderr %q", name, c, code, errOut)
			}

			want := `"permissionDecision":"deny"`
			if name == "cursor" {
				want = `"permission":"deny"`
			}

			if !strings.Contains(out, want) || !json.Valid([]byte(out)) {
				t.Errorf("%s %q: stdout %q", name, c, out)
			}
		}

		for _, c := range plain {
			code, out, errOut := runGateHook(t, env, argv, c)
			wantOut := ""
			if name == "cursor" {
				wantOut = "{}\n"
			}

			if code != 0 || out != wantOut {
				t.Errorf("%s %q: exit %d, stdout %q, stderr %q", name, c, code, out, errOut)
			}
		}
	}

	// A tool call with no command (a file edit) is not a shell command.
	cmd := exec.Command(plugin, "claude")
	cmd.Env, cmd.Stdin = env, strings.NewReader(`{"tool_input":{"file_path":"k.md","content":"kubectl get pods"}}`)
	if err := cmd.Run(); err != nil {
		t.Errorf("a file edit: %v", err)
	}
}

// With a parley that has the gate, the hook hands the call to it.
func TestGateHookWithANewParley(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook script is sh")
	}

	plugin, setup, exe, env := gateHookRig(t, newParley)
	for name, argv := range map[string][]string{"claude": {plugin, "claude"}, "codex": {setup, "codex", exe}, "cursor": {setup, "cursor", exe}, "grok": {setup, "grok", exe}} {
		if code, _, errOut := runGateHook(t, env, argv, "gh pr merge 31"); code != 2 || !strings.Contains(errOut, "new binary denies") {
			t.Errorf("%s: a merge: exit %d %q", name, code, errOut)
		}

		if code, _, errOut := runGateHook(t, env, argv, "kubectl get pods"); code != 0 {
			t.Errorf("%s: the new binary decides, not the pattern: exit %d %q", name, code, errOut)
		}
	}
}
