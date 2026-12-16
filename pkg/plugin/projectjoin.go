package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"

	"github.com/quantumwake/parley/pkg/agentaccess"
	"github.com/quantumwake/parley/pkg/store"
)

// joinGranted reads the channels this identity holds and joins the ones
// this session does not follow (joinGrantedChannels). No list, an older
// server or a down API joins nothing; only a real failure is logged.
func joinGranted(ctx context.Context, env Env) []string {
	if env.Session == "" || statefsAIBase(env) == "" {
		return nil
	}
	channels, err := grantedChannels(ctx, env)
	if err != nil {
		if !errors.Is(err, agentaccess.ErrNoChannels) {
			logLine(env, "channel-join", err.Error())
		}
		return nil
	}
	return joinGrantedChannels(ctx, env, channels)
}

// JoinGranted is `parley arm`'s join: the channels this identity holds,
// joined now rather than at the next session start, each named on w.
func JoinGranted(ctx context.Context, env Env, w io.Writer) {
	for _, name := range joinGranted(ctx, env) {
		fmt.Fprintf(w, "joined %s (granted)\n", name)
	}
}

// joinGrantedChannels follows, in this session, each channel the identity
// holds that the session does not follow yet, so an agent started on a
// channel comes up listening there with nobody adding it by hand.
//
// Only a namespace id from the list is joined, never a name looked up. A
// channel the store refuses (a grant listed a moment before it is
// applied) is skipped quietly and tried again at the next start. A channel
// this session left by hand stays left for the session. Joins stop at the
// subscription cap. Each join is a line in the seat's log. When anything
// was joined and the seat was not disarmed, the session is armed, so the
// start asks the agent for its wait. It answers the names joined.
func joinGrantedChannels(ctx context.Context, env Env, channels []agentaccess.AgentChannel) []string {
	if env.Session == "" {
		return nil
	}

	following := map[string]bool{}
	for _, s := range Subscriptions(env) {
		following[s.ID] = true
	}

	machine := env
	machine.Session = ""
	nameOf := map[string]string{}
	for _, s := range Subscriptions(machine) {
		nameOf[s.ID] = s.Name
	}

	var joined []string
	for _, ch := range channels {
		id := strings.TrimSpace(ch.Namespace)
		if id == "" || following[id] || !looksLikeID(id) {
			continue // only a namespace id is joined
		}
		following[id] = true
		if len(Subscriptions(env)) >= MaxSubscriptions {
			logLine(env, "channel-join", id+": not joined, this session follows the most it may")
			continue
		}

		name := joinName(env, id, ch.Name, nameOf)
		if st, ok := readSession(env, name); ok && !st.Joined {
			continue // left by hand in this session: it stays left
		}

		if err := Join(ctx, env, name, "full", "all", "", io.Discard); err != nil {
			if errors.Is(err, store.ErrRefused) || strings.Contains(err.Error(), "no read access") {
				logLine(env, "channel-join", name+": not readable yet, tried again at the next start")
				continue
			}
			logLine(env, "channel-join", name+": "+err.Error())
			continue
		}

		logLine(env, "channel-join", "joined "+name+" ("+id+")")
		joined = append(joined, name)
	}

	if len(joined) > 0 && !markerSet(disarmedPath(env)) {
		if err := Arm(env); err != nil {
			logLine(env, "channel-join", "arm: "+err.Error())
		}
	}

	return joined
}

// joinName is the name a granted channel is followed under: the name this
// machine already knows it by, else the name the list gives when that
// name does not already mean another channel here, else its id.
func joinName(env Env, id, listed string, nameOf map[string]string) string {
	if known, ok := nameOf[id]; ok {
		return known
	}
	listed = strings.TrimSpace(listed)
	if !plainChannelName(listed) {
		return id
	}
	if other := namesGet(env, listed); other != "" && other != id {
		return id
	}
	NamesPut(env, listed, id)
	return listed
}

// maxChannelName bounds a listed channel name, as statefs.ai's create does.
const maxChannelName = 80

// plainChannelName says a listed name may be used as the followed name. It
// goes into the agent's session context, so a name that could carry an
// instruction is not used: it must be one plain line of at most 80 bytes,
// with no control (Cc), format (Cf: bidi overrides and isolates,
// zero-width marks) or line and paragraph separator (Zl, Zp) characters,
// no path separator, and no square bracket (a bracket in a name could close
// the name in a line and open a mark). Otherwise the channel is followed by its id
// (a security review; statefs.ai has its own guards too).
func plainChannelName(name string) bool {
	if name == "" || len(name) > maxChannelName || strings.ContainsAny(name, "/\\[]") {
		return false
	}
	for _, r := range name {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return false
		}
	}
	return true
}
