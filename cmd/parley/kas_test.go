package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// Each command that is for a person refuses in a kas session, with only the
// kas variable set, and with the one that an older parley knows beside it.
func TestTheCommandsForAPersonRefuseInAKasSession(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"kas only":       {"KAS_SESSION_ID": "k-1"},
		"both variables": {"KAS_SESSION_ID": "k-1", "CLAUDE_CODE_SESSION_ID": "k-1"},
	} {
		t.Run(name, func(t *testing.T) {
			world, d := agentWorld(t)
			hasTerminal = func() bool { return true }
			for k, v := range env {
				t.Setenv(k, v)
			}

			if got := plugin.AgentHost(); got != "kas" {
				t.Fatalf("the host is %q", got)
			}

			// No flag opens them.
			plugin.SetActAs(plugin.ActAs{AsPerson: true, CrossTenant: true})
			t.Cleanup(func() { plugin.SetActAs(plugin.ActAs{}) })
			ctx, before := context.Background(), profile.List()
			for what, err := range map[string]error{
				"agent create":         agentCreate(ctx, world, []string{"bot"}, nil, io.Discard),
				"agent remove":         agentRemove(ctx, world, []string{"bot-1", "--yes"}, nil, io.Discard),
				"agent attach":         agentAttach(ctx, world, []string{"bot-1"}, nil, io.Discard),
				"delegate allow":       cmdDelegate([]string{"allow", "--session", "k-1"}, "legacy", io.Discard),
				"enable a feature":     cmdEnableFeature([]string{"ste"}, true),
				"--allow-env-override": profileCreate([]string{"env", "--auth", "keypair", "--allow-env-override"}),
			} {
				if !errors.Is(err, plugin.ErrActAsRefused) {
					t.Errorf("%s: %v", what, err)
				}
			}

			var out, errb bytes.Buffer
			if code := cmdIDToken(ctx, nil, &out, &errb); code != oidcauth.ExitFailure || out.Len() != 0 || !strings.Contains(errb.String(), "refused in an agent session") {
				t.Errorf("auth id-token: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
			}

			if len(d.minted) != 0 || !slices.Equal(profile.List(), before) {
				t.Errorf("something was made: %v, %v", d.minted, profile.List())
			}
		})
	}
}
