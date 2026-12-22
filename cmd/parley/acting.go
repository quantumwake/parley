package main

// acting.go is which identity a plain command acts as.
//
// Decision, 2026-12-04: plain CLI commands follow identity pins. Before this,
// `parley wait`, `parley tui`, the hooks and the MCP tools acted as the
// identity pinned for the session or the project, while `parley post`,
// `read`, `whoami` and the rest acted as the profile's default: in a
// pinned session a post from the shell went out under another name than
// the agent's own tools used.
//
// Precedence, highest first:
//
//  1. the command's own --identity flag (`--profile`, taken out before any
//     command runs, chooses the profile whose pins are read at all);
//  2. STATEFS_KEY_FILE in the environment (no pin is read while it is set);
//  3. PARLEY_IDENTITY;
//  4. the session pin (`parley identity use <name> --session`);
//  5. the project pin (./.parley-identity, `identity use <name> --project`);
//  6. the profile's default identity.
//
// 2 to 6 are plugin.ActingEnv, the one resolver every surface uses. This
// file adds only the flag on top; it never reads a pin itself.
//
// Outside an agent session there is no session pin to read, so with no
// PARLEY_IDENTITY and no .parley-identity in the working directory a
// command acts exactly as it did before.
//
// Commands that manage the profile rather than act as an identity (enroll,
// identity use and remove, login, logout, org, auth, profile, config) keep
// plugin.EnvFromProcess: a pin must never change what `identity use`
// writes, nor which profile an enrolment lands in.

import (
	"fmt"
	"os"

	"github.com/quantumwake/parley/pkg/plugin"
)

// actingEnv is the identity a plain command acts as when no --identity
// flag names one.
func actingEnv() plugin.Env {
	env := plugin.EnvFromProcess()
	if path := plugin.SessionOrgIgnored(env); path != "" {
		fmt.Fprintf(os.Stderr, "parley: note: %s does not hold the name of an organization, so this session acts in the organization of profile %s\n", path, env.Profile.Name)
	}

	return plugin.ActingEnv(env)
}

// actingEnvAs is actingEnv, unless identity (a command's --identity flag)
// names one: then it is the profile's env acting as that file, with no pin
// read, because an explicit flag beats every pin.
func actingEnvAs(identity string) (plugin.Env, error) {
	if identity == "" {
		return actingEnv(), nil
	}

	env := plugin.EnvFromProcess()
	if err := plugin.KeyOnly(env, "--identity"); err != nil {
		return env, err
	}

	env.IdentityPath = plugin.IdentityArg(identity)
	env.IdentityFlag = identity
	return env, nil
}
