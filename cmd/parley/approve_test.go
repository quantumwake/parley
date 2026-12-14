package main

import (
	"bytes"
	"context"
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
