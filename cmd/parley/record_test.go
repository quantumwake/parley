package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

func TestRecordForAProject(t *testing.T) {
	isolatedProfiles(t)
	t.Setenv("PARLEY_SESSION", "0b0f5a0e-6f0c-4f3a-9d57-0d3c1f0c7a11")
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(repo)
	for _, step := range []struct{ args, want string }{
		{"status", "recording on"},
		{"status --project", "recording on for this project"},
		{"off --project", "recording off for every session in"},
		{"off --project", "no change: recording was already off"},
		{"status", "recording off from the start of this session: `parley record off --project` in"},
		{"status --project", "recording off for every session in"},
		{"on", "recording on for this session"},
		{"status", "in this session. It is off for the other"},
		{"off", "recording off for this session"},
		{"on --project", "recording on for the sessions in"},
		{"on --project", "no change: recording was already on"},
		{"status", "`parley record off` in this session"},
		{"off", "recording was already off"},
	} {
		var out bytes.Buffer
		if err := cmdRecord(strings.Fields(step.args), &out); err != nil || !strings.Contains(out.String(), step.want) {
			t.Errorf("parley record %s: %v\n%s\nwant %q", step.args, err, out.String(), step.want)
		}
	}

	for _, args := range [][]string{nil, {"--project"}, {"pause"}, {"on", "off"}} {
		if err := cmdRecord(args, &bytes.Buffer{}); err == nil {
			t.Errorf("parley record %v is taken", args)
		}
	}
}

// In a plain terminal there is no agent session to change, and the command
// works all the same.
func TestRecordForAProjectFromATerminal(t *testing.T) {
	isolatedProfiles(t)
	for _, v := range []string{"PARLEY_SESSION", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID"} {
		t.Setenv(v, "")
	}

	t.Chdir(t.TempDir())
	if env := plugin.EnvFromProcess(); env.Session != "" && !plugin.IsViewer(env) {
		t.Fatalf("the test runs as session %q", env.Session)
	}

	for _, step := range []struct{ args, want string }{
		{"off --project", "recording off for every session in"},
		{"off --project", "no change"},
		{"status --project", "recording off for every session in"},
		{"on --project", "recording on for the sessions in"},
		{"on --project", "no change"},
	} {
		var out bytes.Buffer
		if err := cmdRecord(strings.Fields(step.args), &out); err != nil || !strings.Contains(out.String(), step.want) {
			t.Errorf("parley record %s: %v\n%s", step.args, err, out.String())
		}
	}
}
