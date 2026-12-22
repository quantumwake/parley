package tui

// identities.go — the ACCOUNTS tab: the profiles on this machine, the keys
// in the one in use, the live sessions of each, the sign-in of the one in use
// (account.go), the names, and the channels each key sees.
//
// Decision, 2026-12-04: the TUI shows this machine's identities and
// browses each identity's channels.
//
// A machine has two layers of "who": profiles (one installation each) and,
// inside a keypair profile, its enrolled identities; an oidc profile holds
// one sign-in instead. The screen lists every profile, and under the one
// this TUI runs in, its identities (or its sign-in).
//
// Choosing is browsing, never switching. Enter on an identity of this
// profile shows the CHANNELS screen as that identity, in this TUI only:
// no pin or default is written (reading may fill the route cache, keyed
// by identity, as any read does), so the session's and the machine's identity stay
// what `parley identity use` last made them, and the SESSIONS and SETTINGS
// screens keep acting as this session. Enter on another profile runs
// `parley --profile <name> tui` in this terminal and comes back here when
// it quits, so that profile is resolved by its own process (its fence,
// its files) rather than half-loaded into this one. Making a choice stick
// is a key of its own (u for the machine, p for the project), and it runs
// the CLI's command for it (run.go).
//
// Everything here is read from local files, like the rest of the command
// center: opening the screen never waits on the network.

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/tui/widget"
)

// idRow is one line of the ACCOUNTS tab: a profile, or one identity
// (or the sign-in) inside the profile this TUI runs in.
type idRow struct {
	Profile   string // the profile's label
	Auth      string // keypair or oidc
	Directory string
	Name      string // the identity's name; "" on a profile row
	Username  string // the statefs username it proves, when known locally
	Here      bool   // a row of the profile this TUI runs in
	Default   bool   // the profile this machine uses when nothing else chooses
	Acting    bool   // the identity this session acts as
	Viewing   bool   // the identity the CHANNELS screen shows now

	id *plugin.LocalIdentity // an identity of this profile: enter browses as it
}

// identityRows lists every profile on the machine, the one this TUI runs
// in expanded into its identities. base is the session's own env, viewer
// the one the CHANNELS screen browses as.
func identityRows(base, viewer plugin.Env) []idRow {
	here := base.Profile.Label()
	names := profile.List()
	// The layout from before profiles means nothing to a person who never
	// had it: it is listed only when a key is in it, or when it is in use.
	if here == profile.Legacy || hasKey(identityfile.DefaultPath()) {
		names = append([]string{profile.Legacy}, names...)
	}

	def := defaultProfile()
	var rows []idRow
	found := false
	for _, name := range names {
		if name != here {
			row := otherProfileRow(name)
			row.Default = name == def
			rows = append(rows, row)
			continue
		}

		found = true
		mine := hereRows(base, viewer)
		mine[0].Default = name == def
		rows = append(rows, mine...)
	}

	// A profile that could not be resolved is in no list, but it is still
	// the one this TUI runs in: show it first, refused as it is.
	if !found {
		rows = append(hereRows(base, viewer), rows...)
	}

	return rows
}

// otherProfileRow is a profile this TUI does not run in: read from its
// profile.json only, never signed in to.
func otherProfileRow(name string) idRow {
	if name == profile.Legacy {
		return idRow{Profile: name, Auth: profile.AuthKeypair, Directory: "~/.statefs-ai (the pre-profile layout)"}
	}

	f, _, err := profile.Load(name)
	if err != nil {
		return idRow{Profile: name, Auth: "?", Directory: "unreadable: " + err.Error()}
	}

	auth := profile.AuthKeypair
	if f.UsesOIDC() {
		auth = profile.AuthOIDC
	}

	return idRow{Profile: name, Auth: auth, Directory: f.Directory}
}

// hereRows is this TUI's profile and what it can act as.
func hereRows(base, viewer plugin.Env) []idRow {
	rows := []idRow{{Profile: base.Profile.Label(), Auth: plugin.AuthKind(base), Directory: base.Directory, Here: true}}
	if plugin.UsesOIDC(base) {
		return append(rows, signInRow(base))
	}

	viewing := plugin.IdentityName(viewer)
	for _, id := range plugin.Identities(base.IdentityPath) {
		id := id
		rows = append(rows, idRow{
			Profile: base.Profile.Label(), Auth: profile.AuthKeypair, Directory: id.Directory,
			Name: id.Name, Username: id.Username, Here: true,
			Acting: id.Current, Viewing: id.Name == viewing, id: &id,
		})
	}

	return rows
}

// signInRow is an oidc profile's one sign-in, from its token store (no
// network): the account it is signed in as, or that it is not.
func signInRow(base plugin.Env) idRow {
	row := idRow{Profile: base.Profile.Label(), Auth: profile.AuthOIDC, Directory: base.Directory, Name: "(sign-in)", Here: true, Acting: true, Viewing: true}
	st, err := plugin.SignInStatus(base)
	switch {
	case err != nil:
		row.Username = "unreadable"
	case !st.SignedIn:
		row.Username = "not signed in (l)"
	case st.Username != "":
		row.Username = st.Username
	default:
		row.Username = "subject " + st.Subject
	}

	return row
}

// defaultProfile is the machine's default, "" when there is none.
func defaultProfile() string {
	b, err := os.ReadFile(profile.DefaultPinPath())
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(b))
}

// identitiesPanel is the body of the Profiles box: each profile, the keys of
// the one in use, and under each profile the live sessions that act as it
// (from mach). cursor -1 marks no row.
func identitiesPanel(rows []idRow, cursor int, width int, mach plugin.MachineView, me string) string {
	var b strings.Builder
	b.WriteString(dim.Render("    "+cellPlain("", 3)+cellPlain("PROFILE · KEY", 26)+cellPlain("SIGN-IN", 9)+"IN USE · WHO") + "\n")
	for i, r := range rows {
		marker := "  "
		if i == cursor {
			marker = invert.Render("▶ ")
		}

		b.WriteString(marker + "  " + cell(amber, marks(r), 3) + identityCells(r) + "\n")
		if r.Name == "" && r.Directory != "" {
			b.WriteString("       " + dim.Render(hostOf(r.Directory)+" (its directory)") + "\n")
		}

		if i+1 < len(rows) && rows[i+1].Profile == r.Profile {
			continue
		}

		for _, ls := range liveOf(mach, r.Profile) {
			b.WriteString("         " + liveLine(ls, me) + "\n")
		}
	}

	b.WriteString(dim.Render("  * this session acts as it · › the channels tab shows it · ● a live session") + "\n")
	return b.String()
}

// liveOf are the live sessions that act as a key of the profile name.
func liveOf(mach plugin.MachineView, name string) []plugin.LiveSession {
	var out []plugin.LiveSession
	for _, pv := range mach.Profiles {
		if pv.Name != name {
			continue
		}

		for _, iv := range pv.Identities {
			out = append(out, iv.Sessions...)
		}
	}

	return out
}

// accountsScreen is the ACCOUNTS tab: the profiles, the sign-in of the one in
// use here, the names, and the keys, each in its own box.
func (m model) accountsScreen(width int) string {
	me := plugin.AgentSessionFromEnv()
	cursor := m.cursor
	if m.as.orgsOpen {
		cursor = -1 // the cursor is on the organizations
	}

	hint, names := namesParts(m.mach, me)
	if len(names) == 0 {
		names = []string{dim.Render("  " + hint)}
		hint = ""
	}

	return strings.Join([]string{
		box("Profiles on this machine", "each signs in to one directory", identitiesPanel(m.ids, cursor, width, m.mach, me), width),
		box("Sign-in · "+m.env.Profile.Label(), "the profile in use here", m.accountPanel(width), width),
		box("Names", hint, strings.Join(names, "\n"), width),
		box("Keys", "on the profile under ▶", accountsKeys(), width),
	}, "\n")
}

// accountsKeys are the keys of the ACCOUNTS tab.
func accountsKeys() string {
	return strings.Join([]string{
		keyLine([2]string{"enter", "open, or see a key's channels"}, [2]string{"n", "new profile"}, [2]string{"x", "put aside"}),
		keyLine([2]string{"l", "sign in"}, [2]string{"s", "sign out"}, [2]string{"o", "organizations"}, [2]string{"w", "who your agents act as"}),
		keyLine([2]string{"u", "use for this machine"}, [2]string{"p", "use in this project"}),
	}, "\n")
}

// accountsKey is a key of the ACCOUNTS tab; ok is false for a key that the
// tab leaves to the global ones. A sign-in that runs, a question and the
// organizations take their keys first.
func (m model) accountsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd, bool) {
	running := m.as.signIn != nil && m.as.signIn.panel.State <= widget.SignInWaiting
	closing := (m.as.orgsOpen || m.as.signIn != nil) && msg.Type == tea.KeyEsc
	if running || m.as.confirm || closing || (m.as.orgsOpen && msg.Type == tea.KeyEnter) {
		next, cmd, ok := m.accountKey(msg)
		if nm, isModel := next.(model); isModel && closing {
			nm.cursor = 0
			next = nm
		}

		return next, cmd, ok
	}

	key := msg.String()
	switch key {
	case "s":
		m.flash, m.err = "", ""
		if !plugin.UsesOIDC(m.env) {
			m.flash = m.env.Profile.Label() + " signs in with a key: there is no sign-in to forget"
			return m, nil, true
		}

		m.as.confirm, m.as.signIn, m.as.orgsOpen = true, nil, false
		return m, nil, true
	case "o":
		if !plugin.UsesOIDC(m.env) {
			m.flash = "organizations come with a sign-in, and " + m.env.Profile.Label() + " has keys"
			return m, nil, true
		}

		next, cmd := m.loadOrgs()
		return next, cmd, true
	case "w":
		m.flash, m.err = "", ""
		return m, m.runner()(profilesID, []string{"accounts", "guide", "who"}, nil, true), true
	case "l":
		// The profile in use signs in here, with the address and code in
		// the Sign-in box; another profile signs in with its own steps.
		if m.cursor < len(m.ids) && m.ids[m.cursor].Here && plugin.UsesOIDC(m.env) && m.acct.Login != nil {
			next, cmd := m.startSignIn()
			return next, cmd, true
		}
	}

	if m.as.orgsOpen {
		return m, nil, false // j and k move on the organizations
	}

	return m.profileKey(key)
}

// readAccounts reads the ACCOUNTS tab again: the profiles and the machine.
func (m model) readAccounts() model {
	m.ids = identityRows(m.env, m.channelEnv())
	m.mach = plugin.Machine()
	return m
}

// authWord is a profile's way to sign in, in a person's words.
func authWord(auth string) string {
	switch auth {
	case profile.AuthOIDC:
		return "login"
	case profile.AuthKeypair:
		return "key"
	}

	return auth
}

// identityCells is a row's columns after the marks: a profile row names
// the profile, a key's row is indented under it.
func identityCells(r idRow) string {
	if r.Name == "" {
		style, tag := dim, ""
		if r.Here {
			style, tag = bright, "in use"
		}

		if r.Default {
			tag = strings.TrimPrefix(tag+", default", ", ")
		}

		return cell(style, r.Profile, 26) + cell(dim, authWord(r.Auth), 9) + green.Render(tag)
	}

	style := bright
	if r.Acting || r.Viewing {
		style = amber
	}

	return cell(style, "  "+r.Name, 26) + cell(dim, "", 9) + style.Render(r.Username)
}

const profilesID = "profiles"

// profileKey is a key of the ACCOUNTS tab; ok is false for a key that the
// screen leaves to the global ones.
func (m model) profileKey(key string) (tea.Model, tea.Cmd, bool) {
	if key == "n" {
		return m.newProfile(false), nil, true
	}

	if !slices.Contains([]string{"l", "u", "p", "x"}, key) || m.cursor >= len(m.ids) {
		return m, nil, false
	}

	r := m.ids[m.cursor]
	m.flash, m.err = "", ""
	switch key {
	case "l":
		next, cmd := m.signInTo(r)
		return next, cmd, true
	case "x":
		if r.Here {
			m.flash = r.Profile + " is the one open here; open another profile first"
			return m, nil, true
		}

		m.aside = r.Profile
		return m, nil, true
	}

	args := []string{"profile", "use", r.Profile}
	if key == "p" {
		args = append(args, "--project")
	}

	return m, m.runner()(profilesID, args, nil, false), true
}

// asideKey answers "put this profile aside?".
func (m model) asideKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	name := m.aside
	m.aside = ""
	if msg.String() != "y" {
		m.flash = "nothing changed"
		return m, nil
	}

	return m, m.runner()(profilesID, m.asProfile([]string{"profile", "remove", name, "--yes"}), nil, false)
}

// profileRan says what a command of this screen answered.
func (m model) profileRan(msg ranMsg) (tea.Model, tea.Cmd) {
	m = m.readAccounts()
	m.cursor = max(min(m.cursor, len(m.ids)-1), 0)
	if msg.err != nil {
		m.err = oneLine(msg.out)
		if m.err == "" {
			m.err = msg.err.Error()
		}

		return m, nil
	}

	if !HasProfile(m.env) {
		m = m.reloaded() // the one just chosen
		m = m.readAccounts()
	}

	m.flash = firstLine(msg.out)
	return m, nil
}

// marks is "*" for the identity this session acts as and "›" for the one
// the channels screen shows; both when they are the same.
func marks(r idRow) string {
	m := ""
	if r.Acting {
		m += "*"
	}

	if r.Viewing {
		m += "›"
	}

	return m
}

// profileExitMsg is a child `parley --profile <name> tui` having quit.
type profileExitMsg struct {
	name string
	err  error
}

// profileTUI is the command enter on another profile runs: the same
// parley, that profile for this one command (--profile), no pin written.
func profileTUI(self, name string) *exec.Cmd {
	return exec.Command(self, "--profile", name, "tui")
}

// identityEnter acts on the row under the cursor on the ACCOUNTS tab.
func (m model) identityEnter() (tea.Model, tea.Cmd) {
	if m.cursor < 0 || m.cursor >= len(m.ids) {
		return m, nil
	}

	r := m.ids[m.cursor]
	switch {
	case !r.Here:
		return m.openProfile(r.Profile)
	case r.id != nil:
		next := m.browseAs(*r.id)
		return next, loadList(next.channelEnv())
	case r.Name != "":
		// The oidc sign-in is the session's own identity.
		m.viewer = nil
		m.view, m.cursor, m.rows = viewList, 0, nil
		m.flash = "channels as this profile's sign-in"
		return m, loadList(m.channelEnv())
	}

	m.flash = "this TUI runs in profile " + r.Profile + "; enter on one of its identities to see its channels"
	return m, nil
}

// browseAs points the CHANNELS screen at id, in this TUI only.
func (m model) browseAs(id plugin.LocalIdentity) model {
	m.view, m.cursor, m.rows = viewList, 0, nil
	if id.Current {
		m.viewer = nil
		m.flash = "channels as " + id.Name + ", this session's identity"
		return m
	}

	env := m.env.WithIdentity(id)
	m.viewer = &env
	m.flash = "channels as " + id.Name + " (" + id.Username + "), in this TUI only; parley identity use " + id.Name + " keeps it"
	return m
}

// openProfile runs that profile's own TUI in this terminal.
func (m model) openProfile(name string) (tea.Model, tea.Cmd) {
	self := m.env.Self
	if self == "" {
		self, _ = os.Executable()
	}

	if self == "" {
		m.flash = fmt.Sprintf("cannot find this parley to run; use parley --profile %s tui", name)
		return m, nil
	}

	return m, tea.Exec(&held{Cmd: profileTUI(self, name)}, func(err error) tea.Msg { return profileExitMsg{name: name, err: err} })
}

// channelEnv is the env the CHANNELS and stream screens read as: the
// identity chosen on the ACCOUNTS tab, else the session's own.
func (m model) channelEnv() plugin.Env {
	if m.viewer != nil {
		return *m.viewer
	}

	return m.env
}

// viewingAs names the browsed identity for the title bar, "" when the
// channels screen reads as the session's own.
func (m model) viewingAs() string {
	if m.viewer == nil {
		return ""
	}

	return plugin.IdentityName(*m.viewer)
}
