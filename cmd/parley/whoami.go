package main

// whoami.go is `parley whoami`: prove the identity can log in, say what
// TYPE of identity it is, and say how to see and switch to the others.
//
// Problem: whoami named the identity but not its type, nor how to list
// and switch identities. Decision: it shows both.
//
// There are two layers of "who am I" on a machine, and whoami names both:
//
//   - the profile: one installation (directory, data, network), chosen by
//     --profile, PARLEY_PROFILE, a pin, or the machine default;
//   - inside it, the identity: for a keypair profile one of its enrolled
//     key files (`parley identity list`); for an oidc profile its one
//     sign-in, an account acting in one organization (`parley org list`).
//
// The proof lines (identity … admin) come from plugin.WhoAmI. The hint
// block after them names the same commands the parley skill teaches.
//
// whoami acts as every plain command does (acting.go): --identity or
// --directory when given, else the session or project pin, else the
// profile's default. The `identity chosen by:` line says which of those
// chose, so a pinned session sees why it is not its default.

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

func cmdWhoami(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	env := plugin.EnvFromProcess()
	directory := fs.String("directory", env.Directory, "directory base URL")
	path := fs.String("identity", env.IdentityPath, "identity file path, or the name of an identity under ~/.statefs/identities")
	tenant := fs.String("tenant", env.Tenant, "acting tenant")
	if err := fs.Parse(args); err != nil {
		return err
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	acting, err := whoamiEnv(env, set, *directory, *path, *tenant)
	if err != nil {
		return err
	}

	return whoami(ctx, acting, os.Stdout)
}

// chosen is the identity whoami checks, and what chose it among the
// flags, the pins and the profile's default (acting.go). own is the
// profile's default identity, which a pin or a flag was chosen over.
type chosen struct {
	env plugin.Env
	by  string
	own plugin.Env
}

// The choosers that are not pins (plugin.PinnedBy* names the pins).
const (
	chosenByFlag    = "--identity/--directory (no pin is read when a flag names the identity)"
	chosenByKeyFile = "STATEFS_KEY_FILE (no pin is read while it is set)"
	chosenByDefault = "the profile's default (no pin applies here)"
)

// whoamiEnv is the identity whoami checks: env with the flags applied
// when --identity or --directory is given (set names the flags given),
// else the pinned identity, with --tenant on top. An oidc profile acts as
// its one sign-in at its own directory, so a flag naming a file or
// another directory is refused, not ignored; it has no pins.
func whoamiEnv(env plugin.Env, set map[string]bool, directory, path, tenant string) (chosen, error) {
	if plugin.UsesOIDC(env) {
		if path != env.IdentityPath || strings.TrimRight(directory, "/") != env.Directory {
			return chosen{}, fmt.Errorf("whoami: profile %s signs in with `parley login`; --identity and --directory do not apply", env.Profile.Name)
		}

		env.Tenant = tenant
		return chosen{env: env, own: env}, nil
	}

	if set["identity"] || set["directory"] {
		acting := env
		acting.Directory, acting.IdentityPath, acting.Tenant = strings.TrimRight(directory, "/"), plugin.IdentityArg(path), tenant
		return chosen{env: acting, by: chosenByFlag, own: env}, plugin.IdentityFits(acting)
	}

	acting, by := plugin.ActingEnvBy(env)
	if set["tenant"] {
		acting.Tenant = tenant
	}

	return chosen{env: acting, by: chooserOf(env, by), own: env}, plugin.IdentityFits(acting)
}

// chooserOf names what chose the identity when no flag did: the pin, or
// the environment's key file, or the profile's default.
func chooserOf(env plugin.Env, pinnedBy string) string {
	if pinnedBy != "" {
		return pinnedBy
	}

	if plugin.ProfileEnv(env.Profile, "STATEFS_KEY_FILE") != "" {
		return chosenByKeyFile
	}

	return chosenByDefault
}

// whoami proves c's identity, says what chose it, then says how to see
// and switch to the others. The hints are printed only after the proof
// succeeds: a failed exchange ends with its own error, which is what
// needs reading then.
func whoami(ctx context.Context, c chosen, w io.Writer) error {
	if err := plugin.WhoAmI(ctx, c.env, w); err != nil {
		return err
	}

	writeChosenBy(w, c)
	fmt.Fprintf(w, "session: %s\n", plugin.SessionLine(c.env))
	writeSessionDelegations(w, c.env.Session)
	writeSwitchHints(w, c.env)
	return nil
}

// writeChosenBy is the `identity chosen by:` line: the pin, flag or
// default that chose the identity just checked, and the profile's own
// identity when that was passed over. Every command acts as the same
// identity whoami checks, so this is also who a `parley post` here posts
// as. An oidc profile has no identity files and no pins: no line.
func writeChosenBy(w io.Writer, c chosen) {
	if c.by == "" {
		return
	}

	name, own := plugin.IdentityName(c.env), plugin.IdentityName(c.own)
	if c.by == chosenByDefault || name == own {
		fmt.Fprintf(w, "identity chosen by: %s\n", c.by)
		return
	}

	fmt.Fprintf(w, "identity chosen by: %s; the profile's default is %s\n", c.by, own)
}

// writeSwitchHints is the block after the proof: where the other
// identities and profiles are, and the exact commands that switch. Every
// command named here exists (help_test checks them against usageText).
func writeSwitchHints(w io.Writer, env plugin.Env) {
	p := hintPrefix(env)
	fmt.Fprintln(w)
	if plugin.UsesOIDC(env) {
		hint(w, "organizations", p+" org list", "* marks the one in use")
		hint(w, "switch org", p+" org use <slug>", "")
		hint(w, "another account", p+" logout, then "+p+" login", "an oidc profile holds one sign-in")
	} else {
		hint(w, "other identities", p+" identity list", countOf(len(plugin.Identities(env.IdentityPath)), "identity", "identities", "in this profile")+"; * marks the one in use")
		hint(w, "switch identity", p+" identity use <name>", "--session: this session only, --project: this directory, neither: the profile's default")
	}

	hint(w, "other profiles", "parley profile list", countOf(len(profile.List())+1, "profile", "profiles", "on this machine")+"; * marks the one in use")
	hint(w, "switch profile", "parley profile use <name>", "--session, --project, neither: the machine default")
	hint(w, "one command only", "parley --profile <name> whoami", "")
}

// hint is one aligned line of the hint block: label, command, and what it
// does in parentheses when that needs saying.
func hint(w io.Writer, label, cmd, note string) {
	line := fmt.Sprintf("%-18s %-34s", label+":", cmd)
	if note != "" {
		line += " (" + note + ")"
	}

	fmt.Fprintln(w, strings.TrimRight(line, " "))
}

// hintPrefix is how to run parley as this same profile: plain "parley",
// unless --profile chose it, which a plain command would not repeat.
func hintPrefix(env plugin.Env) string {
	if env.Profile.Source != profile.SourceFlag {
		return "parley"
	}

	return "parley --profile " + env.Profile.Name
}

// countOf is "1 identity in this profile", "3 profiles on this machine".
func countOf(n int, one, many, where string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s %s", one, where)
	}

	return fmt.Sprintf("%d %s %s", n, many, where)
}
