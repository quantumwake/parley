package plugin

import (
	"context"
	"os/exec"

	"github.com/quantumwake/parley/pkg/store"
)

// BackgroundOn says whether background agents are on for this machine.
func BackgroundOn(env Env) bool { return FeatureAt(env, "", BackgroundFeature).On }

// ChannelID is the id of the channel name, as env may see it.
func ChannelID(ctx context.Context, env Env, st store.Store, name string) (string, error) {
	return resolveShared(ctx, env, st, name)
}

// Author is the identity that env writes as, "" when it has none.
func Author(env Env) string { return authorOf(env) }

// Detach gives cmd a session of its own, so it outlives this terminal.
func Detach(cmd *exec.Cmd) { detach(cmd) }
