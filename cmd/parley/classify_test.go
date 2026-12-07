package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/store"
)

// The binary's `parley classify` against an offline file store: --dry-run
// reports and leaves every byte of the store as it was; without it the
// pre-class namespaces get their class.
func TestClassifyCommand(t *testing.T) {
	if os.Getenv("PARLEY_CLASSIFY_MAIN") == "1" {
		os.Args = append([]string{"parley"}, strings.Split(os.Getenv("PARLEY_CLASSIFY_ARGS"), "\x1f")...)
		main()
		return
	}

	home := t.TempDir()
	storeDir := filepath.Join(home, "store")
	fs, err := store.NewFile(storeDir)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	for name, scope := range map[string]store.Scope{
		"platform":      {"kind": "conversation", "mode": "shared", "name": "platform"},
		"ren/s1#aaaa":   {"kind": "conversation", "mode": "agent", "session": "s1"},
		"ren/s2#bbbb":   {"kind": "conversation", "mode": "agent", "session": "s2"},
		"ren/s3#cccc":   {"kind": "conversation", "mode": "agent", "session": "s3", "class": []string{"private", "session"}},
		"app-logs":      {"kind": "log", "records": "app"},
		"raw-telemetry": {"firm": "x"},
	} {
		if _, err := fs.Open(ctx, name, scope); err != nil {
			t.Fatal(err)
		}
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestClassifyCommand$")
		cmd.Env = []string{
			"HOME=" + home, "PARLEY_HOME=" + filepath.Join(home, "parley-home"),
			"STATEFS_AI_DATA=" + filepath.Join(home, "data"), "STATEFS_AI_CONFIG=" + filepath.Join(home, "config.json"),
			"STATEFS_AI_STORE=file:" + storeDir, "CLAUDE_CODE_SESSION_ID=", "PARLEY_SESSION=", "PATH=" + os.Getenv("PATH"),
			"PARLEY_CLASSIFY_MAIN=1", "PARLEY_CLASSIFY_ARGS=" + strings.Join(args, "\x1f"),
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("parley %s: %v\n%s", strings.Join(args, " "), err, out)
		}

		return string(out)
	}

	before, _ := os.ReadFile(filepath.Join(storeDir, "namespaces.json"))
	dry := run("classify", "--dry-run")
	t.Logf("parley classify --dry-run:\n%s", dry)
	if after, _ := os.ReadFile(filepath.Join(storeDir, "namespaces.json")); !bytes.Equal(before, after) {
		t.Fatal("parley classify --dry-run changed the store")
	}

	for _, want := range []string{"6 namespaces owned by this identity", "would set class [private, session] 2", "would set class [shared] 1", "dry run: nothing was changed"} {
		if !strings.Contains(squash(dry), want) {
			t.Fatalf("dry run lacks %q:\n%s", want, dry)
		}
	}

	applied := run("classify")
	t.Logf("parley classify:\n%s", applied)
	if !strings.Contains(squash(applied), "set class [private, session] 2") {
		t.Fatalf("apply:\n%s", applied)
	}

	again := run("classify")
	if strings.Contains(again, "set class") || !strings.Contains(squash(again), "left alone: already has a class 4") {
		t.Fatalf("a second run must find nothing to do:\n%s", again)
	}
}

// squash folds runs of spaces, so the checks do not depend on the column widths.
func squash(s string) string { return strings.Join(strings.Fields(s), " ") }
