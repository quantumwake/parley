package plugin

import (
	"context"
	"os/exec"
	"strings"

	"github.com/quantumwake/parley/pkg/event"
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

// BarFromWork answers, for a post, why its writer may give a background agent no
// work, or "". A gateway writes for persons with different rights, so its stamp
// alone says too little: the person must have the right to instruct.
func BarFromWork(env Env) func(event.Event) string {
	return func(e event.Event) string {
		// A name that a gateway can have counts as one, also with no pin.
		if !claimsSlack(e) && !strings.Contains("."+e.By, ".slack-gateway-") {
			return ""
		}

		// A new judge each time: the pin can change while the agent runs.
		if v := newPostJudge(env).judge(e); v.Standing != StandingVerified || v.Right != RightInstruct {
			return "it is from Slack, and parley cannot verify that its writer may instruct"
		}

		return ""
	}
}
