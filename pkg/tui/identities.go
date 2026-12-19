package tui

// identities.go — the PROFILES screen: the profiles on this machine, the
// keys in the one in use, and the channels each key sees.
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
// what `parley identity use` last made them, and the SEATS and CONTROLS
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
)

// idRow is one line of the PROFILES screen: a profile, or one identity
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

// identitiesPanel draws the PROFILES screen.
func identitiesPanel(rows []idRow, cursor int, width int) string {
	var b strings.Builder
	b.WriteString(bright.Render("PROFILES ON THIS MACHINE") + dim.Render("  a profile is one statefs, and how you sign in to it") + "\n")
	b.WriteString(rule.Render(strings.Repeat("─", max(20, min(width, 110)))) + "\n")
	b.WriteString(dim.Render("    "+cellPlain("", 3)+cellPlain("PROFILE", 26)+cellPlain("SIGN-IN", 9)+cellPlain("WHO", 26)+"DIRECTORY") + "\n")

	for i, r := range rows {
		marker := "  "
		if i == cursor {
			marker = invert.Render("▶ ")
		}

		b.WriteString(marker + "  " + cell(amber, marks(r), 3) + identityCells(r) + "\n")
	}

	b.WriteString("\n" + amber.Render("  n") + "  make a new profile" + dim.Render("   ·   ") + amber.Render("enter") + "  open the one under the cursor\n")
	b.WriteString(amber.Render("  l") + "  sign in to it" + dim.Render("        ·   ") + amber.Render("u") + "  use it for everything on this machine\n")
	b.WriteString(amber.Render("  p") + "  use it in this project" + dim.Render(" · ") + amber.Render("x") + "  put it aside\n")
	b.WriteString("\n" + dim.Render("  * this session acts as it · › the channels screen shows it · a key opens in this TUI only") + "\n")
	return b.String()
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

		return cell(style, r.Profile, 26) + cell(dim, authWord(r.Auth), 9) + cell(green, tag, 26) + dim.Render(r.Directory)
	}

	style := bright
	if r.Acting || r.Viewing {
		style = amber
	}

	return cell(style, "  "+r.Name, 26) + cell(dim, "", 9) + cell(style, r.Username, 26) + dim.Render(r.Directory)
}

const profilesID = "profiles"

// profileKey is a key of the PROFILES screen; ok is false for a key that the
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
	m.ids = identityRows(m.env, m.channelEnv())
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
		m.ids = identityRows(m.env, m.channelEnv())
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

// identityEnter acts on the row under the cursor on the PROFILES screen.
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
// identity chosen on the PROFILES screen, else the session's own.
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
