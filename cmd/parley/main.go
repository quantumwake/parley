// parley is the plugin binary: Claude Code hooks call `parley hook`,
// people call `parley enroll <url>` and `parley whoami`, and
// `parley fakedir` runs the test directory for local spikes.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/gatecli"
	"github.com/quantumwake/parley/pkg/kindrun"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	bgseat "github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/tui"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

//go:embed VERSION
var version string

func main() {
	// Every request says which parley sends it (pkg/clientver), the gate's
	// and help's included, so the version is known before anything runs.
	plugin.ClientVersion = strings.TrimSpace(version)

	// The approval gate reads a command line that can hold flags of its own
	// (--profile, --help): it runs before any of them is read (gate.go).
	if len(os.Args) > 1 && os.Args[1] == "gate" {
		os.Exit(gatecli.Main(os.Args[2:], realGateIO()))
	}

	// The two parts of a background agent that are processes of their own
	// (pkg/seat). parley starts them, and no person does.
	if len(os.Args) > 1 && (os.Args[1] == bgseat.GuardCommand || os.Args[1] == bgseat.CheckCommand) {
		os.Exit(seatPart(os.Args[1], os.Args[2:]))
	}

	// So does parley kind: its words are for kubectl and helm.
	if len(os.Args) > 1 && os.Args[1] == "kind" {
		os.Exit(kindrun.Main(context.Background(), os.Args[2:], kindrun.Real()))
	}

	// --profile is global: it is taken out of the arguments before any
	// command parses its own flags, and every resolution in this process
	// (and in the processes it starts) uses it.
	rest, profileName, err := takeProfileFlag(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "parley:", err)
		os.Exit(2)
	}

	// --as-person and --cross-tenant are global too: the explicit allow
	// for an agent session that writes as another identity (delegate.go).
	rest = takeActAs(rest)
	os.Args = append(os.Args[:1], rest...)
	if profileName != "" {
		plugin.SetProfileFlag(profileName)
	}

	if len(os.Args) > 1 && os.Args[1] == "kind" {
		fmt.Fprintln(os.Stderr, "parley: kind takes no flag before it, and uses no profile: parley kind <cluster> kubectl|helm <args>")
		os.Exit(2)
	}

	// The command groups of 0.10.0 are the old commands (groups.go).
	os.Args = append(os.Args[:1], groupArgs(os.Args[1:])...)

	// parley --version and parley -v are parley version.
	if len(os.Args) > 1 && isVersionFlag(os.Args[1]) {
		os.Args[1] = "version"
	}

	// The fence goes up before anything can dial, and the default transport
	// is the fenced one, so a client nobody listed is fenced too.
	netfence.Set(plugin.CurrentProfile().Policy())
	http.DefaultTransport = clientver.Wrap(netfence.Transport())

	// Help for `approve check`, wherever the words stand, is a usage line and
	// exit 2, never 0 (approveHelp).
	if approveHelp(os.Args[1:]) {
		fmt.Println("no proof, do not act: " + approveUsage)
		os.Exit(2)
	}

	if len(os.Args) < 2 || os.Args[1] == "help" || isHelpFlag(os.Args[1]) || listWord(os.Args[1]) {
		// Help that was asked for by name is the answer, so it goes to stdout.
		asked, out := os.Args[min(2, len(os.Args)):], os.Stderr
		if len(os.Args) > 1 && listWord(os.Args[1]) {
			asked = os.Args[1:]
		}

		if len(asked) > 0 {
			out = os.Stdout
		}

		os.Exit(runHelp(asked, out, os.Stderr))
	}

	// `parley approve` answers by its exit code, and 0 is a yes: it never goes
	// through the help path, which ends in 0. Its help is a usage line, exit 2.
	if help, ok := commandHelp(os.Args[1:]); ok && os.Args[1] != "approve" {
		fmt.Print(styleHelp(newPrinter(os.Stdout), help))
		os.Exit(0)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var exit int // the exit code of a command that answers by it (parley approve check)
	switch os.Args[1] {
	case "setup":
		err = cmdSetup(ctx, os.Args[2:])
	case "uninstall":
		err = cmdUninstall(ctx, os.Args[2:])
	case "hook":
		env := plugin.EnvFromProcess()
		env.HookEvent = hookEventArg(os.Args[2:])
		if len(os.Args) > 2 && os.Args[2] == "rewake" {
			os.Exit(cmdRewake(env))
		}

		env.Rewake = hookFlag(os.Args[2:], "--rewake")
		env.RecordOnly = hookFlag(os.Args[2:], "--record-only")
		err = plugin.Handle(ctx, env, os.Stdin, os.Stdout)
	case "listen":
		err = cmdListen()
	case "enroll":
		err = cmdEnroll(ctx, os.Args[2:])
	case "profile", "profiles":
		err = cmdProfile(os.Args[2:])
	case "whoami":
		err = cmdWhoami(ctx, os.Args[2:])
	case "delegate", "delegation", "delegations":
		err = cmdDelegate(os.Args[2:], profileName, os.Stdout)
	case "gateway":
		err = cmdGateway(os.Args[2:], actingEnv(), os.Stdout)
	case "approve":
		exit, err = cmdApprove(ctx, os.Args[2:], actingEnv(), os.Stdout)
	case "login":
		err = cmdLogin(ctx, os.Args[2:])
	case "logout":
		err = cmdLogout(ctx, os.Args[2:])
	case "org", "orgs", "organization", "organizations":
		err = cmdOrg(ctx, os.Args[2:])
	case "agent", "agents":
		err = cmdAgent(ctx, os.Args[2:])
	case "auth":
		if len(os.Args) > 2 && os.Args[2] == "id-token" {
			os.Exit(cmdIDToken(ctx, os.Args[3:], os.Stdout, os.Stderr))
		}
		err = cmdAuth(ctx, os.Args[2:])
	case "identity", "identities":
		err = cmdIdentity(ctx, os.Args[2:])
	case "status":
		err = cmdStatus(ctx)
	case "accounts":
		err = cmdAccounts(ctx, os.Args[2:])
	case "settings":
		err = cmdSettings(os.Args[2:])
	case "config":
		err = cmdConfig(os.Args[2:])
	case "participant":
		err = cmdParticipant(os.Args[2:])
	case "roster":
		err = cmdRoster(os.Args[2:])
	case "features":
		err = cmdFeatures(os.Args[2:])
	case "gates":
		err = cmdGates(os.Args[2:], os.Stdout)
	case "bg":
		err = cmdBg(ctx, os.Args[2:], os.Stdout)
	case "bg-run":
		err = cmdBgRun(ctx, os.Args[2:])
	case "enable":
		err = cmdEnableFeature(os.Args[2:], true)
	case "disable":
		err = cmdEnableFeature(os.Args[2:], false)
	case "scope":
		err = cmdScope(os.Args[2:], os.Stdout)
	case "install-path":
		err = cmdInstallPath(os.Args[2:])
	case "console":
		err = errConsoleGone
	case "tui":
		err = cmdTUI()
	case "find":
		err = cmdFind(ctx, os.Args[2:])
	case "sessions":
		err = cmdSessions(ctx, os.Args[2:])
	case "conversation":
		err = cmdConversation(ctx, os.Args[2:])
	case "create", "list", "join", "leave", "subscriptions", "post", "read", "grant":
		err = cmdConversation(ctx, os.Args[1:])
	case "delete":
		err = cmdDelete(ctx, os.Args[2:])
	case "describe":
		err = cmdDescribe(ctx, os.Args[2:])
	case "classify":
		err = cmdClassify(ctx, os.Args[2:])
	case "daemon":
		err = cmdDaemon(ctx, os.Args[2:])
	case "replay":
		err = cmdReplay(ctx, os.Args[2:])
	case "cleanup-conformance":
		err = cmdCleanup(ctx, os.Args[2:])
	case "fakedir":
		err = cmdFakeDir(ctx, os.Args[2:])
	case "labels":
		err = cmdLabels(ctx, os.Args[2:])
	case "wait":
		err = cmdWait(ctx, os.Args[2:])
	case "arm":
		err = cmdArm(os.Args[2:])
	case "disarm":
		err = cmdDisarm()
	case "record":
		err = cmdRecord(os.Args[2:], os.Stdout)
	case "presence":
		err = cmdPresence(ctx, os.Args[2:])
	case "work":
		err = cmdWork(ctx, os.Args[2:])
	case "statusline":
		err = cmdStatusLine(os.Args[2:])
	case "mcp":
		err = errMCPGone
	case "version":
		err = cmdVersion(ctx, os.Args[2:])
	case "upgrade-check":
		err = cmdUpgradeCheck(ctx)
	case "upgrade":
		err = cmdUpgrade(ctx, os.Args[2:])
	default:
		unknownCommand(os.Stderr, os.Args[1])
		_ = cmdHelp(nil, os.Stderr)
		os.Exit(2)
	}

	if err == nil && exit != 0 {
		os.Exit(exit)
	}

	// This parley is too old for its directory: the directory said so, or
	// the floor it is known to have stopped the command before it sent
	// anything. A failure in a process that met a 426 is that too, however
	// the caller wrapped it.
	if err != nil {
		if e, ok := clientver.AsTooOld(err); ok {
			printTooOld(os.Stderr, e)
			os.Exit(exitTooOld)
		}

		if e := clientver.Tripped(); e != nil {
			printTooOld(os.Stderr, e)
			os.Exit(exitTooOld)
		}
	}

	if err != nil && plugin.SessionSeatEnded(plugin.EnvFromProcess(), err) {
		termui.Error(os.Stderr, errors.New(plugin.SeatEnded))
		os.Exit(3)
	}

	if err != nil {
		termui.Error(os.Stderr, readable(err))
		if plugin.NoSeat(err) {
			fmt.Fprintln(os.Stderr, "parley: this account is in no organization yet: `parley org create \"<name>\"`, or `parley org join <invitation link or code>`")
		}
		if plugin.SponsorAway(err) {
			fmt.Fprintln(os.Stderr, "parley: this agent is stopped until the person who made it uses their sign-in again: they run `parley whoami` with their own profile, on any machine, or `parley login` when that says to. If they left the organization, make a new agent")
		}
		if plugin.OldDirectoryAddress(err) {
			fmt.Fprintln(os.Stderr, oldAddressHint)
		}
		switch {
		case errors.Is(err, enroll.ErrTokenRejected), errors.Is(err, enroll.ErrAlreadyEnrolled),
			errors.Is(err, enroll.ErrPassphraseRequired), errors.Is(err, enroll.ErrPassphraseInvalid),
			plugin.SignInLost(err):
			os.Exit(3)
		}

		os.Exit(4)
	}
}

// oldAddressHint does not repeat the address of the redirect as a command: a
// person must check where the sign-in goes.
const oldAddressHint = "parley: this directory has another address now. Ask the person who runs it for the address. " +
	"Then, in your own terminal: `parley settings directory --directory <address>`, or enroll again there with a new link"

// runHelp is help that was asked for, and its exit code. An error says no link.
func runHelp(asked []string, out, errs io.Writer) int {
	if err := cmdHelp(asked, out); err != nil {
		termui.Error(errs, errors.New(withoutLinks(err.Error(), asked)))
		return 2
	}

	return 0
}

// readable is err for a person: no error shows an enrollment token, or a link
// of this command that is written in another way.
func readable(err error) error { return errors.New(withoutLinks(err.Error(), os.Args[1:])) }

func withoutLinks(s string, args []string) string {
	for _, a := range args {
		if i := strings.Index(a, "http"); i >= 0 && strings.Contains(a, "/enroll") {
			s = strings.ReplaceAll(s, a[i:], "<link>")
		}
	}

	return enroll.Hide(s)
}

// usageText is the whole help text.
func usageText() string {
	return `parley ` + strings.TrimSpace(version) + `  (agent sessions and org channels on statefs)

Once this machine is signed in to a statefs organization, sessions are
recorded as conversations that identity can access: org channels, teams,
what it owns and shares, and private agent records.

HELP
  parley help <command>         one command, for example: parley help profile create
  parley help                   the commands that most people need   --advanced  every command, in groups
                                  --default --advanced  make that your list; --default --basic  go back
  parley help --all             this text

START HERE
  parley login                  a guide on a terminal: this machine as one tree, then what to do with the
                                  arrow keys: sign in (or set up parley here), who your agents act as,
                                  sign out. Any flag below answers it for a script   --no-tui  numbered lines
  parley accounts               what signs in on this machine, as a tree: each profile (its directory, and
                                  your sign-in or agent keys), its keys and the live agent sessions that act
                                  as each, then the names the sessions here use. All of it is on this
                                  machine   --verbose
  parley install [host]         add parley to the agent CLIs on this machine: the same as parley setup auto
                                  (with a host: parley setup <host>)   --verbose
  parley settings               where parley is on, recording, the features and the gates, in one place

ACCOUNTS (the words under parley accounts are the commands below them, with the same flags)
  parley accounts guide [action]   the guide of parley login; with an action, only that one:
                                  setup, sign-in, who, use, agent-new, agent-have, link, roster, sign-out
  parley accounts use <profile> parley profile use
  parley accounts agent create|attach|list|remove   parley agent ...
  parley accounts name <name>   parley participant: the name this session posts under
  parley accounts roster [add|remove]   parley roster ...
  parley accounts org list|use|create|join|invite   parley org ...
  parley accounts whoami        parley whoami
  parley accounts logout        parley logout
  parley accounts identity list|use|remove   parley identity ...
  parley accounts profile create|show|remove|list   parley profile ...
  parley accounts enroll <link> parley enroll

SETTINGS (the words under parley settings are the commands below them, with the same flags)
  parley settings parley on|off|clear   parley scope ...
  parley settings record on|off|status   parley record ...
  parley settings features      parley features
  parley settings enable <feature>   parley enable
  parley settings disable <feature>   parley disable
  parley settings gates         parley gates
  parley settings directory     parley config

PROFILES (one installation each: directory, identities, data, network)
  parley profile list           the profiles on this machine and which one is in use
  parley profile show [name]    a profile's settings and where its files are
  parley profile create <name>  sign in at statefs.io (--auth oidc is the default): the directory
                                  defaults to https://directory.statefs.io, and its sign-in provider
                                  (issuer, client, scopes; flow device) comes from <directory>/auth/providers
  parley profile create <name> --directory URL [--tenant T] [--network loopback|private|any]
                                  [--allow-host H] [--statefs-ai URL] [--allow-env-override] [--use]
                                  [--auth oidc|keypair [--issuer URL --client-id ID] [--flow device|pkce_loopback]
                                  [--scopes offline_access] [--redirect-port N]]
                                  statefs.ai is off unless --statefs-ai is given; the network
                                  defaults from the directory's host. With no --auth, a directory
                                  that lists no sign-in provider gets a keypair profile (enroll)
  parley profile use <name>     act for this profile   --session  --project (.parley-profile)
                                  (neither: machine default; "legacy" is the pre-profile layout)
  parley profile remove <name>  put a profile aside: its files move to ~/.parley/removed, keys included.
                                  Nothing is deleted   --yes  do not ask
  parley --profile <name> ...   this command only (or PARLEY_PROFILE=<name>)

SIGN-IN (a profile with --auth oidc signs in at an identity provider instead of enrolling a key)
  parley login                  sign this profile in: a browser on this machine (pkce_loopback), or
                                a code to approve on another device (flow device)   --no-browser
                                then it uses the account's organization: the only one, the one the
                                profile remembers, or --org SLUG (asked on a terminal when several);
                                with none it says how to create or join one.
                                On a terminal it then asks who acts in your agent sessions (a new agent,
                                one that you have, or your own account) and where: this project, this
                                terminal session, or all agents on this machine (the default). The flags
                                answer for you: --agent NAME or --own-account; --project, --session
                                (with an ID: that agent session) or --default;   --no-guide  only sign in
                                On a machine that keeps no sign-in yet, it first asks if it keeps yours:
                                "A new agent, and do not keep my sign-in on this machine" is
                                agent create --sign-in-once. For a script: --agent NAME --sign-in-once
                                [--directory URL] [--org SLUG] and a place
  parley logout                 forget the sign-in and revoke it at the provider; the next command
                                needs parley login again (exit 3). A running parley wait in that
                                profile stops at its next request (exit 3); one running when the
                                profile is signed in again as someone else stops too, and is
                                started again to act as the new sign-in
  parley auth status            the profile's auth kind and sign-in state (never a token)

ORGANIZATIONS (an oidc profile at a directory with accounts: a sign-in is an account, acting in one
organization, which the profile's tenant remembers)
  parley org list               the account's organizations; * is the one this profile uses
  parley org use <slug>         act in another of them (--session: this session only)
  parley org create "<name>"    a new organization, with you as its admin   [--slug S]
  parley org join <link|code>   redeem a person invitation (…/join#pi_… or pi_…), then use it
  parley org invite             (an admin) invite a person into this organization; prints the link
                                and code once   [--email E] [--admin] [--uses N]
  parley agent create <name>    give an agent its own seat and key, from your sign-in: no enrollment
                                URL. The directory decides if you may. It makes a profile
                                with that name. The agent ends when your seat does, and stops when your
                                sign-in is not used for some time   [--caps read,write,own]
                                --project  use it in this project   --default (or --use)  on this machine
                                --session  use it in this terminal session only (with an ID: in that
                                agent session); such an agent ends when it is not used for 7 days
                                It signs you in first when that is necessary
  parley agent create <name> --sign-in-once   for a machine that runs only agents: you sign in in
                                a browser, only to make the agent. parley keeps the agent's key and
                                its profile; it does not keep your sign-in (it is in memory, and parley
                                revokes it at the provider after). No profile of yours is needed or made.
                                The agent stops when you have not signed in anywhere for some time (7
                                days, unless the directory says otherwise); your next sign-in, on any
                                machine, starts it again   [--directory URL (default: the one in use here,
                                else https://directory.statefs.io)] [--org SLUG] [--no-browser]
  parley agent attach [<agent>] use an agent that you already have on this machine, with a key of its own
                                 here; with no name you choose one   [--as PROFILE] [--caps read,write,own]
                                 with its enrollment link, no sign-in is necessary: attach '<link>', or
                                 --link, which takes PARLEY_ENROLL_URL or asks for it
                                 [--project | --session [ID] | --default]
  parley agent list             your agents, where each was made, and its profile here   [--all]
  parley agent remove <agent>   end an agent: its seat, or its keys when the directory keeps the seat   [--yes]
                                create, attach and remove are for a person at a terminal, never an agent session
  parley auth id-token          print a current id_token for the statefs command line (refreshing it
                                when due); never signs in: with no usable sign-in it exits 3.
                                Refused in an agent session

SETUP
  parley setup                  answer a few questions on a terminal: which statefs, how to sign in (a
                                  person's login or a key), which sessions parley is on for, and who
                                  acts in them, and where. On a terminal it opens the same guide as
                                  parley login; on a machine with no profile, "Set up parley here" is
                                  first   --no-tui  numbered lines
  parley setup auto|claude|antigravity|grok|codex|cursor
                                register parley with a local agent CLI
                                  auto detects whichever of those is present, one line for each
                                  --verbose (or PARLEY_VERBOSE=1)  also the files it writes and why
                                  each host gets its hooks and the parley skill, which teaches the
                                  agent this CLI; a parley MCP server an older setup registered is
                                  removed (only parley's own entry; the rest of the file stays)
                                  grok: hooks (~/.grok/hooks/parley.json)
                                  cursor: hooks (~/.cursor/hooks.json); session is CURSOR_CONVERSATION_ID
                                  antigravity/codex: host hooks
  parley uninstall              list the hooks, old MCP entries, skills, and launcher
                                it would remove. Nothing is deleted.
                                  --yes  remove them. Identities and the recorded
                                  sessions in ~/.statefs-ai stay either way
  parley upgrade                update parley in place: run the official install script, then
                                claude plugin update parley@parley when Claude Code has the plugin.
                                Restart the agent sessions after it. A person runs it, not an agent
                                session (that prints the command for the person)
                                  --check  only compare this version with the newest release
                                  --verbose  the installer's detail too
  parley enroll <url|token>     enroll this machine with a URL minted by your
                                organization's admin or a statefs console (single use)
                                  --caps read,write  --out PATH  --name N  --reset  --label L  --default
                                  with no URL it takes PARLEY_ENROLL_URL, so it is not in the process list
                                  --passphrase-file F  for a protected link ("-" = stdin); without it a
                                  terminal prompts (hidden) and a piped stdin is read. Never on argv
                                  (own: title, describe, share and delete what this identity creates)
  parley status                 enrollment, directory, and conversations recorded here
  parley config                 where parley is enrolled, and why
                                  --directory URL  --statefs-ai URL  set them ("" resets the directory and
                                  turns statefs.ai off; statefs.ai has no default;
                                  STATEFS_DIRECTORY / STATEFS_AI_APP still win)
                                  --gate NAME=COMMAND  judge posts that would interrupt this session with
                                  a command (the post as JSON on stdin, {"verdict":"react|context|display|
                                  ignore"} on stdout); it may only quiet a post, never raise one. None by
                                  default.   --no-gates  --gate-timeout-ms N
  parley gates                  which shell commands of an agent are checked before they run
                                  parley gates on|off github      gh, git, hub, HTTP calls to GitHub
                                  parley gates on|off kubernetes  kubectl, helm
                                  parley gates allow kubernetes --context <name>   only that cluster
                                  a person runs these; they count from the next command
  parley bg list                agents with no terminal, which a post wakes (parley enable bg-agents first)
                                  parley bg start --name N --channel C [--channel C2] [--model M]
                                    [--allow 'make test']  a command that it may run, exactly so; repeatable
                                    [--from ID]  one more identity whose posts wake it; without it, only yours
                                    [--here]  work in this folder; without it, in a new git worktree
                                  parley bg stop|resume|logs <name>; resume keeps the context
                                  parley bg send <name> --text T   post to it in its first channel
                                  a person starts and resumes one; it is your own claude, with your login
  parley features               the optional paths, what they do, and whether they are on here
  parley enable <name>          turn one on for this machine; parley disable <name> turns it off
                                  each has a default; parley features shows it
  parley enable <name> --project  the same for this project, in .parley-features (ste, route-cache, ticket-cache)
  parley scope                  is parley on in this directory, and why (the hooks obey it)
  parley scope off|on           parley off (or on again) for every session on this machine
                                  (~/.parley/scope); on is the built-in default
  parley scope on|off --project parley on (or off) for this project: the git root, or this
                                  directory outside git (.parley-scope); the nearest rule wins
  parley scope clear --project  remove this project's rule; the machine default decides again
  parley scope on|off --session  parley on (or off) for this agent session only; it wins over the
                                  project and the machine. On starts now: nothing earlier is recorded
  parley scope clear --session  remove this session's rule
  parley enable --project       the same as parley scope on --project
  parley disable --project      the same as parley scope off --project
  parley statusline             one line for a CLI status line: this session's name and short id
                                  --channels  the per-conversation counts it used to show
  parley participant [name]     the handle this session speaks under — what others see instead of
                                this machine's identity; setting it updates every conversation
                                already followed, and later joins inherit it. With a roster, the name
                                must be in it, and the session acts as the name's identity
  parley roster                 the names of the participants on this machine, their identities, and
                                which live session uses each one. The user changes it:
                                  parley roster add <name> --identity <profile>[/<identity>] (can repeat)
                                  parley roster remove <name> [--identity <profile>[/<identity>]]
  parley whoami                 prove the identity can log in, and say what type it is: its kind
                                (person, agent, service or application), tenant or organization,
                                profile, and auth
                                (keypair: which enrolled key; oidc: which account); then the commands
                                that list and switch identities, organizations and profiles
  parley identity list          the identities on this machine and which one parley acts as
                                  --verify also logs each in and shows its caps
  parley identity use <name>    act as this identity (every command, hook and wait here)
                                  --session  this Claude/Grok session only
                                  --project  this working directory (.parley-identity)
                                  (neither: machine default)   --tenant T
  parley approve check <question id> --channel <name> [--needs merge|release|delete]
                                is an approval from Slack true? exit 0 is a yes; anything else: do not act
  parley gate check -- '<command line>'
                                the approval gate: may this command run? A merge, a release or a delete
                                needs an approved ask_* with --action, and the prefix
                                PARLEY_APPROVAL=<question id> PARLEY_CHANNEL=<channel>; one use, 1 hour
                                (merge) or 15 minutes; kubectl and helm never. One JSON line;
                                exit 0 allow, 1 deny, 2 error
                                  --hook claude|codex|cursor|grok  read the CLI's pre-tool hook JSON on stdin
  parley gate run -- <program> [args...]
                                check the command, then run it (for an agent CLI with no pre-command hook)
  parley kind <cluster> kubectl|helm <args>
                                run kubectl or helm on a local kind cluster, and on no other: for agents,
                                whose own kubectl and helm the approval gate refuses
  parley gateway [confirm]      which Slack gateway parley trusts; confirm accepts a changed one (a person, in a terminal)
  parley delegate allow --profile <name> --session <id>
                                in your own terminal: let one agent session write as that profile's
                                identity (a person, or another tenant) without --as-person
                                  [--identity N] [--channels a,b] [--kinds status,comment] [--for 8h]
                                  (default 8h, at most 168h; an agent session cannot allow itself)
  parley delegate list          the active delegations   [--session <id>]
  parley delegate revoke <id>   end one   (--session <id>: that session's; --all: every one)
  --as-person                   this command only: an agent session may write as the person its
                                --profile or --identity names. Use it only when that person asked
  --cross-tenant                this command only: an agent session may write as an agent identity
                                in another tenant. Use it only when the user asked
  parley identity remove <name> delete the local key file (not the server enrollment)
                                  type the identity username to confirm, or pass --force --yes
  parley install-path [--dir D] link parley into a directory on your PATH
  parley labels [--limit N]     which scope labels exist and their values, so you know what
                                you can filter on before searching

VIEW
  parley tui                    terminal UI (k9s-style), this terminal, no browser.
                                With no profile yet it asks a few questions and makes one.
                                1 CHANNELS: the channels; enter opens one.
                                2 ACCOUNTS: the profiles, their keys and live sessions, the sign-in,
                                the names. On the profile under ▶: enter opens it (on a key: its
                                channels, this TUI only), l signs in, u and p choose it for the
                                machine or the project, x puts it aside. On the profile in use:
                                s signs out, o lists the organizations. w: who your agents act as.
                                3 SESSIONS: who is on this machine. 4 SETTINGS: the name and features
                                :  searches, completes and runs any command
                                ctrl+g  Galactic mode: every command and every detail
                                j/k  enter  esc  / filter  r refresh  ? keys  q quit

YOUR RECORDED SESSIONS
  parley sessions [--limit N]   this identity's recorded sessions, newest first, each with the
                                claude --resume line when its transcript is on this machine
                                (otherwise it says why it cannot be resumed from here)
  parley find [k=v ...]         conversations this identity can see, by label
                                  e.g.  parley find agent=<me>   parley find session=<id>
                                  --heads also reads each conversation's row count (slower)
  parley describe [name|id] --title T [--description D] [--tags a,b]
                                title and describe a conversation (no target = the session
                                recording now); labels the namespace and logs a meta.purpose row
  parley classify [--dry-run]   file what this identity owns under the console's groups: every
                                namespace parley made that has no class gets one (channels
                                shared; session records private, session). Never one with a
                                class already, never another product's. --dry-run changes nothing
  parley replay <name|id>       print a conversation in order
                                  --from N  --json  --diff <transcript.jsonl>  (checks nothing is missing)

SHARED CONVERSATIONS (channels your tenant can find)
  parley list [--tag T] [--q X] shared conversations in your tenant; access says owner,
                                admin, tenant (open to all members) or grant? (ask an admin)
  parley create <name>          start one   --description "..."  --tags a,b
  parley join <name>            follow it: new posts are injected at the start of your turns
                                  --as <handle>  the handle to speak under in it
                                  --mode full|digest   --pick all|first|<persona>   (cap: 20)
  parley leave <name>           stop following
  parley subscriptions          what you follow, with read cursors
  parley post <name> --text T   say something   --kind question|answer|comment|report|status (exchange)
                                  --text-file F  the body from a file (- for stdin): multi-line markdown,
                                  which a shell cannot quote safely
                                  --to <user>  --reply-to <event id>  --tags a,b
                                ask a person in Slack: --kind ask_approval|ask_merge|ask_release|ask_delete
                                  ask_merge|ask_release|ask_delete need --action: repo=owner/name,pr=N,head=<full commit id>
                                  | repo=owner/name,tag=T,head=<full commit id> | target=<text>[,repo=owner/name]
                                  (then parley approve check reads the decision, and parley gate check guards the step)
                                or work: --kind request | claim [--reply-to <request> | --subject <path|branch|PR>] | close --reply-to <claim> --outcome resolved|handed_over|dropped
                                  board: request/claim --stage <key>; --kind move --reply-to <claim> --stage <key> [--evidence E]
                                  the channel you post in is the board; --project is the old project id and is not required
                                  initiatives: close --outcome resolved --shipped-in <url|sha|tag>; request|question --decide <identity|handle>;
                                  objective --part-of <objective id>; request|objective --label key=value (repeatable)
                                  a move out of a ready stage needs an assessment on the claim from another agent; out of approved, from an approver
                                or objectives: --kind objective --goal --done-when --owner [--state] [--amends]
                                             --kind assessment --objective --claim --evidence --mark --evidence-kind --not-checked --who-said --who-may --judge
  parley work [name...] [--all] open and claimed work in the conversations followed (--all includes closed),
                                grouped by stage, flagging work with no objective   --stage <key>  --objective <id|none>  --label key=value
                                parley keeps a local index of each channel's work posts. You can delete it.
                                parley rebuilds it from the channel and says so on stderr.
  parley read <name>            catch up from your cursor   --from N   --peek (keep the cursor)   --wait 90s (block until someone else posts)
  parley wait [name...]         block until a followed conversation has a post from another session, print it, exit;
                                an agent seat wakes only for a post to it or to everyone, an open question or
                                request, or a reply to it, and keeps the rest for its next prompt (a viewer: every post);
                                after 60m asks to be re-armed; a 401/403 still ends the wait; a DNS/dial miss is
                                ridden out (laptop lid) unless --on-unreachable=exit
                                (run it as a background task: its exit wakes an idle agent)   --timeout 50m
                                  --take-over  replace this session's wait even when it serves another
                                  live agent process
  parley arm                    record that this session wants a listener. It does not start the
                                wait; run parley wait in the background. The record outlives the
                                wait, so the next session start asks for it again.   --status
  parley disarm                 stop this session's wait and do not ask again on the next start
  parley record off|on|status   stop or resume recording this session (the listener is unchanged)
                                  off --project  no session of this project is recorded;
                                  channels, posts and the listener work there as always
  parley grant <name> --user U  share a conversation you own   --access read|write|read,write
                                (needs the own capability; a tenant admin with manage can share any)
                                --identity PATH   act as another local identity for this call
  parley delete <name|id>       remove a conversation you own (own capability; admins with manage: any)
                                --identity PATH   act as another local identity

INTERNAL (called by the Claude Code plugin)
  parley hook                   reads a hook event on stdin
  parley daemon --session ID --transcript PATH [--cwd DIR]
  parley fakedir [--listen :8477] [--username U]     local fake directory for tests (never production)
  parley cleanup-conformance [--dry-run]             delete purpose:conformance namespaces only
  parley version [--check]      this build; --check asks GitHub for the newest release now
                                  (parley --version and parley -v are the same)
  parley bg-run <name>          the process that holds a background agent (parley bg starts it)
  parley upgrade-check          the detached once-a-day release check a hook starts

EXAMPLES
  parley enroll '<enrollment url>'                             first time on this machine
  parley status                                                 am I enrolled, what was recorded
  parley describe --title "Abyss Dive" --description "canvas arcade game built from one prompt"
  parley tui                                                    terminal UI
  parley list --tag ci                                          shared conversations tagged ci
  parley create platform --description "platform team" --tags ci,infra
  parley join platform --mode digest                            follow, reports and summaries only
  parley post platform --kind question --text "who owns the migrate race?" --to '*'
  parley post platform --kind answer --reply-to 01M1WRYRM3JGW3N6SM3R9G236C --text "me"
  parley read platform                                          catch up from where I left off
  parley read swarm-notes --wait 90s                            wait up to 90 s for someone to post, then print it
  parley find agent=my-agent --heads                            my recorded sessions with row counts
  parley replay 'my-agent/myrepo#ecd9b945' --diff ~/.claude/projects/.../<session>.jsonl
  parley delete parley-test-2002 --identity manage

Profile:   --profile, else PARLEY_PROFILE, else a session pin, else the pin of the terminal session
           that the agent was started in, else ./.parley-profile, else ~/.parley/default, else legacy
           (the paths below)
Directory: STATEFS_DIRECTORY, else ~/.statefs-ai/config.json, else the enrolled default
Identity:  a command's --identity, else STATEFS_KEY_FILE, else PARLEY_IDENTITY, else a session pin,
           else ./.parley-identity, else the config, else ~/.statefs/identity; every command, the
           hooks, parley wait and parley tui read the pins the same way
           (a named profile uses its profile.json and ignores STATEFS_* unless allow_env_override;
           an oidc profile has no identity file and no pins: it acts as its parley login)
Session:   PARLEY_SESSION, else the host's (CLAUDE_CODE_SESSION_ID, GROK_SESSION_ID, CODEX_THREAD_ID,
           CURSOR_CONVERSATION_ID, KAS_SESSION_ID, Antigravity's), else derived: from this terminal tab's shell, or
           with no terminal (cron, scripts) from the parent process. A derived session is a viewer:
           its wait and read show every post but its own and take nothing from agent sessions.
           A recurring job keeps one session and cursor by setting PARLEY_SESSION to a fixed UUID.
           parley whoami and parley status print it; guide: docs/guides/01_sessions.md
Exit:      0 done, 2 usage, 3 sign in or enroll first, 4 any other error, 5 this parley is too
           old for the directory (parley upgrade)
`
}

func hookEventArg(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--event" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// hookFlag reports whether a bare flag is among the hook's arguments.
func hookFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

// cmdRewake runs `parley hook rewake`, Claude Code's asyncRewake hook, and
// answers its exit code: 2 wakes the session with what it wrote to stderr.
// SIGTERM is how a hook is ended (Claude Code's timeout or exit, parley's
// SessionEnd hook, `parley disarm`); it cancels the wait so nothing taken
// is lost, and the hook exits 0 with nothing written.
func cmdRewake(env plugin.Env) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return plugin.RewakeHook(ctx, env, os.Stdin, os.Stderr)
}

// cmdListen runs `parley listen`, the listener the rewake hook starts.
func cmdListen() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return plugin.Listen(ctx, plugin.EnvFromProcess())
}

// splitEnrollArgs pulls known flags out of args wherever they sit, so
// `parley enroll --default URL` and `parley enroll URL --default` are the
// same. Anything that is not a known flag is the URL, even when it starts
// with a dash.
func splitEnrollArgs(args []string) (flags, positional []string) {
	takesValue := map[string]bool{
		"directory": true, "label": true, "out": true, "tenant": true, "caps": true,
		"name": true, "passphrase-file": true,
	}
	boolFlag := map[string]bool{
		"default": true, "reset": true, "h": true, "help": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if name, ok := enrollFlagName(a); ok && (takesValue[name] || boolFlag[name]) {
			flags = append(flags, a)
			if takesValue[name] && !strings.Contains(a, "=") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		positional = append(positional, a)
	}
	return flags, positional
}

func enrollFlagName(a string) (string, bool) {
	if a == "-" || !strings.HasPrefix(a, "-") {
		return "", false
	}
	name := strings.TrimLeft(a, "-")
	name, _, _ = strings.Cut(name, "=")
	return name, name != ""
}

// enrollURLEnv can hold the enrollment URL in place of the argument. The URL
// is a secret, and every user of the machine can read an argument. The
// environment is for this user's own processes only.
const enrollURLEnv = "PARLEY_ENROLL_URL"

// enrollArgs is the URL given, else the one in the environment.
func enrollArgs(positional []string) []string {
	if u := os.Getenv(enrollURLEnv); len(positional) == 0 && u != "" {
		return []string{u}
	}

	return positional
}

func cmdEnroll(ctx context.Context, args []string) error { return enrollWith(ctx, args, true) }

// enrollWith is cmdEnroll; next says what a person can do then, which parley
// setup says itself.
func enrollWith(ctx context.Context, args []string, next bool) error {
	env := plugin.EnvFromProcess()
	if plugin.UsesOIDC(env) {
		return fmt.Errorf("profile %s: %w (%s)", env.Profile.Name, plugin.ErrOIDCEnroll, plugin.LoginHint(env))
	}
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // main says the error, without the link
	directory := fs.String("directory", env.Directory, "directory base URL when the token is bare (default: the config from enroll)")
	label := fs.String("label", "", "label for the registered key (default statefs-ai@hostname)")
	out := fs.String("out", enrollOutDefault(env), "identity file path (default ~/.statefs/identity, or the profile's identity)")
	name := fs.String("name", "", "enroll a named identity (identities/<name>/identity in this profile); overrides --out")
	reset := fs.Bool("reset", false, "replace an existing identity file")
	makeDefault := fs.Bool("default", false, "make this identity the machine's default for hooks and commands (automatic when --out is the default path or no default exists yet)")
	tenant := fs.String("tenant", enrollTenantDefault(env), "acting tenant for the verification exchange")
	caps := fs.String("caps", "", "narrow this key to a subset of what the token grants, e.g. read,write (default: everything the token grants; asking for more burns the token)")
	passFile := fs.String("passphrase-file", "", "read a protected link's passphrase from this file (\"-\" = stdin); otherwise a terminal prompts and a piped stdin is read")
	flagArgs, positional := splitEnrollArgs(args)
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}

	if positional = enrollArgs(positional); len(positional) != 1 {
		return errors.New("enroll needs exactly one URL or token")
	}

	req, err := enroll.ParseURL(positional[0])
	if err != nil {
		return err
	}

	if req.Directory == "" {
		req.Directory = strings.TrimRight(*directory, "/")
	}

	if req, err = plugin.EnrollTarget(env, req); err != nil {
		return err
	}

	if *name != "" {
		*out = plugin.IdentityArg(*name)
	}

	cur := plugin.LoadConfig()
	opts := enroll.Options{Label: *label, Path: *out, Reset: *reset, Caps: splitCaps(*caps), HTTP: env.HTTPClient(30 * time.Second)}
	// A file is read up front; a prompt only when the link or the directory
	// says the token is protected.
	if *passFile != "" {
		if opts.Passphrase, err = readPassphrase(*passFile); err != nil {
			return err
		}
	}
	opts.Prompt = func() (string, error) { return readPassphrase("") }

	if err := enrollForPerson(env, cur, *out, *makeDefault); err != nil {
		return err
	}

	res, err := enroll.Enroll(ctx, req, opts)
	if err != nil {
		return err
	}

	ui := newPrinter(os.Stdout)
	if ui.Styled() {
		ui.Success("Enrolled %s", res.Username)
		ui.Fields(termui.F("identity file", res.Path), termui.F("public key", res.PublicKey))
	} else {
		fmt.Printf("enrolled: %s\nidentity file: %s\npublic key: %s\n", res.Username, res.Path, res.PublicKey)
	}

	st, err := enroll.VerifyWith(ctx, env.HTTPClient(30*time.Second), res.Directory, res.Path, *tenant)
	if err != nil {
		return fmt.Errorf("enrolled but the token exchange failed: %w", err)
	}

	if ui.Styled() {
		ui.Success("Verified: %s issued an acting token for %s", st.Directory, st.Username)
	} else {
		fmt.Printf("verified: acting token issued for %s at %s\n", st.Username, st.Directory)
	}
	// The default identity is the one hooks and plain commands use when no
	// pin applies (acting.go). An enrollment into another path (a swarm
	// agent, a manage key) must not hijack it: only the default path, a
	// missing default, or --default writes the config.
	isDefaultPath := res.Path == plugin.DefaultIdentityPath(env)
	if *makeDefault || isDefaultPath || cur.Identity == "" {
		// A link from an installation's portal may name a statefs.ai. It
		// never turns statefs.ai on: only the profile's own setting does.
		ai := cur.StatefsAI
		if req.StatefsAI != "" && ai != req.StatefsAI {
			say(ui, true, "the link names statefs.ai %s; profile %s keeps statefs.ai %s (parley config --statefs-ai URL turns it on)", req.StatefsAI, env.Profile.Label(), plugin.OffIfEmpty(ai))
		}
		if err := plugin.SaveConfig(reenrolled(cur, res.Directory, res.Path, *tenant, ai)); err != nil {
			return fmt.Errorf("config: %w", err)
		}

		where := "this machine"
		if env.Profile.Named() {
			where = "profile " + env.Profile.Name
		}

		say(ui, false, "default identity for %s: %s (%s)", where, res.Username, plugin.ConfigPath())
	} else if env.Profile.Named() {
		// A profile created without a directory takes the first enrollment's,
		// whichever identity it was for.
		if cur.Directory == "" {
			cur.Directory = res.Directory
			if err := plugin.SaveConfig(cur); err != nil {
				return fmt.Errorf("config: %w", err)
			}
			say(ui, false, "profile %s directory: %s", env.Profile.Name, res.Directory)
		}
		say(ui, true, "extra identity in profile %s (its default stays %s); act as it with `parley identity use %s`, or re-run with --default", env.Profile.Name, filepath.Base(filepath.Dir(cur.Identity)), filepath.Base(filepath.Dir(res.Path)))
	} else {
		say(ui, true, "extra identity (the machine's default stays %s); use it with STATEFS_KEY_FILE=%s, or re-run with --default", filepath.Base(filepath.Dir(cur.Identity))+"/"+filepath.Base(cur.Identity), res.Path)
	}

	if next && ui.Styled() {
		enrollNext(ui, env)
	}

	return nil
}

// say prints one line: as it always was on a pipe, and on a terminal as a
// success line, or a warning when warn is set.
func say(p *termui.Printer, warn bool, format string, a ...any) {
	switch {
	case !p.Styled():
		p.Line(format, a...)
	case warn:
		p.Warn(format, a...)
	default:
		p.Success(format, a...)
	}
}

// enrollNext is the Next block after an enrollment, on a terminal.
func enrollNext(p *termui.Printer, env plugin.Env) {
	prefix := hintPrefix(env)
	p.Next(
		termui.S(prefix+" whoami", "check the identity and what chose it"),
		termui.S(prefix+" identity list", "the identities in this profile"),
		scopeStep(),
	)
}

// identityTable is identity list on a terminal: one row per identity under
// column headers, the one in use marked, and what chose it.
func identityTable(ctx context.Context, p *termui.Printer, env plugin.Env, ids []plugin.LocalIdentity, pinnedBy string, verify bool) {
	if len(ids) == 0 {
		p.Warn("no identities in profile %s", env.Profile.Label())
		p.Next(termui.S(hintPrefix(env)+" enroll '<enrollment url>'", "enroll one with a URL from your organization's admin"))
		return
	}

	headers := []string{"NAME", "USERNAME", "DIRECTORY"}
	if verify {
		headers = append(headers, "CAPS")
	}

	rows := make([][]string, 0, len(ids))
	current := -1
	for i, id := range ids {
		if id.Current {
			current = i
		}

		row := []string{id.Name, id.Username, id.Directory}
		if verify {
			row = append(row, verifiedCaps(ctx, p, env, id))
		}

		rows = append(rows, row)
	}

	p.Heading("Identities in profile " + env.Profile.Label())
	p.Table(headers, rows, current)
	p.Blank()
	by := chosenByDefault
	switch {
	case plugin.ProfileEnv(env.Profile, "STATEFS_KEY_FILE") != "":
		by = chosenByKeyFile
	case pinnedBy != "":
		by = pinnedBy + "; the profile's default is " + plugin.IdentityName(env)
	}

	p.Line("%s", p.Faint("* acts here, chosen by "+by))
	p.Next(
		termui.S(hintPrefix(env)+" identity use <name>", "switch: --session for this session, --project for this directory"),
		termui.S(hintPrefix(env)+" whoami", "prove the one in use can log in"),
	)
}

// verifiedCaps logs id in and answers its caps for identity list --verify.
func verifiedCaps(ctx context.Context, p *termui.Printer, env plugin.Env, id plugin.LocalIdentity) string {
	cl := plugin.MyClaims(ctx, env.WithIdentity(id))
	if cl.Sub == "" {
		return p.Warning("login failed")
	}

	caps := strings.Join(cl.Caps, ",")
	if cl.IsAdmin {
		caps += " admin"
	}

	return caps
}

// enrollOutDefault is where an enrollment writes when --out is not given:
// STATEFS_KEY_FILE or ~/.statefs/identity for legacy (as before profiles),
// the profile's identity for a named profile.
func enrollOutDefault(env plugin.Env) string {
	if env.Profile.Named() {
		return env.IdentityPath
	}

	return os.Getenv("STATEFS_KEY_FILE")
}

// enrollForPerson refuses an agent session that would say who the machine acts
// as. It can still make the first key of a profile that the command names.
func enrollForPerson(env plugin.Env, cur plugin.Config, out string, makeDefault bool) error {
	if out == "" {
		out = identityfile.DefaultPath()
	}

	err := notForAgent("the identity that this machine acts as")
	if err == nil {
		return nil
	}

	// An agent writes only a new key, and only into the profile it acts in.
	if !plugin.InIdentityFolder(env, out) {
		return notForAgent("a key outside the keys of profile " + env.Profile.Label())
	}

	if _, serr := os.Stat(out); serr == nil {
		return notForAgent("a key that is there already (" + out + ")")
	}

	// The first enrollment also says the directory of a profile with none.
	// A disk that ignores capitals (macOS, Windows) takes identities/Default as
	// identities/default. A refusal too many is safe.
	isDefault := makeDefault || strings.EqualFold(absFile(out), absFile(plugin.DefaultIdentityPath(env))) || cur.Identity == "" || env.Profile.Named() && cur.Directory == ""
	if !isDefault {
		return nil
	}

	// The first key of a profile that nothing uses yet.
	named := env.Profile.Named() && (env.Profile.Source == profile.SourceFlag || env.Profile.Source == profile.SourceEnv)
	if _, serr := os.Stat(env.IdentityPath); named && os.IsNotExist(serr) && agentProfileUsers(env) == "" {
		return nil
	}

	return fmt.Errorf("%w. For a key that nothing uses yet: parley profile create <name> --auth keypair --directory <URL>, then parley --profile <name> enroll", err)
}

// absFile is path as an absolute, clean path; path itself when that fails.
func absFile(path string) string {
	if a, err := filepath.Abs(path); err == nil {
		return a
	}

	return path
}

func enrollTenantDefault(env plugin.Env) string {
	if env.Profile.Named() {
		return env.Tenant
	}

	return os.Getenv("STATEFS_TENANT")
}

func cmdIdentity(ctx context.Context, args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}

	env := plugin.EnvFromProcess()
	switch sub {
	case "list", "ls":
		fs := flag.NewFlagSet("identity list", flag.ContinueOnError)
		verify := fs.Bool("verify", false, "log each identity in and show its caps")
		if err := fs.Parse(args); err != nil {
			return err
		}

		if plugin.UsesOIDC(env) {
			fmt.Printf("profile %s signs in at an identity provider and holds no identity files\nsigned in: %s\n", env.Profile.Name, signInLine(env))
			return nil
		}

		// * marks the identity commands act as here: a pin's, when one
		// applies.
		acting, pinnedBy := plugin.ActingEnvBy(env)
		ids := plugin.Identities(acting.IdentityPath)
		if p := newPrinter(os.Stdout); p.Styled() {
			identityTable(ctx, p, env, ids, pinnedBy, *verify)
			return nil
		}

		if len(ids) == 0 {
			fmt.Println("no identities on this machine; enroll one with `parley enroll <url>`")
			return nil
		}

		for _, id := range ids {
			mark := " "
			if id.Current {
				mark = "*"
			}

			line := fmt.Sprintf("%s %-24s %-28s %s", mark, id.Name, id.Username, id.Directory)
			if *verify {
				cl := plugin.MyClaims(ctx, env.WithIdentity(id))
				if cl.Sub == "" {
					line += "  (login failed)"
				} else {
					line += "  caps " + strings.Join(cl.Caps, ",")
					if cl.IsAdmin {
						line += " admin"
					}
				}
			}

			fmt.Println(strings.TrimRight(line, " "))
		}

		if plugin.ProfileEnv(env.Profile, "STATEFS_KEY_FILE") != "" {
			fmt.Println("(* is STATEFS_KEY_FILE, which overrides the configured identity)")
		}

		if pinnedBy != "" {
			fmt.Printf("(* is chosen by %s; the profile's default is %s)\n", pinnedBy, plugin.IdentityName(env))
		}

		return nil
	case "use":
		var positional []string
		for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			positional, args = append(positional, args[0]), args[1:]
		}

		fs := flag.NewFlagSet("identity use", flag.ContinueOnError)
		tenant := fs.String("tenant", "", "acting tenant for this identity (default: none)")
		session := fs.Bool("session", false, "this session only (not the machine default)")
		sessionID := fs.String("session-id", "", "session id for --session (default: this session)")
		project := fs.Bool("project", false, "this working directory (.parley-identity); works in Claude, Grok, Codex, Antigravity, Cursor")
		if err := fs.Parse(args); err != nil {
			return err
		}

		if err := plugin.KeyOnly(env, "`parley identity use`"); err != nil {
			return err
		}

		if len(positional) != 1 {
			return errors.New("identity use needs one name or path (parley identity list)")
		}

		// An agent chooses for its own session only, as in `profile use`. A
		// script can still choose the rest.
		host := ownSession()
		if own := *session && !*project && host != "" && (*sessionID == "" || *sessionID == host); !own {
			if err := notForAgent("the identity of a project, another session or this machine"); err != nil {
				return err
			}
		}

		id, err := plugin.ResolveIdentity(positional[0])
		if err != nil {
			return err
		}

		if *session {
			sid := *sessionID
			if sid == "" {
				sid = host
			}

			if sid == "" {
				sid = plugin.SessionFromEnv()
			}
			if sid == "" {
				return errors.New("identity use --session: no session id (Claude, Grok, Codex, Cursor, or PARLEY_SESSION; or pass --session-id, or use --project)")
			}
			if err := plugin.PinSessionIdentity(env, sid, positional[0]); err != nil {
				return err
			}
			fmt.Printf("this session acts as %s (%s)\n", id.Username, id.Name)
			noteOtherSession(sid)
		}
		if *project {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			if err := plugin.PinProjectIdentity(cwd, positional[0]); err != nil {
				return err
			}
			fmt.Printf("this project acts as %s (%s)  (.parley-identity)\n", id.Username, id.Name)
		}
		if !*session && !*project {
			cfg, err := plugin.UseIdentity(id, *tenant)
			if err != nil {
				return fmt.Errorf("config: %w", err)
			}
			fmt.Printf("default identity for this machine: %s (%s)\ndirectory: %s\n", id.Username, id.Name, cfg.Directory)
			fmt.Println("new sessions and commands act as it unless they pin --session or --project")
			stillPinned(plugin.EnvFromProcess(), id)
		}
		if plugin.ProfileEnv(env.Profile, "STATEFS_KEY_FILE") != "" {
			fmt.Println("note: STATEFS_KEY_FILE is set in this shell and still overrides pins")
		}

		return nil
	case "remove", "rm", "delete":
		var positional []string
		for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			positional, args = append(positional, args[0]), args[1:]
		}
		fs := flag.NewFlagSet("identity remove", flag.ContinueOnError)
		force := fs.Bool("force", false, "with --yes, skip typing the identity name")
		yes := fs.Bool("yes", false, "with --force, skip typing the identity name")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if len(positional) != 1 {
			return errors.New("identity remove needs one name or path (parley identity list)")
		}
		id, err := plugin.ResolveIdentity(positional[0])
		if err != nil {
			return err
		}
		if used := plugin.KeyUse(env, id, ownSession(), mustGetwd()); used != "" {
			if err := notForAgent(used); err != nil {
				return err
			}
		}

		if err := plugin.ConfirmIdentityRemoval(id, *force, *yes, os.Stdin, os.Stderr); err != nil {
			return err
		}
		if err := plugin.RemoveIdentity(id); err != nil {
			return err
		}
		fmt.Printf("removed local identity %s (%s)\n", id.Username, id.Path)
		return nil
	default:
		return fmt.Errorf("identity: unknown subcommand %q (list, use, remove)", sub)
	}
}

// stillPinned says, after `identity use` changed the profile's default to
// id, when a pin here still makes this session and its commands act as
// another identity: the default is not what they will use.
func stillPinned(env plugin.Env, id plugin.LocalIdentity) {
	acting, by := plugin.ActingEnvBy(env)
	if by == "" || acting.IdentityPath == id.Path {
		return
	}

	fmt.Printf("note: %s still makes this session act as %s here\n", by, plugin.IdentityName(acting))
}

func cmdDaemon(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("daemon", flag.ContinueOnError)
	session := fs.String("session", "", "client session id")
	transcript := fs.String("transcript", "", "transcript jsonl path")
	cwd := fs.String("cwd", "", "session working directory")
	idle := fs.Duration("idle", 4*time.Hour, "exit after this long without session.end")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *session == "" {
		return errors.New("--session is required")
	}

	return plugin.RunDaemon(ctx, plugin.EnvFromProcess(), plugin.DaemonOptions{SessionID: *session, TranscriptPath: *transcript, CWD: *cwd, IdleTimeout: *idle})
}

func cmdReplay(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	from := fs.Int64("from", 0, "first position")
	asJSON := fs.Bool("json", false, "print rows as JSON lines")
	diff := fs.String("diff", "", "transcript to compare against")
	var positional []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}

		positional = append(positional, a)
	}

	if err := fs.Parse(args[len(positional):]); err != nil {
		return err
	}

	if len(positional) != 1 {
		return errors.New("replay needs one namespace id or display name")
	}

	return plugin.Replay(ctx, actingEnv(), positional[0], *from, *asJSON, *diff, os.Stdout)
}

func cmdCleanup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("cleanup-conformance", flag.ContinueOnError)
	env := actingEnv()
	directory := fs.String("directory", env.Directory, "directory base URL")
	dry := fs.Bool("dry-run", false, "list only")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return plugin.CleanupConformance(ctx, env, strings.TrimRight(*directory, "/"), *dry, os.Stdout)
}

func cmdFind(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	limit := fs.Int("limit", 100, "max results")
	heads := fs.Bool("heads", false, "also read each conversation's head (slower: a member read per row)")
	var pairs []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}

		pairs = append(pairs, a)
	}

	if err := fs.Parse(args[len(pairs):]); err != nil {
		return err
	}

	return plugin.Find(ctx, actingEnv(), pairs, *limit, *heads, os.Stdout)
}

func cmdSessions(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "max sessions")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return plugin.Sessions(ctx, actingEnv(), plugin.ClaudeDir(), *limit, os.Stdout)
}

func cmdConversation(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("conversation needs a subcommand: create | list | join | leave | subscriptions | post | read | grant")
	}

	sub, rest := args[0], args[1:]
	var positional []string
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			break
		}

		positional = append(positional, a)
	}

	flags := rest[len(positional):]
	name := ""
	if len(positional) > 0 {
		name = positional[0]
	}

	fs := flag.NewFlagSet("conversation "+sub, flag.ContinueOnError)
	description := fs.String("description", "", "one line")
	tags := fs.String("tags", "", "comma-separated")
	tag := fs.String("tag", "", "filter by one tag")
	q := fs.String("q", "", "substring of name or description")
	mode := fs.String("mode", "full", "full | digest")
	pick := fs.String("pick", "all", "digest pick: all | first | <persona>")
	text := fs.String("text", "", "post body")
	textFile := fs.String("text-file", "", "read the post body from a file (or - for stdin); use this for multi-line markdown, which the shell cannot quote safely")
	kind := fs.String("kind", "comment", "exchange: question | answer | comment | report | status | artifact; a question to a person: ask_approval | ask_merge | ask_release | ask_delete; work: request | claim | move | close; objectives: objective | assessment")
	outcome := fs.String("outcome", "", "close: resolved | handed_over | dropped")
	subject := fs.String("subject", "", "claim with no --reply-to: what you are working on (a path, branch or PR); a second claim on it is told who holds it")
	goal := fs.String("goal", "", "objective: the goal")
	doneWhen := fs.String("done-when", "", "objective: done when")
	owner := fs.String("owner", "", "objective: who owns it")
	state := fs.String("state", "", "objective: active | retired")
	amends := fs.String("amends", "", "objective: event id this amends")
	objective := fs.String("objective", "", "assessment, or a request/claim linking to one: objective event id")
	claim := fs.String("claim", "", "assessment: the claim")
	evidence := fs.String("evidence", "", "assessment, a move, or a close with --for: the evidence")
	forHolder := fs.String("for", "", "close: the holder whose claim a channel owner or tenant admin closes for them (needs --evidence)")
	shippedIn := fs.String("shipped-in", "", "close with outcome resolved: the merge, release or deploy it shipped in (a URL, sha or tag)")
	decide := fs.String("decide", "", "request or question: who must decide it, an identity or a handle as --to takes (ana@example.com, reviewer)")
	partOf := fs.String("part-of", "", "objective: the event id of the objective it belongs to")
	var labels stringList
	fs.Var(&labels, "label", "request or objective: a key=value label, such as project=studio; repeatable")
	project := fs.String("project", "", "optional. The channel you post in is the board; this was the project id")
	stage := fs.String("stage", "", "request or claim: the key of the board stage it starts at (e.g. build); move: the key it moves to")
	mark := fs.String("mark", "", "assessment: verified | reported | attested")
	evidenceKind := fs.String("evidence-kind", "", "assessment: measured | read at file:line | reported")
	notChecked := fs.String("not-checked", "", "assessment: what was not checked")
	whoSaid := fs.String("who-said", "", "assessment: who said it")
	whoMay := fs.String("who-may", "", "assessment: who may act")
	judge := fs.String("judge", "", "assessment: who judged")
	refusedWho := fs.String("refused-who", "", "assessment: who was refused, optional")
	refusedBy := fs.String("refused-by", "", "assessment: who refused, optional")
	to := fs.String("to", "", "identity, or everyone for every subscriber")
	replyTo := fs.String("reply-to", "", "event id this answers")
	from := fs.Int64("from", -1, "first position (default: the subscription cursor)")
	peek := fs.Bool("peek", false, "do not advance the cursor")
	wait := fs.Duration("wait", 0, "block up to this long for at least one new row, e.g. 90s (poll every 2 s)")
	waitSecs := fs.Int("wait-seconds", 0, "same as --wait, in seconds")
	user := fs.String("user", "", "member username to grant")
	access := fs.String("access", "read", "read | write | read,write")
	as := fs.String("as", "", "join: the handle to speak under in this conversation (distinguishes sessions that share one identity)")
	action := fs.String("action", "", "ask_merge: repo=owner/name,pr=N,head=<full commit id>; ask_release: repo=owner/name,tag=T,head=<full commit id>; ask_delete: target=<text>[,repo=owner/name]")
	identity := fs.String("identity", "", "identity file to act as, or a name under ~/.statefs/identities (default: the session or project pin, else the configured identity)")
	if err := fs.Parse(flags); err != nil {
		return err
	}

	// Every subcommand acts as --identity when given, else as the pinned
	// identity, else as the profile's own (acting.go).
	env, err := actingEnvAs(*identity)
	if err != nil {
		return err
	}

	split := func(s string) []string {
		if s == "" {
			return nil
		}

		return strings.Split(s, ",")
	}
	switch sub {
	case "create":
		if name == "" {
			return errors.New("create needs a name")
		}

		return plugin.CreateShared(ctx, env, name, *description, split(*tags), os.Stdout)
	case "list":
		return showChannels(ctx, env, *tag, *q, os.Stdout)
	case "join":
		if err := plugin.Join(ctx, env, name, *mode, *pick, *as, os.Stdout); err != nil {
			return err
		}

		pinGatewayQuiet(ctx, env)
		return nil
	case "leave":
		return plugin.Leave(env, name, os.Stdout)
	case "subscriptions":
		return showFollowing(ctx, env, os.Stdout)
	case "post":
		k := strings.TrimPrefix(*kind, "post.")
		body, err := postBody(*text, *textFile)
		if err != nil && k != "objective" && k != "assessment" {
			return err
		}
		if err != nil {
			body = ""
		}

		env.Reindex = stderrReindex()
		return plugin.Post(ctx, env, name, *kind, body, *to, *replyTo, split(*tags), os.Stdout,
			plugin.WithOutcome(*outcome), plugin.WithSubject(*subject), plugin.WithStage(*stage, *project), plugin.WithInitiative(*shippedIn, *decide, *partOf, labels),
			plugin.WithLodestar(*goal, *doneWhen, *owner, *state, *amends, *objective, *claim, *evidence, *mark, *evidenceKind, *notChecked, *whoSaid, *whoMay, *judge),
			plugin.WithRefused(*refusedWho, *refusedBy), plugin.WithAction(*action), plugin.WithFor(*forHolder))
	case "read":
		if *wait == 0 && *waitSecs > 0 {
			*wait = time.Duration(*waitSecs) * time.Second
		}

		return plugin.Read(ctx, env, name, *from, *peek, *wait, os.Stdout)
	case "grant":
		if *user == "" {
			return errors.New("grant needs --user")
		}

		return plugin.GrantAccess(ctx, env, name, *user, *access, os.Stdout)
	}

	return fmt.Errorf("unknown conversation subcommand %q", sub)
}

func cmdArm(args []string) error {
	// The pinned identity: arm joins the channels granted to the identity
	// this session acts as, as the session start's hook does.
	env := actingEnv()
	for _, a := range args {
		if a != "--status" {
			return fmt.Errorf("parley arm: unknown argument %q", a)
		}
	}

	if len(args) > 0 {
		state, waiting, elsewhere, err := plugin.ArmStatus(env)
		if err != nil {
			return err
		}

		wait := "no"
		switch {
		case elsewhere != nil:
			wait = "elsewhere"
		case waiting:
			wait = "yes"
		}

		hook := "no"
		if plugin.RewakeShell(env) {
			hook = "yes"
		}

		fmt.Printf("%s\nwaiting %s\nhook %s\n", state, wait, hook)
		if elsewhere != nil {
			fmt.Printf("the wait serves another agent process on this session, %s: a post wakes it, not this one. Close one of the two, or run `parley wait --take-over` here\n", elsewhere)
		}

		return nil
	}

	if err := plugin.Arm(env); err != nil {
		return err
	}

	_ = plugin.InstallHostSkills()
	fmt.Fprintln(os.Stdout, "armed")
	jctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	plugin.JoinGranted(jctx, env, os.Stdout)
	cancel()
	pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
	pinGatewayQuiet(pctx, env)
	pcancel()
	if plugin.RewakeShell(env) {
		fmt.Fprintln(os.Stdout, rewakeArmedLine)
		return nil
	}

	if plugin.AgentHost() == "kas" {
		fmt.Fprintln(os.Stdout, plugin.WaitAdviceFor(false))
		return nil
	}

	fmt.Fprintln(os.Stdout, armedLine(plugin.OnClaude()))
	return nil
}

// rewakeArmedLine is what `parley arm` says in a Claude Code session whose
// host runs parley's rewake hook: there is nothing to start.
const rewakeArmedLine = "parley's hook listens for this session: end your turn, and a post wakes you. Do not start `parley wait`."

// armedLine is what `parley arm` tells the agent to start. Claude Code
// stops a background task at 2 hours, so a Claude wait ends before that.
func armedLine(claude bool) string {
	if claude {
		return "run `parley wait -timeout " + plugin.ClaudeWaitTimeout + "` in the background with Bash timeout " + plugin.ClaudeBashTimeout + "; its exit is the wake, and it ends before Claude Code's 2 hour cap so you can re-arm it"
	}
	return "run `parley wait -timeout 0` in the background; its exit is the wake"
}

func cmdDisarm() error {
	env := plugin.EnvFromProcess()
	if err := plugin.Disarm(env); err != nil {
		return err
	}

	fmt.Fprintln(os.Stdout, "disarmed")
	return nil
}

// cmdWait: parley wait [name...] [--timeout 60m]. Meant to run as a
// background task, whose exit is what wakes an idle agent.
func cmdWait(ctx context.Context, args []string) error {
	var names []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		names, args = append(names, args[0]), args[1:]
	}

	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	timeout := fs.Duration("timeout", plugin.WaitLifetime, "exit after this long asking to be re-armed (0: until a post or a failure)")
	onUnreach := fs.String("on-unreachable", "wait", "when the directory cannot be reached: wait (ride out DNS/dial) or exit")
	takeOver := fs.Bool("take-over", false, "replace this session's wait even when it serves another live agent process")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch *onUnreach {
	case "wait":
		plugin.WaitExitOnUnreachable = false
	case "exit":
		plugin.WaitExitOnUnreachable = true
	default:
		return fmt.Errorf("parley wait: --on-unreachable must be wait or exit")
	}

	plugin.WaitTakeOver = *takeOver
	names = append(names, fs.Args()...)
	// The session's pinned identity (identity use --session/--project,
	// PARLEY_IDENTITY): the wait records it, and whichever process polls
	// reads for this session as it.
	return plugin.Wait(ctx, actingEnv(), names, *timeout, os.Stdout)
}

// cmdWork: parley work [name...] [--all].
func cmdWork(ctx context.Context, args []string) error {
	var names []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		names, args = append(names, args[0]), args[1:]
	}

	fs := flag.NewFlagSet("work", flag.ContinueOnError)
	all := fs.Bool("all", false, "include closed work")
	stage := fs.String("stage", "", "only work at this stage key")
	objective := fs.String("objective", "", "only work pointing at this objective's event id; none: work pointing at no objective")
	label := fs.String("label", "", "only work carrying this key=value label, such as project=studio")
	if err := fs.Parse(args); err != nil {
		return err
	}

	env := actingEnv()
	env.Reindex = stderrReindex()
	return plugin.ListWork(ctx, env, append(names, fs.Args()...), plugin.WorkFilter{All: *all, Stage: *stage, Objective: *objective, Label: *label}, os.Stdout)
}

// stderrReindex says on stderr when a command rebuilds a channel's work
// from its posts (plugin/reindex.go). Never stdout: scripts parse it. On a
// terminal a post counter updates in place; off one, only the start and
// done lines are written.
func stderrReindex() plugin.ReindexReporter {
	return plugin.ReindexPrinter(os.Stderr, term.IsTerminal(os.Stderr.Fd()))
}

func cmdTUI() error {
	return tui.Run(tuiParts())
}

// tuiParts is what the TUI starts with.
func tuiParts() (plugin.Env, tui.Account, tui.Setup) {
	return tuiEnv(), tuiAccount(plugin.EnvFromProcess), tuiSetup()
}

// tuiEnv is actingEnv, and from then on this process stays with the profile
// it found, as if --profile named it. The TUI can change the machine's
// default and a project's pin; without this, what it does next (a sign-out,
// a post) would act as the new profile while the screens show the old one.
// With no profile yet, the first one chosen is the one it stays with.
func tuiEnv() plugin.Env {
	env := actingEnv()
	if tui.HasProfile(env) {
		plugin.SetProfileFlag(env.Profile.Label())
	}

	return env
}

// errConsoleGone answers `parley console`, which served a local browser
// viewer; `parley tui` took its place.
var errConsoleGone = errors.New("parley console was removed: run `parley tui` in this terminal")

func cmdInstallPath(args []string) error {
	fs := flag.NewFlagSet("install-path", flag.ContinueOnError)
	dir := fs.String("dir", "", "target directory (default: the first user-writable directory on PATH)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	env := plugin.EnvFromProcess()
	link, err := plugin.InstallPath(env, *dir)
	if err != nil {
		if errors.Is(err, plugin.ErrNoPathDir) {
			fmt.Println("no directory on your PATH is writable by you; candidates would be ~/.local/bin or ~/bin once added to PATH,")
			fmt.Println("or add the product's own directory:  export PATH=\"$HOME/.statefs-ai/bin:$PATH\"")
		}

		return err
	}

	fmt.Printf("linked %s -> %s\n", link, env.Self)
	if p, ok := plugin.OnPath(); !ok || p != link {
		fmt.Println("note: open a new shell (or rehash) for the command to resolve")
	}

	return nil
}

func cmdDescribe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("describe", flag.ContinueOnError)
	title := fs.String("title", "", "short title")
	description := fs.String("description", "", "one line")
	tags := fs.String("tags", "", "comma-separated")
	var positional []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}

		positional = append(positional, a)
	}

	if err := fs.Parse(args[len(positional):]); err != nil {
		return err
	}

	target := ""
	if len(positional) > 0 {
		target = positional[0]
	}

	var tg []string
	if *tags != "" {
		tg = strings.Split(*tags, ",")
	}

	// The conversation recording now is written by the transcript daemon,
	// which acts as the profile's own identity, not a pin: describing it
	// acts as that identity too. A named conversation follows the pins.
	env := actingEnv()
	if target == "" {
		env = plugin.EnvFromProcess()
	}

	return plugin.Describe(ctx, env, target, *title, *description, tg, os.Stdout)
}

// cmdClassify backfills the namespace class on everything this identity
// owns (pkg/plugin/classify.go).
func cmdClassify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("classify", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "show what would change and change nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return errors.New("classify takes no arguments; it acts on every namespace this identity owns")
	}

	return plugin.Classify(ctx, actingEnv(), *dryRun, os.Stdout)
}

func cmdDelete(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("delete", flag.ContinueOnError)
	identity := fs.String("identity", "", "identity file that owns the conversation, or a name under ~/.statefs/identities (default: the session or project pin, else the configured identity)")
	var positional []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			break
		}

		positional = append(positional, a)
	}

	if err := fs.Parse(args[len(positional):]); err != nil {
		return err
	}

	if len(positional) != 1 {
		return errors.New("delete needs one conversation name or id")
	}

	env, err := actingEnvAs(*identity)
	if err != nil {
		return err
	}

	return plugin.DeleteConversation(ctx, env, positional[0], os.Stdout)
}

// cmdConfig shows where parley is enrolled, and where each value comes
// from; --directory and --statefs-ai set them in the per-user config
// ("" clears the override).
// The environment (STATEFS_DIRECTORY, STATEFS_AI_APP) still wins. --gate
// adds a delivery gate and --no-gates clears them: none is the default.
func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	dir := fs.String("directory", "", "directory URL (\"\" clears the override)")
	ai := fs.String("statefs-ai", "", "statefs.ai API URL, which turns statefs.ai on (\"\" turns it off)")
	var gates stringList
	fs.Var(&gates, "gate", "add a delivery gate: NAME=COMMAND (the post as JSON on stdin, {\"verdict\":...} on stdout); repeatable")
	noGates := fs.Bool("no-gates", false, "remove every delivery gate")
	gateTimeout := fs.Int("gate-timeout-ms", 0, "how long one gate may take for one post (default 10000); applies to every gate")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg := plugin.LoadConfig()
	set, moved := false, ""
	fs.Visit(func(f *flag.Flag) {
		set = true
		what := "the delivery gates of this machine or profile" // they judge the posts of each session
		switch f.Name {
		case "directory":
			cfg.Directory, what = strings.TrimRight(*dir, "/"), "the directory of this machine or profile"
		case "statefs-ai":
			cfg.StatefsAI, what = strings.TrimRight(*ai, "/"), "the statefs.ai address of this machine or profile"
		}

		if moved == "" {
			moved = what
		}
	})

	// Nothing is saved yet, so a gate on the same line is not saved either.
	if moved != "" {
		if err := notForAgent(moved); err != nil {
			return err
		}
	}

	// Clearing comes first whatever the order on the command line, so
	// `--no-gates --gate x=y` means what it looks like: replace them.
	if *noGates {
		cfg.Gates = nil
	}

	if *gateTimeout > 0 {
		for i := range cfg.Gates {
			cfg.Gates[i].TimeoutMs = *gateTimeout
		}
	}

	for _, g := range gates {
		name, command, ok := strings.Cut(g, "=")
		name, command = strings.TrimSpace(name), strings.TrimSpace(command)
		if !ok || name == "" || command == "" {
			return errors.New("a gate is NAME=COMMAND, for example: --gate 'intent=claude -p --model haiku \"...\"'")
		}

		cfg.Gates = append(cfg.Gates, plugin.Gate{Name: name, Command: command, TimeoutMs: *gateTimeout})
	}

	if set {
		if err := plugin.SaveConfig(cfg); err != nil {
			return err
		}
	}

	env := plugin.EnvFromProcess()
	printProfileLines(os.Stdout, env)
	fmt.Printf("config:     %s\n", plugin.ConfigPath())
	fmt.Printf("directory:  %s  (%s)\n", env.Directory, source(env, "STATEFS_DIRECTORY", cfg.Directory))
	if plugin.UsesOIDC(env) {
		fmt.Printf("auth:       oidc  (from profile %s)\n", env.Profile.Name)
		fmt.Printf("signed in:  %s\n", signInLine(env))
	} else {
		fmt.Printf("identity:   %s  (%s)\n", env.IdentityPath, source(env, "STATEFS_KEY_FILE", cfg.Identity))
	}
	fmt.Printf("tenant:     %s  (%s)\n", orNone(env.Tenant), source(env, "STATEFS_TENANT", cfg.Tenant))
	fmt.Printf("data dir:   %s  (%s)\n", env.DataDir, source(env, "STATEFS_AI_DATA", ""))
	fmt.Printf("statefs.ai: %s  (%s)\n", plugin.OffIfEmpty(env.StatefsAI), source(env, "STATEFS_AI_APP", cfg.StatefsAI))
	switch len(cfg.Gates) {
	case 0:
		fmt.Println("gates:      none (every post is judged by the free rules only)")
	default:
		for _, g := range cfg.Gates {
			fmt.Printf("gate:       %s: %s\n", g.Name, g.Command)
		}
	}

	if set {
		fmt.Println("running sessions keep the old values until they restart")
	}

	return nil
}

// stringList collects a flag given more than once.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// source says where a setting came from: the environment, the config (a
// named profile's profile.json), or the built-in default. An environment
// variable a named profile ignores is not a source.
func source(env plugin.Env, envVar, configured string) string {
	from := "config"
	if env.Profile.Named() {
		from = "profile " + env.Profile.Name
	}

	switch {
	case plugin.ProfileEnv(env.Profile, envVar) != "":
		return "from " + envVar
	case configured != "":
		return "from " + from
	case env.Profile.Named():
		return "profile default"
	}

	return "default"
}

// printProfileLines is the profile part of `status` and `config`: which
// profile, why, its fence, and what it ignored.
func printProfileLines(w io.Writer, env plugin.Env) {
	p := env.Profile
	fmt.Fprintf(w, "profile:    %s  (%s)\n", p.Label(), sourceOf(p))
	if env.Refused != nil {
		fmt.Fprintf(w, "refused:    %v (nothing is sent)\n", env.Refused)
	}

	if !p.Named() {
		return
	}

	fmt.Fprintf(w, "network:    %s\n", p.Policy())
	if ignored := plugin.IgnoredEnv(p); len(ignored) > 0 {
		fmt.Fprintf(w, "ignored:    %s from the environment\n", strings.Join(ignored, ", "))
	}
}

// cmdStatusLine prints one line for a CLI status line: who this session is,
// its handle and its identity. Claude, Cursor, Grok, and Antigravity each
// run it and pass the session id on stdin. `--channels` prints the
// per-conversation counts it used to. Local files only, so it is cheap
// enough to be redrawn constantly.
func cmdStatusLine(args []string) error {
	env := plugin.EnvFromProcess()

	// Claude Code names the session on stdin, not in the environment: a
	// derived session is this statusline process's own, not Claude's.
	if plugin.HostSessionFromEnv() == "" {
		if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
			env = plugin.ForSession(env, plugin.SessionFromStatusInput(os.Stdin, 300*time.Millisecond))
		}
	}

	// Where parley is off (pkg/scope) the status line is empty: a session
	// parley does not record has nothing of parley's to show.
	cwd, _ := os.Getwd()
	if !plugin.ScopeAt(env.Session, cwd).On {
		return nil
	}

	for _, a := range args {
		switch a {
		case "--channels":
			return plugin.StatusLineChannels(env, os.Stdout)
		default:
			return fmt.Errorf("statusline: unknown argument %q (the only flag is --channels)", a)
		}
	}

	// The identity the line names is the one this session posts as: its
	// pins, read for the session the line is drawn for (local files only).
	return plugin.StatusLineWho(env.ResolveActing(env.Session, cwd), os.Stdout)
}

// statusFacts is the `key: value` lines status begins with.
func statusFacts(ctx context.Context, env plugin.Env, w io.Writer) {
	acting, pinnedBy := plugin.ActingEnvBy(env)
	printProfileLines(w, env)
	fmt.Fprintf(w, "parley:     %s\n", scopeStatusLine(env.Session, mustGetwd()))
	fmt.Fprintf(w, "config:     %s\n", plugin.ConfigPath())
	fmt.Fprintf(w, "directory:  %s\n", orNone(acting.Directory))
	fmt.Fprintf(w, "statefs.ai: %s\n", plugin.OffIfEmpty(env.StatefsAI))
	statusIdentity(ctx, acting, w)
	switch {
	case pinnedBy == plugin.PinnedBySessionOrg:
		fmt.Fprintf(w, "pinned:     %s, %s (the profile's own is %s)\n", pinnedBy, acting.Tenant, orNone(env.Tenant))
	case pinnedBy != "":
		fmt.Fprintf(w, "pinned:     %s (the profile's own identity is %s)\n", pinnedBy, env.IdentityPath)
	}

	fmt.Fprintf(w, "data dir:   %s\n", env.DataDir)
	fmt.Fprintf(w, "thinking:   %v\n", env.Thinking)
	fmt.Fprintf(w, "session:    %s\n", plugin.SessionLine(env))
	statusUpgrade(ctx, env, w)
}

func cmdStatus(ctx context.Context) error {
	env := plugin.EnvFromProcess()
	if p := newPrinter(os.Stdout); p.Styled() {
		var facts bytes.Buffer
		statusFacts(ctx, env, &facts)
		statusStyled(p, env, facts.String())
		return nil
	}

	statusFacts(ctx, env, os.Stdout)
	live := recordingNow(env)
	if waits := plugin.WaitReports(env); len(waits) > 0 {
		fmt.Println("background waits (parley wait), newest first:")
		shown := 0
		for _, w := range waits {
			if shown >= 5 {
				break
			}

			state := "not running"
			if w.Running {
				state = "running"
			}

			last := "never reached the directory"
			if w.State.UnreachableSinceMs > 0 {
				last = "armed but offline, unreachable " + time.Since(time.UnixMilli(w.State.UnreachableSinceMs)).Round(time.Second).String()
			} else if w.State.LastOkMs > 0 {
				last = "last ok " + time.Since(time.UnixMilli(w.State.LastOkMs)).Round(time.Second).String() + " ago"
			}

			if w.Poller {
				fmt.Printf("  identity %s  %s, %s", w.Session, state, last)
				if len(w.State.Reconnecting) > 0 {
					fmt.Printf(", reconnecting %s", strings.Join(w.State.Reconnecting, ", "))
				}
				if len(w.Attached) > 0 {
					names := make([]string, len(w.Attached))
					for i, sid := range w.Attached {
						names[i] = plugin.WaitSeatName(env, sid)
					}
					fmt.Printf(", sessions %s", strings.Join(names, ", "))
				}

				fmt.Println()
				shown++
				continue
			}

			fmt.Printf("  session %s  %s, %s", plugin.WaitSeatName(env, w.Session), state, last)
			for name, pos := range w.State.Positions {
				fmt.Printf(", %s at %d", name, pos)
			}

			for name, why := range w.State.Unreadable {
				fmt.Printf("\n    cannot read %s: %s", name, why)
			}

			if w.State.LastError != "" && len(w.State.Unreadable) == 0 {
				fmt.Printf("\n    last error: %s", w.State.LastError)
			}

			fmt.Println()
			shown++
		}
	}

	all := plugin.NamesByTime(env)
	fmt.Printf("conversations recorded from this machine: %d (most recently active first, last 10; `parley find agent=<me> --heads` for all)\n", len(all))
	for i, n := range all {
		if i >= 10 {
			break
		}

		mark := ""
		if tag := n.Name[strings.LastIndex(n.Name, "#")+1:]; live[tag] {
			mark = "  <- recording now"
		}

		fmt.Printf("  %s  %-58s %s%s\n", n.At.Local().Format("Jan 02 15:04"), n.Name, n.ID, mark)
	}

	return nil
}

// statusIdentity is status's identity lines: the key file and whether it
// exchanges, or for an oidc profile the sign-in and whether it exchanges.
func statusIdentity(ctx context.Context, env plugin.Env, w io.Writer) {
	if plugin.UsesOIDC(env) {
		fmt.Fprintf(w, "auth:       oidc\nsigned in:  %s\n", signInLine(env))
		if cl, err := plugin.LearnSeat(ctx, env); err == nil {
			fmt.Fprintf(w, "enrolled:   %s (token exchange ok)\n", cl.Sub)
		} else {
			fmt.Fprintf(w, "enrolled:   unverified (exchange failed: %v)\n", err)
		}
		return
	}

	fmt.Fprintf(w, "identity:   %s\n", env.IdentityPath)
	if err := plugin.IdentityFits(env); err != nil {
		fmt.Fprintf(w, "enrolled:   refused (%v)\n", err)
		return
	}

	st, err := enroll.VerifyWith(ctx, env.HTTPClient(30*time.Second), env.Directory, env.IdentityPath, env.Tenant)
	if err != nil {
		fmt.Fprintf(w, "enrolled:   unverified (verification failed: %v)\n", err)
		return
	}

	fmt.Fprintf(w, "enrolled:   %s (token exchange ok)\n", st.Username)
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}

	return s
}

func cmdFakeDir(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("fakedir", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8477", "address to serve on")
	username := fs.String("username", "laptop-agent", "identity to mint an enrollment URL for")
	if err := fs.Parse(args); err != nil {
		return err
	}

	dir := enroll.NewFakeDirectory()
	dir.Server.Close() // re-bind on the requested address
	srv := &http.Server{Addr: *listen, Handler: dir.Server.Config.Handler, ReadHeaderTimeout: 5 * time.Second}
	dir.Server.URL = "http://" + *listen
	go func() { <-ctx.Done(); _ = srv.Close() }()
	fmt.Printf("fake directory on http://%s\nenroll url: %s\n", *listen, enroll.Request{Directory: "http://" + *listen, Token: dir.MintToken(*username, time.Hour)}.String())
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// splitCaps turns the --caps flag into a list; empty means "what the token grants".
func splitCaps(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}

	return strings.Split(s, ",")
}

// postBody resolves the post text: --text, or --text-file (- is stdin).
// A file spares the caller shell quoting, which a Bash tool refuses for
// multi-line markdown (a newline before a # can hide arguments).
func postBody(text, file string) (string, error) {
	if file == "" {
		if text == "" {
			return "", errors.New("post needs --text or --text-file (- for stdin)")
		}

		return text, nil
	}

	if text != "" {
		return "", errors.New("post takes --text or --text-file, not both")
	}

	var (
		b   []byte
		err error
	)
	if file == "-" {
		b, err = io.ReadAll(os.Stdin)
	} else {
		b, err = os.ReadFile(file)
	}

	if err != nil {
		return "", fmt.Errorf("post: read body: %w", err)
	}

	if len(b) == 0 {
		return "", errors.New("post: the body is empty")
	}

	return string(b), nil
}

// errMCPGone answers `parley mcp`, which served the conversation commands
// as MCP tools until every host moved to the parley skill (2026-12-04). A
// host config an older setup wrote still starts it; the message, in that
// host's MCP log, says how to drop the entry.
var errMCPGone = errors.New("parley mcp was removed: agents use the parley CLI through the parley skill. Run `parley setup` to drop this MCP server entry from the host's config")

// cmdLabels lists the scope labels in use, the vocabulary a search filters on.
func cmdLabels(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("labels", flag.ContinueOnError)
	limit := fs.Int("limit", 500, "how many conversations to aggregate over")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return plugin.Labels(ctx, actingEnv(), *limit, os.Stdout)
}

// anyVersion is a directory's floor as parley reads it: a floor that is
// not a version is no floor, as at the server, and is not printed.
func anyVersion(v string) string {
	if !clientver.Valid(v) {
		return "any version"
	}

	return strings.TrimSpace(v)
}

// cmdVersion prints the build version and, from the directory, the statefs
// release and the version floors both ways; --check asks GitHub for the
// newest release now and says whether this one is behind. Only "parley X"
// goes to stdout: the plugin wrapper reads the installed version with
// `parley version 2>/dev/null | awk '{print $2}'`, and a second stdout line
// made it rebuild on every call (and older plugin roots downgrade the binary).
//
// That same wrapper runs `parley version` from inside hooks, so without
// --check this command never waits on the network: the upgrade notice comes
// from the cache, and a stale cache is refreshed by a detached process.
func cmdVersion(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	check := fs.Bool("check", false, "ask for the newest release and compare")
	if err := fs.Parse(args); err != nil {
		return err
	}

	env := plugin.EnvFromProcess()
	cur := strings.TrimSpace(version)
	fmt.Printf("parley %s\n", cur)
	if s, ok := plugin.CheckServer(ctx, env, *check); ok {
		switch {
		case s.Missing:
			fmt.Fprintln(os.Stderr, "statefs: version not published (a server older than the version route)")
		default:
			fmt.Fprintf(os.Stderr, "statefs %s (parley needs %s or newer; this statefs accepts parley %s or newer)\n",
				clientver.Clean(strings.TrimPrefix(s.Version, "v"), 40), plugin.MinServer, anyVersion(s.MinClients[plugin.ClientName]))
		}
		for _, n := range plugin.FloorNotices(s, cur) {
			fmt.Fprintln(os.Stderr, n)
		}
	}

	if !*check {
		if n := plugin.UpdateNotice(env, cur); n != "" {
			fmt.Fprintln(os.Stderr, n)
		}

		// A wrapper probe asks for the version and nothing else.
		if os.Getenv("PARLEY_WRAPPER_PROBE") == "" {
			plugin.RefreshUpgradeInBackground(env)
		}

		return nil
	}

	latest, err := plugin.CheckLatest(ctx, env, true)
	if err != nil {
		return err
	}

	switch {
	case latest == "":
		fmt.Fprintln(os.Stderr, "could not reach the release list (offline, rate-limited, a network fence, or the repository is private and `gh` is not signed in)")
	case plugin.UpgradeAvailable(cur, latest):
		fmt.Fprintf(os.Stderr, "update available: %s. To upgrade, %s.\n", latest, plugin.UpgradeStep(plugin.InstallOf(env), latest))
	default:
		fmt.Fprintln(os.Stderr, "up to date")
	}

	return nil
}

// cmdUpgradeCheck is the detached refresh the SessionStart hook and `parley
// version` start (`parley upgrade-check`); it is not meant to be run by hand.
// It asks once, under a short timeout, writes the cache, and prints
// nothing: a failure is simply no answer (pkg/plugin/update.go).
func cmdUpgradeCheck(ctx context.Context) error {
	env := plugin.EnvFromProcess()
	if !plugin.UpgradeCheckOn(env) {
		return nil
	}

	plugin.FetchUpgrade(ctx, env)
	return nil
}

// cmdPresence is the detached ping a hook starts (`parley presence --session
// S --state X`); it is not meant to be run by hand. Display only: a failure
// is logged by backing the session's hooks off, never shown.
func cmdPresence(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("presence", flag.ExitOnError)
	session := fs.String("session", "", "session id")
	state := fs.String("state", "", "presence state")
	cwd := fs.String("cwd", "", "the session's working directory, for its acting identity")
	_ = fs.Parse(args)
	if *session == "" || *state == "" {
		return nil
	}
	env := plugin.EnvFromProcess().ResolveActing(*session, *cwd)
	env.Session = *session
	_ = plugin.PresencePing(ctx, env, *state)
	return nil
}

// reenrolled is the config after an enrollment: who this machine is
// changes, and everything it has chosen is carried. It starts from the
// current config rather than listing the fields to keep, because a
// listed carry dropped each new field until someone noticed (gates, then
// features, then features_off).
func reenrolled(cur plugin.Config, directory, identity, tenant, statefsAI string) plugin.Config {
	next := cur
	next.Directory, next.Identity, next.Tenant, next.StatefsAI = directory, identity, tenant, statefsAI
	return next
}

// statusUpgrade is `parley status`'s release line. A person ran the
// command, so a stale cache is refreshed inline under a short timeout; a
// failure says nothing.
func statusUpgrade(ctx context.Context, env plugin.Env, w io.Writer) {
	// Too old for the directory says the one thing to do; status itself
	// still reports, and exits 0.
	if stop := plugin.FloorStop(env); stop != nil {
		fmt.Fprintf(w, "upgrade:    %s: run `%s`\n", stop.Error(), clientver.UpgradeCommand)
		return
	}

	plugin.RefreshUpgrade(ctx, env)
	cur := strings.TrimSpace(version)
	if n := plugin.UpdateNotice(env, cur); n != "" {
		fmt.Fprintf(w, "upgrade:    %s\n", n)
	}
}
