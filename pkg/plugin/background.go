package plugin

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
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

// WriterName says whether name can be in the list of a background agent: the
// name of an identity, and not that of a gateway, which writes for many persons.
func WriterName(name string) error {
	if !shownMemberRe.MatchString(name) {
		return fmt.Errorf("%q is not the name of an identity: parley whoami shows one", name)
	}

	if fromGateway(name) {
		return fmt.Errorf("%s is a Slack gateway: name the member account of the person", name)
	}

	return nil
}

func fromGateway(by string) bool { return strings.Contains("."+by, ".slack-gateway-") }

// BarFromWork answers, for a post, why its writer may give a background agent no
// work, or "". The writer must be one of from. That is who the member server says
// wrote the row, and for a post from Slack the member account that the gateway
// verified, which must have the right to instruct too.
func BarFromWork(env Env, from []string) func(event.Event) string {
	return func(e event.Event) string {
		writer := e.By
		// A name that a gateway can have counts as one, also with no pin.
		if claimsSlack(e) || fromGateway(e.By) {
			// A new judge each time: the pin can change while the agent runs.
			v := newPostJudge(env).judge(e)
			if v.Standing != StandingVerified || v.Right != RightInstruct {
				return "it is from Slack, and parley cannot verify that its writer may instruct"
			}

			writer = v.Member
		}

		if e.Act != "" {
			return "an application wrote it for its writer"
		}

		if writer == "" || !slices.Contains(from, writer) {
			return fmt.Sprintf("its writer %.64q is not in the list of this agent", writer)
		}

		return ""
	}
}
