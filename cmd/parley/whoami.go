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
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/clientver"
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
	org string // what chose the organization of a sign-in, when a pin did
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

		acting, by := plugin.ActingEnvBy(env)
		if set["tenant"] {
			acting.Tenant, by = tenant, ""
		}

		return chosen{env: acting, own: env, org: by}, nil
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
	var facts bytes.Buffer
	if err := plugin.WhoAmI(ctx, c.env, &facts); err != nil {
		// Too old for the directory: what is known here, then main says
		// why and how to update (exit 5).
		if clientver.IsTooOld(err) {
			fmt.Fprintf(w, "profile: %s\ndirectory: %s\n", c.env.Profile.Label(), c.env.Directory)
			if !plugin.UsesOIDC(c.env) {
				fmt.Fprintf(w, "file: %s\n", c.env.IdentityPath)
			}
		}

		return err
	}

	writeChosenBy(&facts, c)
	fmt.Fprintf(&facts, "session: %s\n", plugin.SessionLine(c.env))
	writeSessionDelegations(&facts, c.env.Session)
	if p := newPrinter(w); p.Styled() {
		whoamiStyled(p, facts.String(), switchHints(c.env))
		return nil
	}

	_, _ = facts.WriteTo(w)
	writeSwitchHints(w, c.env)
	return nil
}

// whoamiGroups is where each `key: value` line of whoami goes on a
// terminal. A key that is not here goes into the last group, so a line
// somebody adds later is not lost.
var whoamiGroups = []fieldGroup{
	{"Identity", []string{"kind", "organization", "tenant", "admin", "caps"}},
	{"Sign-in", []string{"auth", "account", "file", "directory"}},
	{"In use here", []string{"profile", "identity chosen by", "session", "delegation", "delegations"}},
}

// fieldGroup is a titled block of a command's `key: value` lines.
type fieldGroup struct {
	title string
	keys  []string
}

// grouped sorts key: value pairs into the blocks, each with its value as
// paint shows it. A key no block names goes into the last one.
func grouped(groups []fieldGroup, facts []termui.Field, paint func(key, value string) string) []termui.Section {
	sections := make([]termui.Section, len(groups))
	for i, g := range groups {
		sections[i].Title = g.title
	}

	for _, f := range facts {
		at := slices.IndexFunc(groups, func(g fieldGroup) bool { return slices.Contains(g.keys, f.Key) })
		if at < 0 {
			at = len(groups) - 1
		}

		sections[at].Fields = append(sections[at].Fields, termui.F(f.Key, paint(f.Key, f.Value)))
	}

	return sections
}

// plainFields reads `key: value` lines back.
func plainFields(text string) []termui.Field {
	var out []termui.Field
	for line := range strings.Lines(text) {
		if key, value, ok := strings.Cut(strings.TrimRight(line, "\n"), ": "); ok {
			out = append(out, termui.F(key, strings.TrimSpace(value)))
		}
	}

	return out
}

// whoamiStyled is whoami on a terminal. It reads the plain lines, so the two
// forms cannot say different things.
func whoamiStyled(p *termui.Printer, facts string, hints []switchHint) {
	who := ""
	fields := slices.DeleteFunc(plainFields(facts), func(f termui.Field) bool {
		if f.Key == "identity" {
			who = f.Value
			return true
		}

		return f.Key == "exchange" && f.Value == "ok" // the check mark says it
	})

	p.Success("%s", p.Strong(who))
	p.Sections(grouped(whoamiGroups, fields, func(k, v string) string { return whoamiValue(p, k, v) })...)
	steps := make([]termui.Step, len(hints))
	for i, h := range hints {
		steps[i] = termui.S(h.cmd, strings.TrimSuffix(h.label+": "+h.note, ": "))
	}

	p.Next(steps...)
}

// whoamiValue is one value for the eye: the name in bold, admin rights in
// the warning colour, and an explanation dimmed.
func whoamiValue(p *termui.Printer, key, value string) string {
	switch {
	case key == "organization" || key == "tenant":
		return p.Strong(value)
	case key == "admin" && value == "true":
		return p.Warning("yes")
	case key == "admin":
		return "no"
	case key == "caps":
		return strings.ReplaceAll(value, ",", ", ")
	}

	return p.WithNote(value)
}

// writeChosenBy is the `identity chosen by:` line: the pin, flag or
// default that chose the identity just checked, and the profile's own
// identity when that was passed over. Every command acts as the same
// identity whoami checks, so this is also who a `parley post` here posts
// as. An oidc profile has no identity files and no pins: no line.
func writeChosenBy(w io.Writer, c chosen) {
	if c.org != "" {
		fmt.Fprintf(w, "organization chosen by: %s; the profile's own is %s\n", c.org, orNone(c.own.Tenant))
	}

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
	fmt.Fprintln(w)
	for _, h := range switchHints(env) {
		line := fmt.Sprintf("%-18s %-34s", h.label+":", h.cmd)
		if h.note != "" {
			line += " (" + h.note + ")"
		}

		fmt.Fprintln(w, strings.TrimRight(line, " "))
	}
}

// orgScope is the flag that an agent session adds to org use: it changes the
// organization of its own session only.
func orgScope() string {
	if plugin.AgentHost() != "" {
		return " --session"
	}

	return ""
}

// switchHint is one command of that block: what it is for, the command, and
// what needs saying about it.
type switchHint struct{ label, cmd, note string }

func switchHints(env plugin.Env) []switchHint {
	p := hintPrefix(env)
	var hints []switchHint
	if plugin.UsesOIDC(env) {
		hints = []switchHint{
			{"organizations", p + " org list", "* marks the one in use"},
			{"switch org", p + " org use <slug>" + orgScope(), ""},
			{"another account", p + " logout, then " + p + " login", "an oidc profile holds one sign-in"},
		}
	} else {
		hints = []switchHint{
			{"other identities", p + " identity list", countOf(len(plugin.Identities(env.IdentityPath)), "identity", "identities", "in this profile") + "; * marks the one in use"},
			{"switch identity", p + " identity use <name>", "--session: this session only, --project: this directory, neither: the profile's default"},
		}
	}

	return append(hints,
		switchHint{"other profiles", "parley profile list", countOf(len(profile.List())+1, "profile", "profiles", "on this machine") + "; * marks the one in use"},
		switchHint{"switch profile", "parley profile use <name>", "--session, --project, neither: the machine default"},
		switchHint{"one command only", "parley --profile <name> whoami", ""})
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
