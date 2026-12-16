package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

func TestGatewayCommandSaysWhatIsPinned(t *testing.T) {
	var out bytes.Buffer
	env := plugin.Env{DataDir: t.TempDir()}
	if err := cmdGateway(nil, env, &out); err != nil || !strings.Contains(out.String(), "no Slack gateway is pinned") {
		t.Fatalf("%q %v", out.String(), err)
	}

	if err := cmdGateway([]string{"confirm"}, env, &out); err == nil {
		t.Fatal("confirm with nothing waiting must fail")
	}

	if err := cmdGateway([]string{"nonsense"}, env, &out); err == nil {
		t.Fatal("an unknown subcommand must fail")
	}
}
