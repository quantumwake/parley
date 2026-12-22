package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/internal/termui"
)

// fakeAllHostCLIs puts every agent CLI that setup auto looks for on PATH,
// and nothing else. The fake claude answers a plugin install.
func fakeAllHostCLIs(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	scripts := map[string]string{
		"claude":       "#!/bin/sh\ncase \"$*\" in \"plugin install\"*) echo installed;; esac\nexit 0\n",
		"agy":          "#!/bin/sh\nexit 0\n",
		"grok":         "#!/bin/sh\nexit 0\n",
		"codex":        "#!/bin/sh\nexit 0\n",
		"cursor-agent": "#!/bin/sh\nexit 0\n",
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", bin)
}

// oldCodexMCP is a Codex config with the MCP server an older setup wrote.
func oldCodexMCP(t *testing.T, home string) {
	t.Helper()
	path := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("[mcp_servers.parley]\ncommand = \"/old/parley\"\nargs = [\"mcp\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runSetupAuto(t *testing.T, verbose bool) (string, string) {
	t.Helper()
	var out, errs bytes.Buffer
	setupAuto(t.Context(), newSetupOut(&out, &errs, verbose))
	return out.String(), errs.String()
}

// Each agent CLI is one line: what parley added and what to do next. The
// detail is for --verbose only.
func TestSetupAutoIsOneLineForEachCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_VERBOSE", "")
	fakeAllHostCLIs(t)
	oldCodexMCP(t, home)

	out, errs := runSetupAuto(t, false)
	want := []string{
		"Agent CLIs",
		"  ✓ Claude Code      plugin, skill, status line  restart its sessions",
		"  ✓ Antigravity CLI  hooks, skill, status line   restart its sessions",
		"  ✓ Grok CLI         hooks, skill, status line   restart its sessions",
		"  ✓ Codex CLI        hooks, skill                in Codex, trust the hooks: /hooks",
		"  ✓ Cursor Agent     hooks, skill, status line   restart its sessions",
	}
	if got := strings.Split(strings.TrimRight(out, "\n"), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s\nwant:\n%s", out, strings.Join(want, "\n"))
	}

	if errs != "" {
		t.Fatalf("stderr: %q", errs)
	}

	// The old server is gone, though the default output does not say so.
	if b, _ := os.ReadFile(filepath.Join(home, ".codex", "config.toml")); strings.Contains(string(b), "mcp_servers.parley") {
		t.Fatalf("the old MCP server stays:\n%s", b)
	}

	// The second run has nothing to do, and says so.
	out, _ = runSetupAuto(t, false)
	if out != "Agent CLIs\n  ✓ already set up for this parley; nothing changed\n" {
		t.Fatalf("second run: %q", out)
	}
}

// --verbose prints the detail under each line: the files, the old MCP
// server removed, why Codex has no status line.
func TestSetupAutoVerboseSaysTheDetail(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeAllHostCLIs(t)
	oldCodexMCP(t, home)

	out, _ := runSetupAuto(t, true)
	for _, want := range []string{
		"  ✓ Codex CLI        hooks, skill                in Codex, trust the hooks: /hooks\n" +
			"      removed parley's MCP server from ~/.codex/config.toml: the parley skill teaches the CLI instead\n" +
			"      hooks: ~/.codex/hooks.json\n" +
			"      no status line: Codex's footer is its built-in tui.status_line list, so the handle is not shown there\n" +
			"      skill: ~/.codex/skills/parley\n",
		"      status line: ~/.claude/settings.json\n",
		"      hooks: ~/.grok/hooks/parley.json\n",
		"      parley " + strings.TrimSpace(version) + " at ",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}
}

// A CLI that is not here is one faint line; --verbose says how to add it.
func TestSetupAutoSaysWhatItSkipped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	out, _ := runSetupAuto(t, false)
	for _, want := range []string{"  - Claude Code      not found, skipped\n", "  - Cursor Agent     not found, skipped\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("lacks %q:\n%s", want, out)
		}
	}

	if strings.Contains(out, "/plugin marketplace add") {
		t.Fatalf("the hint is for --verbose:\n%s", out)
	}

	t.Setenv("HOME", t.TempDir()) // no setup stamp: the first run made one
	out, _ = runSetupAuto(t, true)
	if !strings.Contains(out, "      inside Claude Code run  /plugin marketplace add quantumwake/parley") {
		t.Fatalf("verbose lacks the hint:\n%s", out)
	}
}

// A failure and a warning go to stderr and always print, in their colour.
func TestSetupFailureAndWarningAlwaysPrint(t *testing.T) {
	keep := newPrinter
	newPrinter = func(w io.Writer) *termui.Printer { return termui.NewStyled(w, true) }
	t.Cleanup(func() { newPrinter = keep })

	var out, errs bytes.Buffer
	o := newSetupOut(&out, &errs, false)
	o.heading("Agent CLIs")
	h := setupHost{key: "x", name: "Grok CLI", setup: func(_ context.Context, r *hostReport) error {
		r.warn("status line left unchanged: %s", "read-only")
		r.note("hooks: somewhere")
		r.failed("the CLI said no\nsecond line")
		return errors.New("failed to update Grok hooks: denied")
	}}
	if err := o.run(t.Context(), h); err == nil {
		t.Fatal("the error is lost")
	}

	got := errs.String()
	for _, want := range []string{
		"\x1b[31;1m✗\x1b[0m",
		"failed: failed to update Grok hooks: denied",
		"\x1b[33;1m!\x1b[0m status line left unchanged: read-only",
		"      the CLI said no\n      second line\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("stderr lacks %q:\n%q", want, got)
		}
	}

	if strings.Contains(out.String(), "somewhere") {
		t.Fatalf("a note printed without --verbose: %q", out.String())
	}
}

func TestTakeVerbose(t *testing.T) {
	t.Setenv("PARLEY_VERBOSE", "")
	if rest, v := takeVerbose([]string{"auto", "--verbose"}); !v || len(rest) != 1 || rest[0] != "auto" {
		t.Fatalf("%q %v", rest, v)
	}

	if rest, v := takeVerbose([]string{"-v", "grok"}); !v || len(rest) != 1 || rest[0] != "grok" {
		t.Fatalf("%q %v", rest, v)
	}

	if _, v := takeVerbose([]string{"auto"}); v {
		t.Fatal("verbose with no flag")
	}

	for value, want := range map[string]bool{"1": true, "yes": true, "0": false, "false": false} {
		t.Setenv("PARLEY_VERBOSE", value)
		if _, v := takeVerbose([]string{"auto"}); v != want {
			t.Fatalf("PARLEY_VERBOSE=%s: %v", value, v)
		}
	}
}

// parley --version and parley -v print what parley version prints.
func TestVersionFlags(t *testing.T) {
	bin := builtParley(t)
	stdout := func(arg string) string {
		cmd := exec.Command(bin, arg)
		cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "PARLEY_WRAPPER_PROBE=1"}
		b, err := cmd.Output()
		if err != nil {
			t.Fatalf("parley %s: %v", arg, err)
		}

		return string(b)
	}

	want := "parley " + strings.TrimSpace(version) + "\n"
	for _, arg := range []string{"version", "--version", "-v", "-version"} {
		if got := stdout(arg); got != want {
			t.Fatalf("parley %s: %q, want %q", arg, got, want)
		}
	}
}
