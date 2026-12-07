package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

func TestTakeSwitch(t *testing.T) {
	cases := []struct {
		in    []string
		rest  []string
		found bool
	}{
		{[]string{"post", "general", "--as-person", "--text", "hi"}, []string{"post", "general", "--text", "hi"}, true},
		{[]string{"--as-person", "post", "general"}, []string{"post", "general"}, true},
		{[]string{"post", "general", "--text", "--as-person"}, []string{"post", "general", "--text", "--as-person"}, false},
		{[]string{"post", "general", "--", "--as-person"}, []string{"post", "general", "--", "--as-person"}, false},
		{[]string{"post", "general", "-as-person"}, []string{"post", "general"}, true},
	}

	for _, c := range cases {
		rest, found := takeSwitch(c.in, "as-person")
		if found != c.found || !slices.Equal(rest, c.rest) {
			t.Errorf("takeSwitch(%q) = %q %v, want %q %v", c.in, rest, found, c.rest, c.found)
		}
	}
}

// An agent session cannot record a delegation for itself.
func TestDelegateAllowFromAnAgentSession(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_SESSION_ID", "0f1e2d3c-agent-session")
	var out bytes.Buffer
	err := cmdDelegate([]string{"allow", "--session", "0f1e2d3c-agent-session"}, "legacy", &out)
	if !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "agent session (claude-code)") {
		t.Fatalf("want a refusal, got %v", err)
	}

	out.Reset()
	if err := cmdDelegate([]string{"list"}, "", &out); err != nil || !strings.Contains(out.String(), "no active delegations") {
		t.Fatalf("list: %v %q", err, out.String())
	}
}

func TestDelegateAllowFromATerminal(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	var out bytes.Buffer
	if err := cmdDelegate([]string{"allow", "--session", "s-1", "--channels", "general", "--kinds", "status,comment", "--for", "2h"}, "legacy", &out); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "session s-1  profile legacy  channels general  kinds status,comment") {
		t.Fatalf("allow said %q", out.String())
	}

	out.Reset()
	writeSessionDelegations(&out, "s-1")
	if !strings.HasPrefix(out.String(), "delegation: dlg-") {
		t.Fatalf("whoami line %q", out.String())
	}

	out.Reset()
	if err := cmdDelegate([]string{"revoke", "--all"}, "", &out); err != nil || !strings.Contains(out.String(), "revoked 1") {
		t.Fatalf("revoke: %v %q", err, out.String())
	}
}
