package main

// org.go is `parley org` and the organization step of `parley login`, for
// a profile that signs in at an identity provider (auth oidc) against a
// directory with accounts (statefs RFC-0031, pkg/plugin/account.go).
//
// In plain words: a sign-in is a person's account; the account acts inside
// one organization at a time, and the profile's tenant field remembers
// which. The commands:
//
//	parley login [--org SLUG]         sign in, then use the account's organization
//	parley org list                   the account's organizations, * = in use
//	parley org use SLUG               act in another of them
//	parley org create NAME [--slug S] a new organization, with you as its admin
//	parley org join LINK|CODE         redeem an invitation a person sent you
//	parley org invite [--email E] [--admin] [--uses N]
//	                                  (an admin) invite a person into this organization
//
// `parley join` already joins a conversation, so redeeming an invitation
// is `parley org join`, beside the other organization verbs.
//
// A keypair profile has no account: every org command refuses it and
// changes nothing, so an enrolled installation behaves exactly as before.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui"
)

// prompt is where a choice among several organizations is asked; nil
// when nobody is at a keyboard (the choice must then come from --org).
type prompt struct {
	in       *bufio.Reader
	out      io.Writer
	terminal bool // a person is there, who can press ctrl+c
	// pick asks a choice with the arrow keys (pkg/tui/choose.go); nil asks it
	// as numbered lines. Only promptFromTerminal sets it (arrowsHere).
	pick func(tui.Question) (int, error)
	// path is where the person is in a guide, for the header of each
	// question: This machine › statefs-io. Empty outside the guide.
	path []string
}

var errInterrupted = errors.New("stopped")

// line is one typed line. The process keeps ctrl+c from ending it (a command
// finishes what it does), so a question must hear it, or it would stay.
func (p *prompt) line() (string, error) {
	if !p.terminal {
		return p.in.ReadString('\n')
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	type answer struct {
		s   string
		err error
	}

	got := make(chan answer, 1)
	go func() {
		s, err := p.in.ReadString('\n')
		got <- answer{s, err}
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(p.out)
		return "", errInterrupted
	case a := <-got:
		return a.s, a.err
	}
}

// promptFromTerminal is a prompt on the terminal, or nil when stdin is not one.
func promptFromTerminal() *prompt {
	if !term.IsTerminal(os.Stdin.Fd()) {
		return nil
	}

	p := &prompt{in: bufio.NewReader(os.Stdin), out: os.Stderr, terminal: true}
	if arrowsHere() {
		p.pick = func(q tui.Question) (int, error) { return tui.Choose(q, os.Stdin, os.Stderr) }
	}

	return p
}

// tuiOff is --no-tui: the questions are numbered lines, as on a pipe.
var tuiOff bool

// arrowsHere says that a question can be answered with the arrow keys: a
// person at a terminal, on every end, and no agent host. An agent can have a
// terminal too, and it answers numbered lines best. --no-tui and
// PARLEY_NO_TUI ask for the lines.
func arrowsHere() bool {
	if tuiOff || os.Getenv("PARLEY_NO_TUI") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}

	if plugin.AgentHost() != "" || strings.TrimSpace(os.Getenv("PARLEY_SESSION")) != "" {
		return false
	}

	// The questions are drawn on stderr, as the numbered ones are printed.
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) && term.IsTerminal(os.Stderr.Fd())
}

// settleOrg chooses the organization a fresh sign-in acts in and learns
// its seat. asked is --org ("" for none). A directory without accounts
// (or an issuer that seats people by scope) gets the exchange it always
// got, with the profile's tenant.
func settleOrg(ctx context.Context, env plugin.Env, asked string, p *prompt, out io.Writer) error {
	acct, err := plugin.EnsureAccount(ctx, env)
	if plugin.DirectoryCode(err) == "signup_closed" {
		return settleSignupClosed(ctx, env, asked, p, out, plugin.DirectorySignup(err))
	}

	if accountless(err) {
		return settleWithoutAccounts(ctx, env, asked, p, out)
	}

	if err != nil {
		return fmt.Errorf("signed in, but the directory %s did not answer for the account (the next `parley login` tries again): %w", env.Directory, err)
	}

	orgs := acct.Orgs()
	slug, pick, err := plugin.PickOrg(plugin.Slugs(orgs), asked, env.Tenant)
	if err != nil {
		return err
	}

	switch pick {
	case plugin.PickNone:
		printNoOrg(out, env, acct)
		return nil
	case plugin.PickAsk:
		if slug, err = askOrg(p, orgs); err != nil {
			return err
		}
	}

	return useOrg(ctx, env, slug, out)
}

// accountless reports an answer meaning "no account path here": the
// directory has no account routes, or the issuer keys no accounts and its
// sign-up is closed. The id_token exchange is then the whole story.
func accountless(err error) bool {
	return errors.Is(err, plugin.ErrNoAccounts) || plugin.DirectoryCode(err) == "signup_closed"
}

// settleSignupClosed is a sign-in the directory holds no account for and
// will not make one on its own (403 signup_closed).
//
// Under "signup": "invite" the only way in is an invitation: login says
// how to redeem one and stops cleanly. The sign-in is stored, so
// `parley org join` needs nothing else, and the exchange is not tried
// (it would answer the same refusal).
//
// Under "closed" (or an older directory that names no policy) the issuer
// may still seat people by scope, so the exchange decides, as it always
// did; only a sign-in the exchange refuses outright is told that sign-up
// is closed, in place of "try again".
func settleSignupClosed(ctx context.Context, env plugin.Env, asked string, p *prompt, out io.Writer, signup string) error {
	if signup == "invite" {
		fmt.Fprintf(out, "Signed in, but %s\n", signupWords(env, signup))
		return nil
	}

	err := settleWithoutAccounts(ctx, env, asked, p, out)
	var refused *notAcceptedError
	if !errors.As(err, &refused) {
		return err
	}

	return fmt.Errorf("signed in, but %s", signupWords(env, signup))
}

// signupWords is what to do about a signup_closed refusal, by the policy
// it names.
func signupWords(env plugin.Env, signup string) string {
	if signup == "invite" {
		return fmt.Sprintf("sign-up on this directory is by invitation: run %s org join <invitation link or code>", parleyCmd(env))
	}

	return "sign-up on this directory is closed: ask an admin for an account"
}

// notAcceptedError is the exchange refusing a fresh sign-in outright:
// no seat, and no list of seats to choose from.
type notAcceptedError struct {
	directory string
	err       error
}

func (e *notAcceptedError) Error() string {
	return fmt.Sprintf("signed in, but the directory %s did not accept the sign-in yet (the next command tries again, and refuses until it does): %v", e.directory, e.err)
}

func (e *notAcceptedError) Unwrap() error { return e.err }

// settleWithoutAccounts is login before accounts: exchange with the
// profile's tenant (or --org), and when the identity holds several seats
// and none is named, choose among the ones the directory lists.
func settleWithoutAccounts(ctx context.Context, env plugin.Env, asked string, p *prompt, out io.Writer) error {
	// Nothing lists this sign-in's seats here, so an asked-for tenant is
	// proven with one exchange before the profile remembers it: a typo
	// must not leave the profile on a tenant it cannot enter.
	if asked != "" && asked != env.Tenant {
		probe := env
		probe.Tenant = asked
		if _, err := plugin.LearnSeat(ctx, probe); err != nil {
			return fmt.Errorf("the directory %s did not let this sign-in act in %s; the profile keeps %s: %w", env.Directory, asked, orNone(env.Tenant), err)
		}

		return useOrg(ctx, env, asked, out)
	}

	cl, err := plugin.LearnSeat(ctx, env)
	if err == nil {
		printActing(out, env, cl)
		return nil
	}

	tenants := plugin.ChooseTenants(err)
	if len(tenants) == 0 {
		return &notAcceptedError{directory: env.Directory, err: err}
	}

	orgs := make([]plugin.Org, 0, len(tenants))
	for _, t := range tenants {
		orgs = append(orgs, plugin.Org{Slug: t, Mapped: true})
	}

	slug, err := askOrg(p, orgs)
	if err != nil {
		return err
	}

	return useOrg(ctx, env, slug, out)
}

// useOrg makes slug the profile's organization and proves it with one
// exchange.
func useOrg(ctx context.Context, env plugin.Env, slug string, out io.Writer) error {
	if env.Tenant != slug {
		if err := orgForAll(env, slug); err != nil {
			return err
		}

		was := ""
		if env.Tenant != "" {
			was = " (was " + env.Tenant + ")"
		}

		next, err := plugin.UseOrg(env, slug)
		if err != nil {
			return err
		}

		say(newPrinter(out), false, "organization: %s, remembered in profile %s%s", slug, env.Profile.Name, was)
		env = next
	}

	cl, err := plugin.LearnSeat(ctx, env)
	if err != nil {
		return fmt.Errorf("organization %s chosen, but the directory %s did not accept the sign-in there yet: %w", slug, env.Directory, err)
	}

	printActing(out, env, cl)
	return nil
}

func printActing(out io.Writer, env plugin.Env, cl plugin.Claims) {
	p := newPrinter(out)
	if !p.Styled() {
		fmt.Fprintf(out, "directory %s: acting as %s in tenant %s (caps %s)\n", env.Directory, cl.Sub, cl.Tenant, strings.Join(cl.Caps, ","))
		return
	}

	p.Success("Acting as %s in organization %s", cl.Sub, cl.Tenant)
	p.Fields(termui.F("directory", env.Directory), termui.F("caps", strings.Join(cl.Caps, ",")))
}

// askOrg asks which of several organizations to use, or says how to name
// one when nobody can be asked.
func askOrg(p *prompt, orgs []plugin.Org) (string, error) {
	slugs := plugin.Slugs(orgs)
	if p == nil {
		return "", fmt.Errorf("this account is in several organizations (%s): choose one with `parley login --org <slug>` or `parley org use <slug>`", strings.Join(slugs, ", "))
	}

	fmt.Fprintln(p.out, "This account is in several organizations:")
	for i, o := range orgs {
		fmt.Fprintf(p.out, "  %d) %s\n", i+1, orgLabel(o))
	}

	for range 3 {
		fmt.Fprintf(p.out, "Use which one (1-%d, or a slug)? ", len(orgs))
		line, err := p.line()
		line = strings.TrimSpace(line)
		if slug, ok := pickAnswer(line, slugs); ok {
			return slug, nil
		}

		if err != nil {
			break
		}
	}

	return "", fmt.Errorf("no organization chosen; run `parley login --org <slug>` (%s)", strings.Join(slugs, ", "))
}

// pickAnswer reads a prompt answer: a number from the list or a slug in it.
func pickAnswer(line string, slugs []string) (string, bool) {
	if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(slugs) {
		return slugs[n-1], true
	}

	for _, s := range slugs {
		if s == line {
			return s, true
		}
	}

	return "", false
}

// orgLabel is an organization in one line: slug, name, role.
func orgLabel(o plugin.Org) string {
	label := o.Slug
	if o.DisplayName != "" && o.DisplayName != o.Slug {
		label += "  (" + o.DisplayName + ")"
	}

	switch {
	case o.Mapped:
		return label + "  through the identity provider"
	case o.IsAdmin:
		return label + "  admin"
	}

	return label + "  member"
}

// printNoOrg says, plainly, how a signed-in account with no organization
// gets one.
func printNoOrg(out io.Writer, env plugin.Env, acct plugin.Account) {
	say(newPrinter(out), true, "Signed in, but this account is in no organization yet. To get one:")
	if console := plugin.ConsoleURL(env); console != "" {
		fmt.Fprintf(out, "  - create or join one in the console: %s\n", console)
	}

	if acct.CanCreate {
		fmt.Fprintf(out, "  - create one here (you become its admin):  %s org create \"<name>\"\n", parleyCmd(env))
	}

	fmt.Fprintf(out, "  - redeem an invitation an admin sent you:  %s org join <invitation link or code>\n", parleyCmd(env))
	if !acct.CanCreate && acct.Signup == "open" {
		fmt.Fprintf(out, "  (this account has created as many organizations as it may: %d of %d)\n", acct.Quota.Used, acct.Quota.Limit)
	}

	fmt.Fprintln(out, "Then parley uses that organization; nothing else needs signing in again.")
}

// parleyCmd is "parley", with --profile when the profile was named that way.
func parleyCmd(env plugin.Env) string {
	if env.Profile.Name == "" {
		return "parley"
	}

	return "parley --profile " + env.Profile.Name
}

// cmdOrg is `parley org list|use|create|join|invite`.
func cmdOrg(ctx context.Context, args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}

	return runOrg(ctx, plugin.EnvFromProcess(), sub, args, os.Stdout)
}

// runOrg is cmdOrg for env.
func runOrg(ctx context.Context, env plugin.Env, sub string, args []string, out io.Writer) error {
	if err := orgProfile(env); err != nil {
		return err
	}

	// A session acts in the organization that it chose for itself.
	acting := plugin.ActingEnv(env)
	switch sub {
	case "list", "ls":
		return orgList(ctx, acting, args, out)
	case "use":
		return orgUse(ctx, env, args, out)
	case "create", "join", "redeem":
		// Both act for the person's account, and then the profile uses the
		// organization.
		if err := notForAgent("a new organization of the account"); err != nil {
			return err
		}

		if sub == "create" {
			return orgCreate(ctx, env, args, out)
		}

		return orgJoin(ctx, env, args, out)
	case "invite":
		return orgInvite(ctx, acting, args, out)
	}

	return fmt.Errorf("org: unknown subcommand %q (list, use, create, join, invite)", sub)
}

// orgProfile refuses a profile with no account: a keypair or legacy one.
func orgProfile(env plugin.Env) error {
	if env.Refused != nil {
		return env.Refused
	}

	if !plugin.UsesOIDC(env) {
		return fmt.Errorf("profile %s signs in with an enrolled key and has no account; organizations belong to profiles created with --auth oidc (`parley login`)", env.Profile.Label())
	}

	return nil
}

func orgList(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	if len(args) > 0 {
		return fmt.Errorf("org list: unexpected %q", args[0])
	}

	acct, err := plugin.ReadAccount(ctx, env)
	if accountless(err) {
		return orgListWithoutAccounts(ctx, env, out)
	}

	if err != nil {
		return err
	}

	orgs := acct.Orgs()
	if len(orgs) == 0 {
		printNoOrg(out, env, acct)
		return nil
	}

	if p := newPrinter(out); p.Styled() {
		orgTable(p, env, orgs)
		return nil
	}

	for _, o := range orgs {
		mark := " "
		if o.Slug == env.Tenant {
			mark = "*"
		}

		fmt.Fprintf(out, "%s %s\n", mark, orgLabel(o))
	}

	return nil
}

// orgTable is org list on a terminal: one row per organization under
// column headers, the one in use marked.
func orgTable(p *termui.Printer, env plugin.Env, orgs []plugin.Org) {
	rows := make([][]string, 0, len(orgs))
	current := -1
	for i, o := range orgs {
		if o.Slug == env.Tenant {
			current = i
		}

		name := o.DisplayName
		if name == o.Slug {
			name = ""
		}

		rows = append(rows, []string{o.Slug, name, orgRole(o)})
	}

	p.Heading("Organizations")
	p.Table([]string{"SLUG", "NAME", "ROLE"}, rows, current)
	p.Blank()
	p.Line("%s", p.Faint("* in use by profile "+env.Profile.Label()))
	p.Next(termui.S(parleyCmd(env)+" org use <slug>", "act in another organization"))
}

// orgRole is the role column: admin, member, or seated by the provider.
func orgRole(o plugin.Org) string {
	switch {
	case o.Mapped:
		return "through the identity provider"
	case o.IsAdmin:
		return "admin"
	}

	return "member"
}

// orgListWithoutAccounts lists the seats a directory without accounts
// gives the sign-in, from the exchange.
func orgListWithoutAccounts(ctx context.Context, env plugin.Env, out io.Writer) error {
	orgs, err := tenantChoices(ctx, env)
	if err != nil {
		return err
	}

	for _, o := range orgs {
		mark := " "
		if o.Slug == env.Tenant {
			mark = "*"
		}

		fmt.Fprintf(out, "%s %s  through the identity provider\n", mark, o.Slug)
	}

	return nil
}

// orgForAll refuses an agent session that would change the organization of
// the profile: every session that uses it would change. It names the way for
// its own session.
func orgForAll(env plugin.Env, slug string) error {
	if err := notForAgent("the organization of profile " + env.Profile.Name + ", for all sessions that use it,"); err != nil {
		return fmt.Errorf("%w. For this session only: %s org use %s --session", err, parleyCmd(env), plainText(slug))
	}

	return nil
}

func orgUse(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("org use", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	session := fs.Bool("session", false, "this session only; the profile and the other sessions keep their organization")
	slug, rest := leadingArg(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if slug == "" && fs.NArg() == 1 {
		slug, rest = fs.Arg(0), nil
	} else {
		rest = fs.Args()
	}

	if slug = strings.TrimSpace(slug); slug == "" || len(rest) > 0 {
		return errors.New("usage: parley org use <slug> [--session]")
	}

	if *session {
		return orgUseForSession(ctx, env, slug, out)
	}

	if err := orgForAll(env, slug); env.Tenant != slug && err != nil {
		return err // before anything is asked of the directory
	}

	acct, err := plugin.ReadAccount(ctx, env)
	if accountless(err) {
		return settleWithoutAccounts(ctx, env, slug, nil, out)
	}

	if err != nil {
		return err
	}

	if _, _, err := plugin.PickOrg(plugin.Slugs(acct.Orgs()), slug, ""); err != nil {
		return err
	}

	return useOrg(ctx, env, slug, out)
}

// orgUseForSession is `org use <slug> --session`: the session acts in slug,
// after the directory let this sign-in act there.
func orgUseForSession(ctx context.Context, env plugin.Env, slug string, out io.Writer) error {
	sid := ownSession()
	if sid == "" {
		sid = plugin.SessionFromEnv()
	}

	if sid == "" {
		return errors.New("org use --session: no session id here (Claude, Grok, Codex, Cursor, or PARLEY_SESSION)")
	}

	if err := plugin.SessionOrgAllowed(env, slug); err != nil {
		return err
	}

	acct, err := plugin.ReadAccount(ctx, env)
	switch {
	case accountless(err):
	case err != nil:
		return err
	default:
		if _, _, err := plugin.PickOrg(plugin.Slugs(acct.Orgs()), slug, ""); err != nil {
			return err
		}
	}

	in := env
	in.Tenant, in.Session = slug, sid
	cl, err := plugin.LearnSeat(ctx, in)
	if err != nil {
		return fmt.Errorf("the directory %s did not let this sign-in act in %s, and nothing changed: %w", env.Directory, plainText(slug), err)
	}

	// An older directory can keep its own choice. Then the session would post
	// in one organization and believe that it is in the other.
	if cl.Tenant != slug {
		return fmt.Errorf("the directory %s answered for organization %s, not for %s, and nothing changed", env.Directory, plainText(orNone(cl.Tenant)), plainText(slug))
	}

	if err := plugin.PinSessionOrg(env, sid, slug); err != nil {
		return err
	}

	fmt.Fprintf(out, "the session %s acts in organization %s; profile %s and the other sessions keep %s\n", sid, slug, env.Profile.Name, orNone(env.Profile.File.Tenant))
	noteOtherSession(sid)
	printActing(out, in, cl)
	return nil
}

func orgCreate(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("org create", flag.ContinueOnError)
	slug := fs.String("slug", "", "the organization's slug (3-63 of a-z, 0-9, '-'); default: made from the name")
	name, rest := leadingArg(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if name == "" && fs.NArg() == 1 {
		name, rest = fs.Arg(0), nil
	} else {
		rest = fs.Args()
	}

	if strings.TrimSpace(name) == "" || len(rest) > 0 {
		return errors.New(`usage: parley org create "<name>" [--slug <slug>]`)
	}

	org, err := plugin.CreateOrg(ctx, env, strings.TrimSpace(name), strings.TrimSpace(*slug))
	if err != nil {
		return orgRefusal(env, "create", err)
	}

	fmt.Fprintf(out, "created organization %s (%s); you are its admin\n", org.Slug, org.DisplayName)
	return useOrg(ctx, env, org.Slug, out)
}

func orgJoin(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: parley org join <invitation link or code>")
	}

	code, err := plugin.ParseInvitation(args[0])
	if err != nil {
		return err
	}

	org, err := plugin.RedeemInvitation(ctx, env, code)
	if err != nil {
		return orgRefusal(env, "join", err)
	}

	role := "member"
	if org.IsAdmin {
		role = "admin"
	}

	fmt.Fprintf(out, "joined organization %s as %s\n", org.Slug, role)
	return useOrg(ctx, env, org.Slug, out)
}

func orgInvite(ctx context.Context, env plugin.Env, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("org invite", flag.ContinueOnError)
	email := fs.String("email", "", "only the person whose verified email this is may redeem it (default: anyone with the code)")
	admin := fs.Bool("admin", false, "the person joins as an admin")
	uses := fs.Int("uses", 0, "how many people may redeem it (default 1)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("org invite: unexpected %q", fs.Arg(0))
	}

	if env.Tenant == "" {
		return errors.New("this profile uses no organization yet; `parley org use <slug>` first")
	}

	inv, err := plugin.InvitePerson(ctx, env, strings.TrimSpace(*email), *admin, *uses)
	if err != nil {
		return orgRefusal(env, "invite", err)
	}

	fmt.Fprintf(out, "invitation to %s (expires %s, uses %d); shown once:\n", env.Tenant, inv.ExpiresAt, inv.UsesLeft)
	if link := plugin.JoinLink(env, inv.Code); link != "" {
		fmt.Fprintf(out, "  link: %s\n", link)
	}

	fmt.Fprintf(out, "  code: %s\n", inv.Code)
	fmt.Fprintln(out, "They run: parley org join <link or code>  (or open the link and sign in)")
	return nil
}

// leadingArg splits a leading positional argument from the flags after it,
// so `org create "Acme" --slug acme` and `org create --slug acme Acme`
// both read.
func leadingArg(args []string) (string, []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", args
	}

	return args[0], args[1:]
}

// orgRefusal turns a directory refusal into what to do about it.
func orgRefusal(env plugin.Env, verb string, err error) error {
	switch plugin.DirectoryCode(err) {
	case "slug_taken":
		return errors.New("org create: that slug is taken; choose another with --slug")
	case "tenant_quota_exceeded":
		return errors.New("org create: this account has created as many organizations as it may")
	case "signup_closed":
		return fmt.Errorf("org %s: %s", verb, signupWords(env, plugin.DirectorySignup(err)))
	case "invitation_not_found":
		return errors.New("org join: no such invitation (it may be used up, expired or revoked; ask for a new one)")
	case "invitation_email_mismatch":
		return errors.New("org join: this invitation is for another verified email address")
	case "already_member":
		return errors.New("org join: this account already has a seat in that organization; see `parley org list`")
	case "application_tenant":
		return errors.New("org invite: this organization takes no person invitations")
	}

	if errors.Is(err, plugin.ErrNoAccounts) {
		return fmt.Errorf("org %s: %w; organizations there are made by its operator", verb, err)
	}

	return fmt.Errorf("org %s: %w", verb, err)
}
