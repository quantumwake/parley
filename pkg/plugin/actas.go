package plugin

// actas.go is the gate on an agent session that writes as an identity
// that is not its own (design 11, docs/design/11_acting-as-a-person.md).
//
// Problem: a Claude Code session whose own identity is an agent could not
// find a channel, ran `parley --profile <a person's profile> post ...`,
// and posted as that person with no warning. Decision: an agent acts for
// another identity only when that is asked for explicitly and allowed.
//
// In plain words:
//
//   - An agent session is a process an agent host started: Claude Code,
//     Grok, Codex, Cursor or Antigravity exported its session variable
//     (agentHost). A terminal, a cron job or a script is not one.
//   - The session's own identity is the one it acts as with no
//     per-command switch: the profile ladder without --profile, then the
//     identity pins, then the profile's default.
//   - A write (a post of any kind, create, join, leave, grant, delete,
//     describe, classify) from an agent session that switched with
//     --profile or --identity to a PERSON, or to an identity in another
//     tenant, is refused before anything is sent.
//   - It goes through only on an explicit allow: --as-person (a person),
//     --cross-tenant (an agent in another tenant), or a delegation a person
//     recorded from their own terminal (delegate.go).
//   - A write that goes through carries a via stamp on the row: the host,
//     the session, and the session's own identity. Readers show it, and the
//     work fold counts the row as the agent's, never as the person's
//     (work.go postedBy), so it does not open a person's approval gate.
//
// Reads are never gated. Acting as another agent identity in the same
// tenant is not gated. A session whose own identity is a person (a person
// chose that profile for this machine or this session) acts as that person
// as before: the gate is on the switch.
//
// The gate stops a silent, accidental switch. It does not stop an agent
// that sets out to evade it: the agent can edit files the user can edit.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/profile"
)

// ErrActAsRefused is every refusal of this gate.
var ErrActAsRefused = errors.New("refused")

// agentHost names the agent host that started this process, or "" for a
// terminal, a cron job or a script. PARLEY_SESSION alone is not a host: a
// person sets it for a recurring job. Tests replace it.
var agentHost = hostFromEnv

// AgentHost is agentHost for the command line.
func AgentHost() string { return agentHost() }

func hostFromEnv() string {
	set := func(k string) bool { return strings.TrimSpace(os.Getenv(k)) != "" }
	switch {
	case set("GROK_SESSION_ID"):
		return "grok"
	case set("CODEX_THREAD_ID"):
		return "codex"
	case set("CURSOR_CONVERSATION_ID"):
		return "cursor"
	case antigravityConversationID(os.Getenv("ANTIGRAVITY_SOURCE_METADATA")) != "":
		return "antigravity"
	case onKas():
		return "kas"
	case set("CLAUDE_CODE_SESSION_ID"), os.Getenv("CLAUDECODE") == "1":
		return "claude-code"
	}

	return ""
}

// onKas says kas (quantumwake/kas) started this process. A parley that does
// not know kas knows it by CLAUDE_CODE_SESSION_ID, so kas sets that to the
// same id. When the two differ, Claude Code runs inside a kas shell, and the
// kas id is inherited.
func onKas() bool {
	id := strings.TrimSpace(os.Getenv("KAS_SESSION_ID"))
	claude := strings.TrimSpace(os.Getenv("CLAUDE_CODE_SESSION_ID"))
	return id != "" && (claude == "" || claude == id)
}

// ActAs is the per-command allow: --as-person and --cross-tenant.
type ActAs struct {
	AsPerson    bool
	CrossTenant bool
}

var actAsFlags atomic.Pointer[ActAs]

// SetActAs records this command's --as-person and --cross-tenant.
func SetActAs(a ActAs) { actAsFlags.Store(&a) }

func actAs() ActAs {
	if a := actAsFlags.Load(); a != nil {
		return *a
	}

	return ActAs{}
}

// identityClaims is what the directory says an identity is. Tests replace it.
var identityClaims = claimsOf

// homeEnvOf is the identity env's session acts as on its own: the ladder
// without --profile, then the pins. Tests replace it.
var homeEnvOf = func(env Env) (Env, error) {
	// Building another profile's env moves the process fence; put it back.
	defer netfence.Set(env.Profile.Policy())
	home := envFromProfile(profileOf(selectProfileWith(false)))
	if home.Refused != nil {
		return home, home.Refused
	}

	cwd, _ := os.Getwd()
	home, _ = home.ActingPin(guardSession(env), cwd)
	home.Session = env.Session
	return home, nil
}

// WriteIntent is one write the gate judges.
type WriteIntent struct {
	Action  string // post, create, join, leave, grant, delete, describe, classify
	Channel string // the conversation as named, "" when none
	Kind    string // a post's kind without "post.": comment, status, claim, ...
}

// switchedBy names the per-command switch that chose env's identity, or ""
// when env is the session's own choice.
func switchedBy(env Env) string {
	switch {
	case env.Profile.Source == profile.SourceFlag:
		return "--profile"
	case env.IdentityFlag != "":
		return "--identity"
	}

	return ""
}

// actingKey tells two envs that act as the same identity apart from two
// that do not: the profile, and its identity file (an oidc profile has one
// sign-in).
func actingKey(env Env) string {
	if UsesOIDC(env) {
		return env.Profile.Label() + "\x00oidc"
	}

	return env.Profile.Label() + "\x00" + absPath(env.IdentityPath)
}

func guardSession(env Env) string {
	if env.Session != "" {
		return env.Session
	}

	return HostSessionFromEnv()
}

// GuardWrite judges one write before anything is sent. It answers env,
// with Via set when the write goes through as another identity on an
// explicit allow, or a refusal that names who it would act as and where.
func GuardWrite(ctx context.Context, env Env, in WriteIntent) (Env, error) {
	if env.guarded || env.Refused != nil {
		return env, nil
	}

	host := agentHost()
	by := switchedBy(env)
	if host == "" || by == "" {
		env.guarded = true
		return env, nil
	}

	home, herr := homeEnvOf(env)
	if herr == nil && actingKey(home) == actingKey(env) {
		env.guarded = true
		return env, nil
	}

	cl, err := identityClaims(ctx, env)
	if err != nil {
		return env, fmt.Errorf("%w: this is an agent session (%s) and %s switches who it acts as, but parley could not read who that is (%v); nothing was sent", ErrActAsRefused, host, switchWhat(env, by), err)
	}

	var hc Claims
	if herr == nil {
		hc, herr = identityClaims(ctx, home)
	}

	person := !isAgentKind(cl.Kind)
	cross := herr != nil || !strings.EqualFold(strings.TrimSpace(hc.Tenant), strings.TrimSpace(cl.Tenant))
	if !person && !cross {
		env.guarded = true
		return env, nil
	}

	sid := guardSession(env)
	flags := actAs()
	allowed := (person && flags.AsPerson) || (!person && flags.CrossTenant)
	if !allowed {
		_, allowed = matchDelegation(sid, env, cl, in)
	}

	if !allowed {
		return env, actAsRefusal(env, by, host, sid, in, cl, person, hc, herr)
	}

	via := &event.Via{Host: host, Session: sid}
	if herr == nil && isAgentKind(hc.Kind) {
		via.Agent = hc.Sub
	}

	env.Via, env.guarded = via, true
	return env, nil
}

// isAgentKind says an identity has no person behind it. An unknown kind
// (a directory whose token does not say) is judged as a person.
func isAgentKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "agent", "service", "application":
		return true
	}

	return false
}

// switchWhat is the switch as the refusal names it: profile "x", or
// --identity "y".
func switchWhat(env Env, by string) string {
	if by == "--profile" {
		return fmt.Sprintf("profile %q", env.Profile.Name)
	}

	return fmt.Sprintf("--identity %q", env.IdentityFlag)
}

// orgWord is what env's installation calls a tenant.
func orgWord(env Env) string {
	if UsesOIDC(env) {
		return "org"
	}

	return "tenant"
}

func actAsRefusal(env Env, by, host, sid string, in WriteIntent, cl Claims, person bool, hc Claims, herr error) error {
	who := cl.Sub
	if who == "" {
		who = authorOf(env)
	}

	where := orgWord(env) + " " + orNone(cl.Tenant)
	if cl.IsAdmin {
		where = "admin, " + where
	}

	allow := "parley delegate allow --profile " + env.Profile.Name
	if by == "--identity" {
		allow += " --identity " + env.IdentityFlag
	}
	allow += " --session " + sid

	verb := "Act"
	if in.Action == "post" {
		verb = "Post"
	}

	if person {
		what := "a person"
		if strings.TrimSpace(cl.Kind) == "" {
			what = "an identity of unknown kind (judged as a person)"
		}

		return fmt.Errorf("%w: this is an agent session (%s) and %s acts as %s, %s (%s). %s as that person only if they asked: add --as-person, or have them allow it for this session in their own terminal: %s",
			ErrActAsRefused, host, switchWhat(env, by), what, who, where, verb, allow)
	}

	own := "this session's own identity could not be read (" + errReason(herr) + ")"
	if herr == nil {
		own = fmt.Sprintf("this session's own identity, %s, is in %s %s", hc.Sub, orgWord(env), orNone(hc.Tenant))
	}

	return fmt.Errorf("%w: this is an agent session (%s) and %s acts in another %s: %s (%s); %s. %s there only if the user asked: add --cross-tenant, or have them allow it for this session in their own terminal: %s",
		ErrActAsRefused, host, switchWhat(env, by), orgWord(env), who, where, own, verb, allow)
}

// viaText is how a reader shows a row's via: "via claude-code session
// 01J9MYEf, agent laptop-agent". "" for a row with none.
func viaText(v *event.Via) string {
	if v == nil || strings.TrimSpace(v.Host) == "" {
		return ""
	}

	s := "via " + v.Host
	if v.Session != "" {
		s += " session " + shortSession(v.Session)
	}

	if v.Agent != "" {
		s += ", agent " + v.Agent
	}

	return s
}

// missingChannel is the error for a channel name the acting identity
// cannot find. It names the tenant. A terminal is told where else to
// look; an agent session is not, so it does not reach for another profile
// or identity on its own.
func missingChannel(ctx context.Context, env Env, name string) error {
	tenant := strings.TrimSpace(env.Tenant)
	if cl, err := identityClaims(ctx, env); err == nil && cl.Tenant != "" {
		tenant = cl.Tenant
	}

	where := "this " + orgWord(env)
	if tenant != "" {
		where = orgWord(env) + " " + tenant
	}

	msg := fmt.Sprintf("no shared conversation named %q in %s", name, where)
	if agentHost() != "" {
		return errors.New(msg + "; this session cannot see it: ask the user where it is")
	}

	return errors.New(msg + "; another profile or identity may see it: parley profile list, parley identity list")
}
