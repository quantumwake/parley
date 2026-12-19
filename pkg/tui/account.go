package tui

// account.go — the ACCOUNT screen: how this profile signs in, as whom,
// in which organization, and the keys that change it.
//
// For a profile that signs in at an identity provider (auth oidc):
//
//	l  sign in: the profile's flow (device code, or the browser), the
//	   address and code drawn in a panel, polled until approved; then the
//	   organization is settled, as `parley login` does
//	x  sign out, as `parley logout` does (asks first)
//	o  the account's organizations; enter uses one, as `parley org use`
//
// The work is not done here. cmd/parley hands in Account: the functions
// `parley login`, `logout`, `org list` and `org use` run, so the TUI has
// no second implementation of a token, an exchange or an organization
// rule. What this screen draws comes from oidcauth.SignInPrompt (no
// token, no device code) and from what those commands print for a
// person, which never includes a token.
//
// For an enrolled-key profile (auth keypair) it shows the identity and
// says how to enrol another: `parley enroll <url>`. Enrolling from here is
// not offered.

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// Account is what the ACCOUNT screen runs. A nil func is an action this
// build does not offer.
type Account struct {
	// Login is `parley login`: the profile's flow, then the organization.
	// show is called with the prompt to draw (WithSignInPrompt); out gets
	// what the command prints for a person.
	Login func(ctx context.Context, show func(oidcauth.SignInPrompt), out io.Writer) error
	// Logout is `parley logout`.
	Logout func(ctx context.Context, out io.Writer) error
	// Orgs is what `parley org list` lists.
	Orgs func(ctx context.Context) ([]plugin.Org, error)
	// UseOrg is `parley org use <slug>`.
	UseOrg func(ctx context.Context, slug string, out io.Writer) error
	// Reload is the env the TUI acts as, read again after any of these
	// changed the profile (its sign-in, its tenant).
	Reload func() plugin.Env
}

// signIn is a sign-in in flight: its messages arrive on ch, and cancel
// stops it.
type signIn struct {
	ch     chan tea.Msg
	cancel context.CancelFunc
	panel  widget.SignInPanel
	before time.Time // the stored sign-in's expiry when it started: a new sign-in changes it
}

// accountState is the ACCOUNT screen's own state.
type accountState struct {
	signIn   *signIn      // the panel, while a sign-in runs or just ended
	orgs     []plugin.Org // the organization list, once o loaded it
	orgsOpen bool
	confirm  bool   // x asked "sign out?"
	busy     string // what is running, said in the status bar
}

type signInPromptMsg struct{ p oidcauth.SignInPrompt }

type signInDoneMsg struct {
	out string
	err error
}

type orgsMsg struct {
	orgs []plugin.Org
	err  error
}

type accountDoneMsg struct {
	what string
	out  string
	err  error
}

// waitSignIn is the next message of the sign-in in flight.
func waitSignIn(ch chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

// startSignIn runs Login in the background; the prompt and the outcome
// come back as messages.
func (m model) startSignIn() (tea.Model, tea.Cmd) {
	if m.acct.Login == nil {
		m.flash = "signing in is not offered here; run " + plugin.LoginHint(m.env)
		return m, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	s := &signIn{ch: make(chan tea.Msg, 4), cancel: cancel, panel: widget.SignInPanel{State: widget.SignInStarting}, before: storedExpiry(m.env)}
	if cfg, err := m.env.Profile.File.OIDC(); err == nil {
		s.panel.Issuer = cfg.Issuer
	}

	login := m.acct.Login
	go func() {
		var out bytes.Buffer
		err := login(ctx, func(p oidcauth.SignInPrompt) { s.ch <- signInPromptMsg{p} }, &out)
		s.ch <- signInDoneMsg{out: out.String(), err: err}
	}()

	m.as.signIn, m.as.orgsOpen, m.as.confirm, m.flash, m.err = s, false, false, "", ""
	return m, waitSignIn(s.ch)
}

// signInPrompted draws the code the provider issued.
func (m model) signInPrompted(msg signInPromptMsg) (tea.Model, tea.Cmd) {
	s := m.as.signIn
	if s == nil {
		return m, nil
	}

	s.panel.Issuer, s.panel.URL, s.panel.URLComplete = msg.p.Issuer, msg.p.URL, msg.p.URLComplete
	s.panel.Code, s.panel.Expires, s.panel.State = msg.p.UserCode, msg.p.Expires, widget.SignInWaiting
	return m, waitSignIn(s.ch)
}

// signInDone shows how the sign-in ended and reads the profile again.
func (m model) signInDone(msg signInDoneMsg) (tea.Model, tea.Cmd) {
	s := m.as.signIn
	if s == nil {
		return m, nil
	}

	s.cancel()
	m = m.reloaded()
	signedIn := storedExpiry(m.env) != s.before
	switch {
	case s.panel.State == widget.SignInCancelled:
	case msg.err == nil:
		s.panel.State, s.panel.Message = widget.SignInDone, msg.out
	case signedIn:
		// The sign-in is stored; what came after it (the organization,
		// the directory's answer) did not finish. Both are said.
		s.panel.State, s.panel.Message = widget.SignInDone, strings.TrimSpace(msg.out+"\n"+msg.err.Error())
	default:
		s.panel.State, s.panel.Message = widget.SignInFailed, strings.TrimSpace(msg.out+"\n"+msg.err.Error())
	}

	return m, loadList(m.channelEnv())
}

// storedExpiry is the stored sign-in's expiry, zero when there is none:
// read from the token store's status, never the token.
func storedExpiry(env plugin.Env) time.Time {
	st, err := plugin.SignInStatus(env)
	if err != nil || !st.SignedIn {
		return time.Time{}
	}

	return st.Expiry
}

// cancelSignIn stops a sign-in that is waiting.
func (m model) cancelSignIn() model {
	s := m.as.signIn
	if s == nil || s.panel.State > widget.SignInWaiting {
		m.as.signIn = nil
		return m
	}

	s.panel.State = widget.SignInCancelled
	s.cancel()
	return m
}

// reloaded is the model acting as the profile's env read again. It never
// moves from one profile to another: this process has the network fence of
// the one it started with. Another profile opens in a process of its own
// (openProfile). A TUI with no profile yet takes the first one chosen.
func (m model) reloaded() model {
	if m.acct.Reload == nil {
		return m
	}

	env := m.acct.Reload()
	if HasProfile(m.env) && env.Profile.Label() != m.env.Profile.Label() {
		return m
	}

	m.env = env
	if who := plugin.Username(m.env); who != "" {
		m.who = who
	}

	return m
}

// loadOrgs lists the account's organizations.
func (m model) loadOrgs() (tea.Model, tea.Cmd) {
	if m.acct.Orgs == nil {
		m.flash = "organizations are not offered here; run parley org list"
		return m, nil
	}

	m.as.busy, m.as.signIn, m.as.confirm, m.err, m.flash = "reading the organizations…", nil, false, "", ""
	orgs := m.acct.Orgs
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, err := orgs(ctx)
		return orgsMsg{orgs: list, err: err}
	}
}

// useOrg acts in the organization under the cursor.
func (m model) useOrg() (tea.Model, tea.Cmd) {
	if m.acct.UseOrg == nil || m.cursor >= len(m.as.orgs) {
		return m, nil
	}

	slug := m.as.orgs[m.cursor].Slug
	m.as.busy, m.err, m.flash = "switching to "+slug+"…", "", ""
	use := m.acct.UseOrg
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var out bytes.Buffer
		err := use(ctx, slug, &out)
		return accountDoneMsg{what: "organization " + slug, out: out.String(), err: err}
	}
}

// signOut runs Logout.
func (m model) signOut() (tea.Model, tea.Cmd) {
	m.as.confirm = false
	if m.acct.Logout == nil {
		m.flash = "signing out is not offered here; run parley logout"
		return m, nil
	}

	m.as.busy, m.as.signIn, m.err, m.flash = "signing out…", nil, "", ""
	logout := m.acct.Logout
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var out bytes.Buffer
		err := logout(ctx, &out)
		return accountDoneMsg{what: "sign-out", out: out.String(), err: err}
	}
}

// accountUpdate takes the screen's results.
func (m model) accountUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case orgsMsg:
		m.as.busy, m.err = "", errString(msg.err)
		if msg.err == nil {
			m.as.orgs, m.as.orgsOpen, m.cursor = msg.orgs, true, 0
		}

		return m, nil
	case accountDoneMsg:
		m.as.busy, m.as.orgsOpen = "", false
		if msg.err != nil {
			m.err = msg.what + ": " + msg.err.Error()
			return m.reloaded(), nil
		}

		m.flash = oneLine(msg.out)
		m = m.reloaded()
		if msg.what == "sign-out" {
			// Signed out, the channels cannot be read: none are shown,
			// rather than a refusal over the sign-out's own answer.
			m.rows = nil
			return m, nil
		}

		return m, loadList(m.channelEnv())
	}

	return m, nil
}

// accountKey is a key on the ACCOUNT screen; ok is false for a key the
// screen leaves to the global ones.
func (m model) accountKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	key := msg.String()
	if m.as.signIn != nil && m.as.signIn.panel.State <= widget.SignInWaiting {
		if msg.Type == tea.KeyEsc {
			return m.cancelSignIn(), nil, true
		}

		return m, nil, key != "ctrl+c"
	}

	if m.as.confirm {
		if key == "y" {
			next, cmd := m.signOut()
			return next, cmd, true
		}

		m.as.confirm = false
		return m, nil, true
	}

	if !plugin.UsesOIDC(m.env) {
		return m, nil, false
	}

	switch {
	case key == "l":
		next, cmd := m.startSignIn()
		return next, cmd, true
	case key == "x":
		m.as.confirm, m.as.signIn = true, nil
		return m, nil, true
	case key == "o":
		next, cmd := m.loadOrgs()
		return next, cmd, true
	case msg.Type == tea.KeyEsc && (m.as.orgsOpen || m.as.signIn != nil):
		m.as.orgsOpen, m.as.signIn = false, nil
		return m, nil, true
	case msg.Type == tea.KeyEnter && m.as.orgsOpen:
		next, cmd := m.useOrg()
		return next, cmd, true
	}

	return m, nil, false
}

// accountPanel draws the ACCOUNT screen.
func (m model) accountPanel(width int) string {
	env := m.env
	var b strings.Builder
	b.WriteString(bright.Render("ACCOUNT") + dim.Render("  how this profile signs in, as whom, and where") + "\n")
	b.WriteString(rule.Render(strings.Repeat("─", max(20, min(width, 110)))) + "\n")
	row := func(k, v string) { b.WriteString("  " + cellPlain(k, 14) + v + "\n") }
	row("profile", amber.Render(env.Profile.Label())+dim.Render(" ("+plugin.AuthKind(env)+")"))
	row("directory", orNone(env.Directory))
	if env.Refused != nil {
		row("refused", amber.Render(env.Refused.Error()))
		return b.String()
	}

	if !plugin.UsesOIDC(env) {
		return b.String() + m.keypairRows(width)
	}

	row("organization", orNone(env.Tenant))
	row("signed in", signInSummary(env))
	b.WriteString("\n")
	switch {
	case m.as.signIn != nil:
		b.WriteString(indentBlock(m.as.signIn.panel.View(min(width, 110)-2, time.Now(), m.theme), "  ") + "\n")
	case m.as.confirm:
		b.WriteString(amber.Render("  sign out of "+env.Profile.Label()+"? y signs out, any other key keeps the sign-in") + "\n")
	case m.as.orgsOpen:
		b.WriteString(m.orgsPanel())
	}

	return b.String()
}

// keypairRows is an enrolled-key profile: its identity, and how to enrol.
func (m model) keypairRows(width int) string {
	env := m.env
	name, user := plugin.IdentityName(env), plugin.Username(env)
	var b strings.Builder
	b.WriteString("  " + cellPlain("identity", 14) + amber.Render(orNone(user)) + dim.Render("  "+orNone(name)) + "\n")
	b.WriteString("  " + cellPlain("key file", 14) + dim.Render(orNone(env.IdentityPath)) + "\n")
	b.WriteString("  " + cellPlain("tenant", 14) + orNone(env.Tenant) + "\n\n")
	b.WriteString(dim.Render("  This profile signs in with an enrolled key, not a sign-in. To enrol an identity:") + "\n")
	b.WriteString("    parley enroll <url>" + dim.Render("   (the link an admin or the console gives you)") + "\n")
	b.WriteString(dim.Render("  The identities enrolled here are on screen 4.") + "\n")
	return b.String()
}

// orgsPanel lists the organizations, * on the one in use.
func (m model) orgsPanel() string {
	if len(m.as.orgs) == 0 {
		return dim.Render("  this account is in no organization yet: parley org create \"<name>\", or parley org join <invitation>") + "\n"
	}

	var b strings.Builder
	b.WriteString(dim.Render("  ORGANIZATIONS · enter uses one · esc closes") + "\n")
	for i, o := range m.as.orgs {
		mark := "  "
		if o.Slug == m.env.Tenant {
			mark = amber.Render("* ")
		}

		line := mark + cellPlain(o.Slug, 24) + dim.Render(orgRole(o))
		if i == m.cursor {
			line = invert.Render("▶") + " " + line
		} else {
			line = "  " + line
		}

		b.WriteString("  " + line + "\n")
	}

	return b.String()
}

func orgRole(o plugin.Org) string {
	role := "member"
	switch {
	case o.Mapped:
		role = "through the identity provider"
	case o.IsAdmin:
		role = "admin"
	}

	if o.DisplayName != "" && o.DisplayName != o.Slug {
		return o.DisplayName + " · " + role
	}

	return role
}

// signInSummary is the sign-in in one line, from the token store's
// status (no network): never a token.
func signInSummary(env plugin.Env) string {
	st, err := plugin.SignInStatus(env)
	switch {
	case err != nil:
		return amber.Render("unreadable: " + err.Error())
	case !st.SignedIn:
		return amber.Render("no") + dim.Render(" · l signs in")
	}

	who := st.Username
	if who == "" {
		who = "subject " + st.Subject
	}

	until := "id_token expired " + widget.Ago(st.Expiry, time.Time{})
	if left := time.Until(st.Expiry).Round(time.Minute); left > 0 {
		until = fmt.Sprintf("id_token for %dh%02dm more", int(left.Hours()), int(left.Minutes())%60)
	}

	refresh := "no refresh token: sign in again when it expires"
	if st.CanRefresh {
		refresh = "refreshes unattended"
	}

	return green.Render("yes") + ", as " + amber.Render(who) + dim.Render(" · "+until+" · "+refresh)
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}

	return s
}

// oneLine is a command's output in one status line.
func oneLine(out string) string {
	var parts []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}

	return strings.Join(parts, " · ")
}

func indentBlock(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}

	return strings.Join(lines, "\n")
}
