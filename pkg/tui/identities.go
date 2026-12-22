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
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/quantumwake/statefs/pkg/identityfile"

	xansi "github.com/charmbracelet/x/ansi"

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
	Tenant    string // the organization it signs in to, when set
	Name      string // the identity's name; "" on a profile row
	Username  string // the statefs username it proves, when known locally
	Here      bool   // a row of the profile this TUI runs in
	Default   bool   // the profile this machine uses when nothing else chooses
	Acting    bool   // the identity this session acts as
	Viewing   bool   // the identity the CHANNELS screen shows now
	Missing   string // the profile in use cannot be used here: why, in a few words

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

	return idRow{Profile: name, Auth: auth, Directory: f.Directory, Tenant: f.Tenant}
}

// hereRows is this TUI's profile and what it can act as. A profile that
// cannot be used (a project file names one that this machine does not have)
// is one row that says so, under its own name.
func hereRows(base, viewer plugin.Env) []idRow {
	if p := base.Profile; p.Err != nil {
		name, why := p.Name, "cannot be used here: the Sign-in box says why"
		if name == "" {
			name = string(p.Source)
		}

		if errors.Is(p.Err, profile.ErrNotFound) {
			why = "asked for here, and not on this machine"
		}

		return []idRow{{Profile: name, Auth: "", Here: true, Missing: why}}
	}

	rows := []idRow{{Profile: base.Profile.Label(), Auth: plugin.AuthKind(base), Directory: base.Directory, Tenant: base.Profile.File.Tenant, Here: true}}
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

// identitiesPanel is the body of the Profiles box. The profiles are grouped
// under the directory each signs in to (most share one), one line each: its
// name, how it signs in, what it is here, and the live sessions that act as
// it, by name. The keys of the profile in use follow it, in words. cursor -1
// marks no row.
//
// Problem (the owner, 2026-12-22, on a machine with ten profiles): each
// profile took two lines, one of them its directory, every live session a
// line of its own, and a long name ran into the next column.
func identitiesPanel(rows []idRow, cursor int, width int, mach plugin.MachineView, me string) string {
	inner := boxInner(width)
	nw := 10
	for _, r := range rows {
		if r.Name == "" {
			nw = max(nw, len([]rune(r.Profile)))
		}
	}

	var b strings.Builder
	group := "\x00"
	for i, r := range rows {
		marker := "  "
		if i == cursor {
			marker = invert.Render("▶") + " "
		}

		if r.Name != "" {
			b.WriteString(marker + "      " + keyRowText(r) + "\n")
			continue
		}

		if g := dirGroup(r); g != group {
			group = g
			b.WriteString(g + "\n")
		}

		style := bright
		if r.Missing != "" {
			style = amber
		}

		head := marker + "  " + style.Render(fmt.Sprintf("%-*s", nw, r.Profile)) + "  " + dim.Render(fmt.Sprintf("%-5s", authWord(r.Auth))) + "  "
		var tags []string
		switch {
		case r.Missing != "":
			tags = append(tags, amber.Render(r.Missing))
		case r.Here:
			tags = append(tags, green.Render("in use here"))
		}

		if r.Default {
			tags = append(tags, green.Render("machine default"))
		}

		line := head + strings.Join(tags, dim.Render(" · "))
		if live := liveOf(mach, r.Profile); len(live) > 0 {
			if len(tags) > 0 {
				line += dim.Render(" · ")
			}

			line += liveNames(live, me, inner-xansi.StringWidth(line))
		}

		b.WriteString(line + "\n")
	}

	b.WriteString(dim.Render("  key: an enrolled key · login: a browser sign-in · ● its live sessions") + "\n")
	return b.String()
}

// dirGroup is the heading a profile row is listed under: its directory.
func dirGroup(r idRow) string {
	switch {
	case r.Missing != "":
		return amber.Render("asked for here")
	case r.Profile == profile.Legacy:
		return bright.Render("~/.statefs-ai") + dim.Render("  the layout from before profiles")
	case r.Directory == "":
		return dim.Render("no directory set")
	case strings.HasPrefix(r.Directory, "unreadable"):
		return amber.Render("its profile file cannot be read")
	}

	head := dim.Render("signs in to ") + bright.Render(hostOf(r.Directory))
	if r.Tenant != "" {
		head += dim.Render(" · organization ") + bright.Render(r.Tenant)
	}

	return head
}

// dirRank orders the groups: the profile asked for here first, then each
// directory, then a profile with none, one that cannot be read, legacy.
func dirRank(r idRow) string {
	switch {
	case r.Missing != "":
		return "0"
	case r.Profile == profile.Legacy:
		return "4"
	case strings.HasPrefix(r.Directory, "unreadable"):
		return "3"
	case r.Directory == "":
		return "2"
	}

	return "1" + hostOf(r.Directory) + "\x00" + r.Tenant
}

// groupRows orders rows by their directory heading, a profile's keys staying
// under it, and the profiles in their own order within a heading. The
// heading of the profile in use comes first, so the tab opens on it.
func groupRows(rows []idRow) []idRow {
	here := "\x00"
	for _, r := range rows {
		if r.Name == "" && r.Here {
			here = dirRank(r)
		}
	}

	rank := func(r idRow) string {
		if k := dirRank(r); k != here {
			return "1" + k
		}

		return "0"
	}

	var blocks [][]idRow
	for _, r := range rows {
		if r.Name == "" || len(blocks) == 0 {
			blocks = append(blocks, []idRow{r})
			continue
		}

		blocks[len(blocks)-1] = append(blocks[len(blocks)-1], r)
	}

	slices.SortStableFunc(blocks, func(a, b []idRow) int { return strings.Compare(rank(a[0]), rank(b[0])) })
	out := make([]idRow, 0, len(rows))
	for _, bl := range blocks {
		out = append(out, bl...)
	}

	return out
}

// keyRowText is a key of the profile in use, or its sign-in, in words.
func keyRowText(r idRow) string {
	style := dim
	if r.Acting || r.Viewing {
		style = bright
	}

	text := style.Render("key "+r.Name) + dim.Render(" · ") + r.Username
	if r.Name == "(sign-in)" {
		text = style.Render("signed in as ") + r.Username
	}

	switch {
	case r.Acting:
		text += dim.Render(" · ") + green.Render("this session acts as it")
	case r.Viewing:
		text += dim.Render(" · ") + amber.Render("the channels tab shows it")
	}

	return text
}

// liveNames are live sessions by name, in at most room columns: "● a, b +2".
func liveNames(live []plugin.LiveSession, me string, room int) string {
	var names []string
	unnamed := 0
	for _, s := range live {
		switch {
		case s.Handle == "":
			unnamed++
		case s.ID == me:
			names = append(names, s.Handle+" (this session)")
		default:
			names = append(names, s.Handle)
		}
	}

	if unnamed > 0 {
		names = append(names, fmt.Sprintf("%d with no name", unnamed))
	}

	out := green.Render("● ") + strings.Join(names, ", ")
	for n := len(names) - 1; n > 0 && xansi.StringWidth(out) > room; n-- {
		out = green.Render("● ") + strings.Join(names[:n], ", ") + dim.Render(fmt.Sprintf(" +%d", len(names)-n))
	}

	return out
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

	profTitle, profHint := "Profiles on this machine", "each signs in to one directory"
	profBody := identitiesPanel(m.ids, cursor, width, m.mach, me)
	prof := box(profTitle, profHint, profBody, width)
	sign := box("Sign-in · "+profileName(m.env.Profile), "the profile in use here", m.accountPanel(width), width)
	nameBox := box("Names", hint, strings.Join(names, "\n"), width)
	keys := box("What you can press", "", accountsKeys(), width)

	// The tab fits the terminal: bubbletea keeps the last lines of a view
	// that is too tall, and the tab bar and the ▶ row would be lost. The
	// keys always show, and so does the Sign-in box while it is in use. The
	// Profiles box is cut around ▶; what does not fit is named.
	room := m.height - 4 // the title and its rule, the status line and its rule
	if m.height <= 0 || lineCount(prof)+lineCount(sign)+lineCount(nameBox)+lineCount(keys) <= room {
		return strings.Join([]string{prof, sign, nameBox, keys}, "\n")
	}

	inUse := m.as.signIn != nil || m.as.confirm || m.as.orgsOpen
	left := room - lineCount(keys)
	if inUse {
		left -= lineCount(sign)
	}

	showSign, showNames := inUse, false
	if !inUse && lineCount(prof)+lineCount(sign) <= left-1 {
		showSign, left = true, left-lineCount(sign)
	}

	if lineCount(prof)+lineCount(nameBox) <= left-1 {
		showNames, left = true, left-lineCount(nameBox)
	}

	// The line that names what is not shown takes a line. With no room left
	// for a few profile rows, the Sign-in box is in use and has the place.
	note := !showSign || !showNames
	if note {
		left--
	}

	showProf := left-2 >= 3
	if !showProf && !note {
		note, left = true, left-1
	}

	var hidden []string
	if !showProf {
		hidden = append(hidden, "Profiles")
	}

	if !showSign {
		hidden = append(hidden, "Sign-in")
	}

	if !showNames {
		hidden = append(hidden, "Names")
	}

	parts := []string{}
	if showProf {
		lines := strings.Split(strings.TrimRight(profBody, "\n"), "\n")
		at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "▶") })
		parts = append(parts, box(profTitle, profHint, strings.Join(around(lines, at, left-2), "\n"), width))
	}
	if showSign {
		parts = append(parts, sign)
	}

	if showNames {
		parts = append(parts, nameBox)
	}

	if len(hidden) > 0 {
		parts = append(parts, xansi.Truncate(dim.Render("  not shown here: "+strings.Join(hidden, ", ")+". parley accounts shows all"), boxWidth(width), "…"))
	}

	return strings.Join(append(parts, keys), "\n")
}

// lineCount is how many lines s draws.
func lineCount(s string) int { return strings.Count(s, "\n") + 1 }

// around is at most n of lines, with line at among them: a line that says
// how many are above or below takes the place of the first or the last.
func around(lines []string, at, n int) []string {
	n = max(n, 3)
	if len(lines) <= n {
		return lines
	}

	at = min(max(at, 0), len(lines)-1)
	start := min(max(at-n/2, 0), len(lines)-n)
	// The line at is never the one that says "more".
	if start > 0 && at == start {
		start--
	}

	if start+n < len(lines) && at == start+n-1 {
		start++
	}

	out := slices.Clone(lines[start : start+n])
	if start > 0 {
		out[0] = dim.Render(fmt.Sprintf("  ↑ %d more", start+1))
	}

	if end := start + n; end < len(lines) {
		out[n-1] = dim.Render(fmt.Sprintf("  ↓ %d more", len(lines)-end+1))
	}

	return out
}

// accountsKeys are the keys of the ACCOUNTS tab, by what each acts on.
func accountsKeys() string {
	group := func(name string) string { return dim.Render(fmt.Sprintf("%-10s", name)) }
	return strings.Join([]string{
		group("under ▶") + keyLine([2]string{"enter", "open"}, [2]string{"l", "sign in"}, [2]string{"x", "put aside"}),
		group("") + keyLine([2]string{"u", "use for this machine"}, [2]string{"p", "use in this project"}),
		group("in use") + keyLine([2]string{"s", "sign out"}, [2]string{"o", "organizations"}),
		group("any") + keyLine([2]string{"w", "who your agents act as"}, [2]string{"n", "new profile"}),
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

// readAccounts reads the profiles of the ACCOUNTS tab again: local files,
// grouped by directory. The machine (its live sessions and names) is read
// off the loop (readMachine): it runs ps for each live session.
func (m model) readAccounts() model {
	m.ids = groupRows(identityRows(m.env, m.channelEnv()))
	return m
}

// machineNow reads the machine. Tests replace it.
var machineNow = plugin.Machine

// machineEvery is how often the ACCOUNTS tab reads the machine while it is
// in front.
const machineEvery = 10 * time.Second

// onceMachine is a reading that starts no loop: after r, or an action.
const onceMachine = -1

// machineMsg is the machine, read; gen is the loop that asked for it.
type machineMsg struct {
	mv  plugin.MachineView
	gen int
}

// machineDueMsg is the next reading of loop gen being due.
type machineDueMsg struct{ gen int }

// readMachine reads the machine in a command, never in Update.
func readMachine(gen int) tea.Cmd {
	return func() tea.Msg { return machineMsg{mv: machineNow(), gen: gen} }
}

// machineRead keeps the machine, and asks for the next reading of the
// current loop while the tab is in front.
func (m model) machineRead(msg machineMsg) (tea.Model, tea.Cmd) {
	m.mach = msg.mv
	if msg.gen != m.machGen || m.view != viewIdentities {
		return m, nil
	}

	gen := msg.gen
	return m, tea.Tick(machineEvery, func(time.Time) tea.Msg { return machineDueMsg{gen: gen} })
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
