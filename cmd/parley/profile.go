package main

// profile.go is `parley profile` and the global --profile flag.
//
// A profile is one installation (pkg/profile): its directory, its
// identities, its data, its network fence, and whether statefs.ai is
// involved at all. `parley profile create` is meant to be scriptable, so a
// test harness can make a profile for a local cluster in one line:
//
//	parley profile create local-kind --directory http://127.0.0.1:30080 --tenant demo --network loopback
//	parley --profile local-kind enroll '<enrollment url>' --passphrase-file pass.txt
//	PARLEY_PROFILE=local-kind parley post test --text hi

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// valueFlags are the flags, across every parley command, that take a value
// in the next argument. "--profile" right after one of them is that
// flag's value (`post c --text --profile`), not the global flag. --session
// and --project are left out: they are switches in `identity use` and
// `profile use`.
var valueFlags = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`access agent allow-host amends as auth caps claim client-id cwd decide description diff dir directory
		done-when edition evidence-kind evidence gate-timeout-ms gate goal identity idle judge kind label limit
		flow issuer listen mark mode name network not-checked objective on-unreachable out outcome owner part-of
		passphrase-file pick q redirect-port refused-by refused-who reply-to scopes session-id shipped-in stage state statefs-ai
		subject tag tags tenant text-file text timeout title to transcript user username wait-seconds wait
		who-may who-said from event org slug email uses channels kinds for channel needs action hook model allow context`) {
		valueFlags[f] = true
	}
}

// takesValue reports whether a is a value flag waiting for its value.
func takesValue(a string) bool {
	if !strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
		return false
	}

	return valueFlags[strings.TrimLeft(a, "-")]
}

// takeProfileFlag removes --profile NAME and --profile=NAME from args,
// wherever they sit before a "--", and answers the name. A "--profile"
// that is another flag's value is left alone, whatever the command.
//
// One residual is by design: in `post c --text --to --profile dev`, "--to"
// is read as a value flag waiting for its value, so "--profile" is --to's
// value and "dev" is left for the command. Put --profile first
// (`parley --profile dev post ...`) when a text begins with a dash.
func takeProfileFlag(args []string) (rest []string, name string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(rest, args[i:]...), name, nil
		}

		isFlag := a == "--profile" || a == "-profile"
		value, hasValue := strings.CutPrefix(a, "--profile=")
		if !hasValue {
			value, hasValue = strings.CutPrefix(a, "-profile=")
		}

		if (!isFlag && !hasValue) || (i > 0 && takesValue(args[i-1]) && len(rest) > 0 && rest[len(rest)-1] == args[i-1]) {
			rest = append(rest, a)
			continue
		}

		if isFlag {
			if i+1 >= len(args) {
				return nil, "", errors.New("--profile needs a name")
			}
			i++
			value = args[i]
		}

		// An empty value is a mistake, not "no flag": falling back to the
		// ladder would act for an installation nobody named. A value that
		// is itself a flag means the name was left out.
		name = strings.TrimSpace(value)
		if name == "" || strings.HasPrefix(name, "-") {
			return nil, "", fmt.Errorf("--profile needs a name, got %q", value)
		}
	}

	return rest, name, nil
}

func cmdProfile(args []string) error {
	sub := "show"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}

	switch sub {
	case "list", "ls":
		return profileList()
	case "show":
		return profileShow(args)
	case "create":
		return profileCreate(args)
	case "use":
		return profileUse(args)
	case "remove", "rm":
		return profileRemove(args, promptFromTerminal(), os.Stdout)
	}

	return fmt.Errorf("profile: unknown subcommand %q (list, show, create, use, remove)", sub)
}

func profileList() error {
	cur := plugin.CurrentProfile()
	if p := newPrinter(os.Stdout); p.Styled() {
		profileTable(p, cur)
		return nil
	}

	for _, name := range append([]string{profile.Legacy}, profile.List()...) {
		mark := " "
		if name == cur.Label() {
			mark = "*"
		}

		if name == profile.Legacy {
			fmt.Printf("%s %-20s %-8s %s\n", mark, name, netfence.Any, "~/.statefs-ai, ~/.statefs (the pre-profile layout)")
			continue
		}

		f, _, err := profile.Load(name)
		if err != nil {
			fmt.Printf("%s %-20s unreadable: %v\n", mark, name, err)
			continue
		}

		fmt.Printf("%s %-20s %-8s %s%s\n", mark, name, scopeOf(f), orNone(f.Directory), statefsAINote(f))
	}

	fmt.Printf("(* chosen by %s)\n", sourceOf(cur))
	if cur.Err != nil {
		fmt.Printf("the chosen profile cannot be used: %v\n", cur.Err)
	}

	return nil
}

// profileTable is profile list on a terminal: a table with headers, the
// profile in use marked, and what chose it.
func profileTable(p *termui.Printer, cur plugin.Profile) {
	var rows [][]string
	current := -1
	for i, name := range append([]string{profile.Legacy}, profile.List()...) {
		if name == cur.Label() {
			current = i
		}

		if name == profile.Legacy {
			rows = append(rows, []string{name, string(netfence.Any), p.Faint("~/.statefs-ai, ~/.statefs (the pre-profile layout)"), ""})
			continue
		}

		f, _, err := profile.Load(name)
		if err != nil {
			rows = append(rows, []string{name, p.Warning("unreadable"), err.Error(), ""})
			continue
		}

		ai := ""
		if f.StatefsAI != nil {
			ai = f.StatefsAI.API
		}

		rows = append(rows, []string{name, scopeOf(f), orNone(f.Directory), ai})
	}

	p.Heading("Profiles")
	p.Table([]string{"PROFILE", "NETWORK", "DIRECTORY", "STATEFS.AI"}, rows, current)
	p.Blank()
	p.Line("%s", p.Faint("* in use, chosen by "+sourceOf(cur)))
	if cur.Err != nil {
		p.Warn("the chosen profile cannot be used: %v", cur.Err)
	}

	p.Next(
		termui.S("parley profile show <name>", "everything about one profile"),
		termui.S("parley profile use <name>", "make it the machine default (--session, --project: only there)"),
	)
}

func scopeOf(f profile.File) string {
	pol, err := f.Policy()
	if err != nil {
		return "invalid"
	}

	return pol.String()
}

func statefsAINote(f profile.File) string {
	if f.StatefsAI == nil {
		return ""
	}

	return "  statefs.ai " + f.StatefsAI.API
}

func sourceOf(p plugin.Profile) string { return p.ChosenBy() }

func profileShow(args []string) error {
	var p plugin.Profile
	switch len(args) {
	case 0:
		p = plugin.CurrentProfile()
	case 1:
		p = plugin.Profile{Name: args[0]}
		if p.Named() {
			p.File, p.Paths, p.Err = profile.Load(args[0])
		}
	default:
		return errors.New("profile show takes at most one name")
	}

	fmt.Printf("profile:    %s\n", p.Label())
	if p.Source != "" {
		fmt.Printf("chosen by:  %s\n", sourceOf(p))
	}

	if p.Err != nil {
		return fmt.Errorf("profile %s cannot be used: %w", p.Label(), p.Err)
	}

	if !p.Named() {
		env := plugin.EnvFromProcess()
		fmt.Printf("config:     %s\n", plugin.ConfigPath())
		fmt.Printf("data dir:   %s\n", env.DataDir)
		fmt.Println("identities: ~/.statefs/identity, ~/.statefs/identities/<name>/identity")
		fmt.Println("network:    any (the legacy profile is not fenced)")
		fmt.Println("env:        STATEFS_* and STATEFS_AI_* are honoured as before profiles")
		return nil
	}

	f := p.File
	fmt.Printf("file:       %s\n", p.Paths.Config)
	fmt.Printf("directory:  %s\n", orNone(f.Directory))
	fmt.Printf("tenant:     %s\n", orNone(f.Tenant))
	fmt.Printf("network:    %s\n", scopeOf(f))
	if f.UsesOIDC() {
		fmt.Printf("auth:       oidc, %s (client %s)\n", f.Auth.Issuer, f.Auth.ClientID)
	} else {
		fmt.Printf("auth:       %s, %s\n", f.Auth.Kind, p.Paths.IdentityPath(f))
	}
	fmt.Printf("identities: %s\n", p.Paths.Identities)
	fmt.Printf("data dir:   %s\n", p.Paths.Data)
	switch {
	case f.StatefsAI == nil:
		fmt.Println("statefs.ai: off (no statefs_ai block: nothing is sent to statefs.ai)")
	default:
		fmt.Printf("statefs.ai: %s (presence %v)\n", f.StatefsAI.API, f.StatefsAI.PresenceOn())
	}

	if f.AllowEnvOverride {
		fmt.Println("env:        allow_env_override: STATEFS_* from the environment win")
	} else {
		fmt.Println("env:        STATEFS_* and STATEFS_AI_* from the environment are ignored")
	}

	if ignored := plugin.IgnoredEnv(p); len(ignored) > 0 {
		fmt.Printf("ignored:    %s (set in this shell)\n", strings.Join(ignored, ", "))
	}

	return nil
}

// newProfile makes the profile that the arguments ask for. use is --use.
func newProfile(args []string) (f profile.File, use bool, err error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return f, false, errors.New("profile create needs a name: parley profile create <name> (sign in at statefs.io), or parley profile create <name> --directory URL [--auth oidc|keypair] [--tenant T] [--network loopback|private|any]")
	}

	name, args := args[0], args[1:]
	fs := flag.NewFlagSet("profile create", flag.ContinueOnError)
	directory := fs.String("directory", "", "the statefs directory URL this profile talks to (default "+defaultDirectory+"; keypair: may be left for enroll to fill)")
	tenant := fs.String("tenant", "", "acting tenant")
	network := fs.String("network", "", "loopback, private or any (default: from the directory's host)")
	var allow stringList
	fs.Var(&allow, "allow-host", "a host this profile may reach whatever its scope (repeatable)")
	ai := fs.String("statefs-ai", "", "turn statefs.ai on for this profile with this API URL (default: off)")
	edition := fs.String("edition", "", "oss or statefs.ai (recorded; oss refuses --statefs-ai)")
	envOverride := fs.Bool("allow-env-override", false, "let STATEFS_* from the environment override this profile")
	useIt := fs.Bool("use", false, "make it the machine default as well")
	authKind := fs.String("auth", profile.AuthOIDC, "oidc (parley login; the default) or keypair (parley enroll)")
	issuer := fs.String("issuer", "", "oidc: the identity provider's issuer URL (default: the one the directory lists)")
	clientID := fs.String("client-id", "", "oidc: the public client_id, never a secret (default: the directory's)")
	flow := fs.String("flow", "", "oidc: pkce_loopback (a browser on this machine; the default) or device (a code typed on another device)")
	scopes := fs.String("scopes", "offline_access", "oidc: comma-separated scopes; openid is always sent, offline_access is what lets a long wait refresh unattended")
	redirectPort := fs.Int("redirect-port", 0, "oidc: a fixed loopback port for a provider that needs an exact redirect URI")
	if err := fs.Parse(args); err != nil {
		return f, false, err
	}

	if fs.NArg() > 0 {
		return f, false, fmt.Errorf("profile create: unexpected %q", fs.Arg(0))
	}

	if *envOverride {
		if err := notForAgent("a profile that the environment can change"); err != nil {
			return f, false, err
		}
	}

	if *useIt && plugin.AgentHost() != "" {
		if err := atTerminal("the default profile of this machine"); err != nil {
			return f, false, fmt.Errorf("%w. Without --use, you can make the profile here", err)
		}
	}

	given := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	// Fall back to keypair only when the person chose nothing about the
	// sign-in and named a directory: a directory with no sign-in provider
	// (a local kind demo, an older statefs) still gets a working profile.
	// With no --directory the profile is statefs.io's, and an error there
	// stops the command rather than quietly making a keypair profile.
	mayFallBack := !given["auth"] && given["directory"] &&
		!given["issuer"] && !given["client-id"] && !given["flow"] && !given["scopes"] && !given["redirect-port"]

	if *authKind == profile.AuthOIDC && *directory == "" {
		*directory = defaultDirectory
	}

	scope, err := chooseScope(*network, *directory)
	if err != nil {
		return f, false, err
	}

	f = profile.File{
		Version:          profile.Version,
		Name:             name,
		Edition:          *edition,
		Directory:        strings.TrimRight(*directory, "/"),
		Tenant:           *tenant,
		Network:          profile.Network{Scope: string(scope), AllowHosts: allow},
		AllowEnvOverride: *envOverride,
	}
	scopesSet := false
	fs.Visit(func(fl *flag.Flag) { scopesSet = scopesSet || fl.Name == "scopes" })
	if !scopesSet && *authKind != profile.AuthOIDC {
		*scopes = ""
	}

	if *authKind == profile.AuthOIDC {
		got, err := fillFromDirectory(context.Background(), netfence.Policy{Scope: scope, AllowHosts: allow}, f.Directory,
			oidcDefaults{issuer: *issuer, clientID: *clientID, scopes: *scopes, flow: *flow}, scopesSet)
		switch {
		case err == nil:
			*issuer, *clientID, *scopes, *flow = got.issuer, got.clientID, got.scopes, got.flow
		case clientver.IsTooOld(err):
			// A directory that refuses this parley lists no provider for
			// it either; a key profile would only fail at enroll.
			return f, false, err
		case mayFallBack:
			fmt.Fprintf(os.Stderr, "note: %s lists no sign-in provider this machine can use (%v); the profile enrolls a key instead (parley enroll). For a sign-in, pass --auth oidc with --issuer and --client-id.\n", f.Directory, err)
			*authKind, *scopes = profile.AuthKeypair, ""
		default:
			return f, false, err
		}
	}

	if f.Auth, err = authFlags(*authKind, *issuer, *clientID, *flow, *scopes, *redirectPort); err != nil {
		return f, false, err
	}

	if *ai != "" {
		f.StatefsAI = &profile.StatefsAI{API: strings.TrimRight(*ai, "/")}
	}

	return f, *useIt, profile.Create(f)
}

func profileCreate(args []string) error {
	f, use, err := newProfile(args)
	if err != nil {
		return err
	}

	paths := profile.PathsFor(f.Name)
	if p := newPrinter(os.Stdout); p.Styled() {
		return profileCreated(p, f, paths, use)
	}

	fmt.Printf("created profile %s (%s)\ndirectory: %s\nnetwork:   %s\nstatefs.ai: %s\n", f.Name, paths.Config, orNone(f.Directory), scopeOf(f), onOff(f.StatefsAI != nil))
	if use {
		if err := profile.UseDefault(f.Name); err != nil {
			return err
		}
		fmt.Printf("machine default is now %s\n", f.Name)
	}

	if f.UsesOIDC() {
		fmt.Printf("auth:      oidc, %s (client %s, flow %s)\nnext: parley --profile %s login\n", f.Auth.Issuer, f.Auth.ClientID, flowOf(f.Auth.Flow), f.Name)
		return nil
	}

	fmt.Printf("next: parley --profile %s enroll '<enrollment url>'\n", f.Name)
	return nil
}

// profileCreated is profile create's report on a terminal: what was made,
// where it lives, and the commands to run next.
func profileCreated(p *termui.Printer, f profile.File, paths profile.Paths, use bool) error {
	auth := "keypair (an enrolled key)"
	if f.UsesOIDC() {
		auth = fmt.Sprintf("oidc, %s (client %s, flow %s)", f.Auth.Issuer, f.Auth.ClientID, flowOf(f.Auth.Flow))
	}

	p.Success("Created profile %s", f.Name)
	p.Fields(
		termui.F("file", paths.Config),
		termui.F("directory", orNone(f.Directory)),
		termui.F("tenant", f.Tenant),
		termui.F("network", scopeOf(f)),
		termui.F("auth", auth),
		termui.F("statefs.ai", onOff(f.StatefsAI != nil)),
	)

	prefix := "parley --profile " + f.Name
	if use {
		if err := profile.UseDefault(f.Name); err != nil {
			return err
		}

		p.Success("%s is now the machine default", f.Name)
		prefix = "parley"
	}

	var steps []termui.Step
	if !use {
		steps = append(steps, termui.S("parley profile use "+f.Name, "make it the machine default (or keep --profile "+f.Name+" on each command)"))
	}

	if f.UsesOIDC() {
		steps = append(steps, termui.S(prefix+" login", "sign in (a browser, or a code to type)"))
	} else {
		steps = append(steps, termui.S(prefix+" enroll '<enrollment url>'", "enroll an identity with a URL from your organization's admin"))
	}

	steps = append(steps, termui.S(prefix+" whoami", "check the identity and what chose it"), scopeStep())
	p.Next(steps...)
	return nil
}

// authFlags is profile create's auth block. The oidc flags are refused on
// a keypair profile rather than dropped; validation (profile.Create) does
// the rest, through oidcauth.ParseConfig.
func authFlags(kind, issuer, clientID, flow, scopes string, redirectPort int) (profile.Auth, error) {
	switch kind {
	case profile.AuthKeypair:
		if issuer != "" || clientID != "" || flow != "" || scopes != "" || redirectPort != 0 {
			return profile.Auth{}, errors.New("profile create: --issuer, --client-id, --flow, --scopes and --redirect-port need --auth oidc")
		}

		return profile.Auth{Kind: profile.AuthKeypair}, nil
	case profile.AuthOIDC:
	default:
		return profile.Auth{}, fmt.Errorf("profile create: --auth %q (want %s or %s)", kind, profile.AuthKeypair, profile.AuthOIDC)
	}

	if issuer == "" || clientID == "" {
		return profile.Auth{}, errors.New("profile create --auth oidc needs --issuer URL and --client-id ID")
	}

	a := profile.Auth{Kind: profile.AuthOIDC, Issuer: issuer, ClientID: clientID, Flow: flow, RedirectPort: redirectPort}
	for _, sc := range strings.Split(scopes, ",") {
		if sc = strings.TrimSpace(sc); sc != "" {
			a.Scopes = append(a.Scopes, sc)
		}
	}

	return a, nil
}

// flowOf names the flow, "" read as the default.
func flowOf(flow string) string {
	if flow == "" {
		return string(oidcauth.FlowPKCELoopback)
	}

	return flow
}

func onOff(on bool) string {
	if on {
		return "on"
	}

	return "off"
}

// chooseScope is --network when given, else what the directory's host
// suggests: a loopback name or address is loopback, a private address is
// private, anything else is any.
func chooseScope(flagValue, directory string) (netfence.Scope, error) {
	if flagValue != "" {
		return netfence.ParseScope(flagValue)
	}

	u, err := url.Parse(directory)
	if directory == "" || err != nil {
		return netfence.Any, nil
	}

	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return netfence.Loopback, nil
	}

	ip := net.ParseIP(host)
	switch {
	case ip == nil:
		return netfence.Any, nil
	case ip.IsLoopback():
		return netfence.Loopback, nil
	case ip.IsPrivate():
		return netfence.Private, nil
	}

	return netfence.Any, nil
}

func profileUse(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("profile use needs a name (parley profile list)")
	}

	name, args := args[0], args[1:]
	fs := flag.NewFlagSet("profile use", flag.ContinueOnError)
	session := fs.Bool("session", false, "this session only")
	sessionID := fs.String("session-id", "", "session id for --session (default: this session, or this terminal session and the agents that you start in it)")
	project := fs.Bool("project", false, "this working directory ("+profile.ProjectFile+")")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// An agent chooses for its own session only. The rest is for a person.
	host := ownSession()
	if own := *session && !*project && host != "" && (*sessionID == "" || *sessionID == host); !own {
		if err := atTerminal("the profile of a project, a terminal or this machine"); err != nil {
			if plugin.AgentHost() == "" { // a script, not an agent
				return fmt.Errorf("%w. A script sets PARLEY_PROFILE=%s for its own commands", err, plugin.ShellQuote(name))
			}

			return err
		}
	}

	if *session {
		here := agentPlace{session: true, sessionID: *sessionID}
		if id, ok := plugin.ThisTerminal(); here.sessionID == "" && ok && host == "" {
			here.sessionID, here.terminal = id, true
		}

		if here.sessionID == "" {
			here.sessionID = host
		}

		if here.sessionID == "" {
			here.sessionID = plugin.SessionFromEnv()
		}

		if here.sessionID == "" {
			return errors.New("profile use --session: no session id (Claude, Grok, Codex, Cursor, or PARLEY_SESSION; or pass --session-id, or use --project)")
		}
		if err := here.put(name); err != nil {
			return err
		}
		fmt.Printf("this session uses profile %s\n", name)
		if !here.terminal {
			noteOtherSession(here.sessionID)
		}
	}

	if *project {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		if err := (agentPlace{project: true, dir: cwd}).put(name); err != nil {
			return err
		}
		fmt.Printf("this project uses profile %s (%s)\n", name, profile.ProjectFile)
	}

	if !*session && !*project {
		if err := profile.UseDefault(name); err != nil {
			return err
		}
		fmt.Printf("machine default profile: %s\n", name)
		fmt.Println("this applies to every parley started from now on with no pin: hooks and new sessions. Running `parley wait` listeners keep the profile they started with until they are re-armed. Use --session or --project to change only one.")
	}

	if os.Getenv("PARLEY_PROFILE") != "" {
		fmt.Println("note: PARLEY_PROFILE is set in this shell and still wins over pins")
	}

	return nil
}

// passphraseStdinWait bounds a piped stdin that never sends a line: a
// harness or script that forgot to pipe one must fail, not hang.
var passphraseStdinWait = 10 * time.Second

// passphraseMax is the most of stdin read for one passphrase.
const passphraseMax = 4 << 10

// readPassphrase is the enrollment passphrase: from --passphrase-file
// ("-" is stdin), a hidden prompt on a terminal, or the first line of a
// piped stdin. Never from the command line, where every process on the
// machine can read it. Every source is read the same way: the first line,
// without its line ending.
func readPassphrase(file string) (string, error) {
	switch {
	case (file == "-" || file == "") && !term.IsTerminal(os.Stdin.Fd()):
		return phraseFromStdin(os.Stdin, passphraseStdinWait)
	case file != "" && file != "-":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("passphrase file: %w", err)
		}

		return firstLine(string(b), "passphrase file "+file+" is empty")
	}

	s, err := readSecret("passphrase for this enrollment link: ")
	if err != nil {
		return "", err
	}

	return firstLine(s, "no passphrase given")
}

// readSecret reads one line from the terminal and does not show it. Ctrl+C
// ends the question, as it does in prompt.line, and the terminal shows what is
// typed again.
func readSecret(question string) (string, error) {
	fd := os.Stdin.Fd()
	before, err := term.GetState(fd)
	if err != nil {
		return "", errNoAnswer
	}

	fmt.Fprint(os.Stderr, question)
	defer fmt.Fprintln(os.Stderr)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	type answer struct {
		b   []byte
		err error
	}

	got := make(chan answer, 1)
	go func() {
		b, err := term.ReadPassword(fd)
		got <- answer{b, err}
	}()
	select {
	case <-ctx.Done():
		_ = term.Restore(fd, before)
		return "", errInterrupted
	case a := <-got:
		return string(a.b), a.err
	}
}

func phraseFromStdin(r io.Reader, wait time.Duration) (string, error) {
	type answer struct {
		line string
		err  error
	}

	got := make(chan answer, 1)
	go func() {
		// A passphrase is short; a stdin that streams without a newline
		// must not grow this without bound.
		line, err := bufio.NewReader(io.LimitReader(r, passphraseMax)).ReadString('\n')
		got <- answer{line, err}
	}()

	const advice = "pipe it in, or pass --passphrase-file FILE (it is never read from the command line)"
	select {
	case a := <-got:
		if a.line == "" && a.err != nil {
			return "", fmt.Errorf("this enrollment link is protected by a passphrase and none came on stdin (%v): %s", a.err, advice)
		}

		return firstLine(a.line, "this enrollment link is protected by a passphrase and stdin sent an empty line: "+advice)
	case <-time.After(wait):
		return "", fmt.Errorf("this enrollment link is protected by a passphrase and stdin sent no line within %s: %s", wait, advice)
	}
}

func firstLine(s, empty string) (string, error) {
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimRight(line, "\r")
	if line == "" {
		return "", errors.New(empty)
	}

	return line, nil
}
