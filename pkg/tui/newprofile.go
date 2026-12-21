package tui

// newprofile.go makes a profile by asking: which statefs, how to sign in,
// and a name. It opens by itself when this machine has no profile yet, and
// with n on the PROFILES screen.
//
// Every question comes before the first change, and the last screen says
// what will happen and the commands that do the same. Then the TUI runs
// those commands (run.go), so this file has no sign-in and no profile rule
// of its own; what it checks while asking comes from cmd/parley (Setup).

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// Setup is what the questions need from cmd/parley: the checks that
// `parley setup` makes, and the help of a command.
type Setup struct {
	Directory      string                              // the statefs.io directory
	CheckDirectory func(url string) error              // may this directory be used
	CheckEnrollURL func(url, directory string) error   // is this an enrollment URL for it
	CheckAgentName func(name string) error             // can an agent, and its profile, have this name
	Name           func(directory, auth string) string // a free name for a new profile
	Have           func(directory, auth string) string // a profile that has both already, or ""
	Help           func(command string) string         // the help lines of a command
}

// step is one question, or what comes after them.
type step int

const (
	stepWhere step = iota
	stepDirectory
	stepSignIn
	stepURL
	stepName
	stepPlace
	stepOnFor
	stepReview
	stepRunning
	stepFailed
	stepDone
)

// The answers of stepSignIn, stepPlace and stepOnFor, by position.
const (
	signAgent = iota
	signAttach
	signLogin
	signKey
	signLater
)

const (
	placeProject = iota
	placeTerminal
	placeMachine // only the person can choose it
	placeNowhere // not on a first run
)

const (
	onAll = iota
	onProjects
	onSessions
)

// action is one command of the plan.
type action struct {
	says     string // while it runs
	args     []string
	env      []string
	terminal bool
}

// wizard is the questions while they are open.
type wizard struct {
	first    bool   // the machine has no profile: this is the welcome
	existing string // sign in to this profile; the questions are about it only
	step     step
	back     []step
	cursor   int
	input    textinput.Model
	note     string // why an answer was not taken

	directory  string
	signIn     int
	enrollURL  string // a secret: never drawn
	name       string
	person     string // the profile that makes the agent; "" when no agent is made
	havePerson bool   // this machine has it already
	place      int
	onFor      int

	plan []action
	at   int    // the action that runs, or that failed
	said string // what the last action answered
}

const wizardID = "wizard"

type option struct{ label, note, closed string }

func (w wizard) options() []option {
	switch w.step {
	case stepWhere:
		return []option{
			{label: "statefs.io", note: "the hosted one; choose this when you are not sure"},
			{label: "My organization's own statefs", note: "you need the address of its directory"},
			{label: "statefs.ai", closed: "not available yet"},
		}
	case stepSignIn:
		return []option{
			{label: "Log in, then make a new agent", note: "it has its own seat and key, and it is tied to you"},
			{label: "Log in, then use an agent I already have", note: "parley shows your agents after the login"},
			{label: "Log in as myself", note: "opens your browser; agents here act with your own account"},
			{label: "Use an enrollment URL", note: "from your organization's admin"},
			{label: "Later", note: "make the profile now, sign in another time"},
		}
	case stepPlace:
		return w.places()
	case stepOnFor:
		return []option{
			{label: "All agent sessions on this machine"},
			{label: "Only in projects I turn on"},
			{label: "Only in sessions I turn on"},
		}
	}

	return nil
}

// places are the three answers of `parley login`, in the same words.
func (w wizard) places() []option {
	dir, home := w.projectDir()
	project := option{label: "This project: " + dir, note: "it is used again next time"}
	if home || dir == "" {
		project = option{label: "One project", closed: "not possible here; for this, start parley tui in the project"}
	}

	terminal := option{label: "This terminal session only", note: "the choice ends with the session"}
	if _, ok := plugin.ThisTerminal(); !ok {
		terminal.closed = "not possible here; parley cannot tell which terminal this is"
	}

	out := []option{project, terminal, {label: "All agents on this machine", note: "it becomes the default"}}
	if !w.first {
		out = append(out, option{label: "Nowhere yet", note: "choose it later, on the PROFILES screen"})
	}

	return out
}

// projectDir is where the commands of the plan put the choice: the agent
// commands take the root of the repository, `profile use` this directory.
// home is true for the home directory, which is no project.
func (w wizard) projectDir() (dir string, home bool) {
	dir, err := os.Getwd()
	if err != nil {
		return "", false
	}

	if w.person != "" {
		dir = profile.PinDir(dir)
	}

	h, err := os.UserHomeDir()
	if err != nil {
		return dir, false
	}

	a, aerr := os.Stat(dir)
	b, berr := os.Stat(h)
	return dir, aerr == nil && berr == nil && os.SameFile(a, b)
}

// placeFlag is the answer as a flag. The machine has none in `profile use`.
func (w wizard) placeFlag() []string {
	switch w.place {
	case placeProject:
		return []string{"--project"}
	case placeTerminal:
		return []string{"--session"}
	case placeMachine:
		if w.person != "" {
			return []string{"--default"}
		}
	}

	return nil
}

func (w wizard) placeSays() string {
	switch w.place {
	case placeProject:
		dir, _ := w.projectDir()
		if profile.IsMainCheckout(dir) {
			return "use it in " + dir + ", and in its worktrees from their next command"
		}

		return "use it in " + dir
	case placeTerminal:
		return "use it for the agents that you start in this terminal, until you close it"
	case placeMachine:
		says := "use it for all agents on this machine, as the default"
		if now, err := profile.Select(profile.Inputs{}); err == nil && !now.Legacy() {
			says += ". The default is " + now.Name + " now"
		}

		return says
	}

	return "not use it anywhere yet"
}

func (w wizard) auth() string {
	if w.signIn == signKey || w.signIn == signAgent || w.signIn == signAttach {
		return profile.AuthKeypair
	}

	return profile.AuthOIDC
}

// firstRun is true on a machine where parley has nothing to act with: no
// profile, and no key from before profiles.
func firstRun(env plugin.Env) bool {
	if env.Profile.Err != nil || env.Profile.Named() || len(profile.List()) > 0 {
		return false
	}

	return !hasKey(env.IdentityPath)
}

// HasProfile is true when env acts for a profile: a named one, or the layout
// from before profiles with a key in it.
func HasProfile(env plugin.Env) bool {
	return env.Profile.Err == nil && (env.Profile.Named() || hasKey(env.IdentityPath))
}

func hasKey(path string) bool {
	if path == "" {
		return false
	}

	_, err := os.Stat(path)
	return err == nil
}

// newProfile opens the questions.
func (m model) newProfile(first bool) model {
	if m.setup.CheckDirectory == nil {
		m.flash = "run parley setup to make a profile"
		return m
	}

	// An agent can have a terminal. These questions are not for it.
	if host := plugin.AgentHost(); host != "" {
		m.view, m.flash = viewIdentities, "this is an agent session ("+host+"): a person makes a profile, with parley tui in their own terminal"
		return m
	}

	m.wiz = &wizard{first: first}
	m.view, m.flash, m.err = viewIdentities, "", ""
	return m
}

// signInTo opens the one question a key profile needs, or signs in.
func (m model) signInTo(r idRow) (tea.Model, tea.Cmd) {
	w := wizard{existing: r.Profile, name: r.Profile, directory: r.Directory}
	if r.Auth == profile.AuthOIDC {
		w.signIn = signLogin
		return m.runPlan(w)
	}

	if m.setup.CheckEnrollURL == nil {
		m.flash = "run parley enroll in a terminal"
		return m, nil
	}

	if r.Profile == profile.Legacy {
		w.directory = ""
	}

	w.signIn = signKey
	m.wiz = w.ask(stepURL)
	return m, textinput.Blink
}

// ask goes to a question that takes text.
func (w wizard) ask(s step) *wizard {
	w.step, w.note, w.cursor = s, "", 0
	w.input = textinput.New()
	w.input.Prompt = "> "
	switch s {
	case stepDirectory:
		w.input.Placeholder = "https://directory.example.com"
		w.input.SetValue(w.directory)
	case stepURL:
		w.input.Placeholder = "paste it here"
		w.input.EchoMode = textinput.EchoPassword
	case stepName:
		w.input.SetValue(w.name)
	}

	w.input.CursorEnd()
	w.input.Focus()
	return &w
}

// to goes to the next question, and remembers this one for esc.
func (w wizard) to(s step) *wizard {
	w.back = append(append([]step(nil), w.back...), w.step)
	if s == stepDirectory || s == stepURL || s == stepName {
		return w.ask(s)
	}

	w.step, w.note, w.cursor = s, "", 0
	return &w
}

func (m model) wizardKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	w := *m.wiz
	if msg.Type == tea.KeyCtrlC {
		return m, tea.Quit
	}

	if msg.Type == tea.KeyEsc && w.step != stepRunning {
		return m.wizardBack(w), nil
	}

	switch w.step {
	case stepRunning:
		return m, nil
	case stepDirectory, stepURL, stepName:
		if msg.Type == tea.KeyEnter {
			m.wiz = m.answerText(w, strings.TrimSpace(w.input.Value()))
			if m.wiz.step == stepReview && w.existing != "" {
				return m.runPlan(*m.wiz)
			}

			return m, nil
		}

		var cmd tea.Cmd
		w.input, cmd = w.input.Update(msg)
		w.note = ""
		m.wiz = &w
		return m, cmd
	case stepReview:
		if msg.Type == tea.KeyEnter {
			return m.runPlan(w)
		}

		return m, nil
	case stepFailed:
		if msg.Type == tea.KeyEnter {
			return m.runAction(w)
		}

		return m, nil
	case stepDone:
		if msg.Type == tea.KeyEnter {
			return m.wizardFinish(w)
		}

		return m, nil
	}

	return m.choiceKey(w, msg), nil
}

// choiceKey is a key on a question with a list of answers.
func (m model) choiceKey(w wizard, msg tea.KeyMsg) model {
	opts := w.options()
	pick := -1
	switch key := msg.String(); key {
	case "up", "k":
		w.cursor = max(w.cursor-1, 0)
	case "down", "j":
		w.cursor = min(w.cursor+1, len(opts)-1)
	case "enter":
		pick = w.cursor
	default:
		if len(key) == 1 && key[0] >= '1' && int(key[0]-'1') < len(opts) {
			pick = int(key[0] - '1')
		}
	}

	m.wiz = &w
	if pick < 0 {
		return m
	}

	w.cursor = pick
	if opts[pick].closed != "" {
		w.note = opts[pick].label + " is " + opts[pick].closed + "."
		return m
	}

	m.wiz = m.answerChoice(w, pick)
	return m
}

func (m model) answerChoice(w wizard, pick int) *wizard {
	switch w.step {
	case stepWhere:
		if pick == 1 {
			if w.directory == m.setup.Directory {
				w.directory = ""
			}

			return w.to(stepDirectory)
		}

		w.directory = m.setup.Directory
		return w.to(stepSignIn)
	case stepSignIn:
		w.signIn = pick
		if pick == signKey {
			return w.to(stepURL)
		}

		w.person, w.havePerson = "", false
		if pick == signAgent || pick == signAttach {
			return m.askAgent(w)
		}

		w.name = m.setup.Name(w.directory, w.auth())
		return w.to(stepName)
	case stepPlace:
		w.place = pick
		if w.first {
			return w.to(stepOnFor)
		}
	case stepOnFor:
		w.onFor = pick
	}

	return w.to(stepReview)
}

// askAgent asks for the agent's name. The person signs in to the profile
// that this machine has for the directory, or to a new one.
func (m model) askAgent(w wizard) *wizard {
	if w.person = m.setup.Have(w.directory, profile.AuthOIDC); w.person != "" {
		w.havePerson = true
	} else {
		w.person = m.setup.Name(w.directory, profile.AuthOIDC)
	}

	w.name = "my-agents"
	for n := 2; freeName(w.name) != nil; n++ {
		w.name = fmt.Sprintf("my-agents-%d", n)
	}

	return w.to(stepName)
}

func (m model) answerText(w wizard, s string) *wizard {
	if err := m.checkText(w, s); err != nil {
		w.note = err.Error()
		return &w
	}

	switch w.step {
	case stepDirectory:
		w.directory = strings.TrimRight(s, "/")
		return w.to(stepSignIn)
	case stepURL:
		w.enrollURL = s
		if w.existing != "" {
			return w.to(stepReview)
		}

		w.name = m.setup.Name(w.directory, w.auth())
		return w.to(stepName)
	}

	w.name = s
	if w.signIn != signLater {
		return w.to(stepPlace)
	}

	w.place = placeNowhere // it cannot act before its sign-in
	if w.first {
		return w.to(stepOnFor)
	}

	return w.to(stepReview)
}

// checkText says why a typed answer cannot be taken.
func (m model) checkText(w wizard, s string) error {
	switch {
	case w.step == stepDirectory:
		return m.setup.CheckDirectory(s)
	case w.step == stepURL && s == "":
		return errors.New("paste the enrollment URL that your admin sent you")
	case w.step == stepURL:
		return m.setup.CheckEnrollURL(s, w.directory)
	case w.person != "" && s == w.person:
		return fmt.Errorf("%s is the profile you sign in with; give the agents another name", s)
	case w.person != "":
		return m.setup.CheckAgentName(s)
	}

	return freeName(s)
}

func freeName(name string) error {
	if name == "" {
		return errors.New("give the profile a name")
	}

	if err := profile.ValidName(name); err != nil {
		return err
	}

	if _, err := os.Stat(profile.PathsFor(name).Config); err == nil || name == profile.Legacy {
		return fmt.Errorf("%s is taken; choose another name", name)
	}

	return nil
}

// wizardBack is esc: the question before, or out.
func (m model) wizardBack(w wizard) model {
	if n := len(w.back); n > 0 && w.step < stepRunning {
		s := w.back[n-1]
		w.back = w.back[:n-1]
		if s == stepDirectory || s == stepURL || s == stepName {
			m.wiz = w.ask(s)
			return m
		}

		w.step, w.note, w.cursor = s, "", 0
		m.wiz = &w
		return m
	}

	m.wiz = nil
	m.ids = identityRows(m.env, m.channelEnv())
	if w.step == stepFailed {
		m.flash = "profile " + w.name + " is not signed in; l on it tries again"
		if w.person != "" {
			m.flash = "the agent for " + w.name + " is not ready; n tries again"
		}
	}

	return m
}

// actions is the plan as commands. Where parley is on comes first, so no
// session is recorded that the person did not choose.
func (w wizard) actions() []action {
	var out []action
	if w.first {
		on := "off"
		if w.onFor == onAll {
			on = "on"
		}

		out = append(out, action{says: "setting where parley is on", args: []string{"scope", on}},
			action{says: "adding parley to your agent CLIs", args: []string{"setup", "auto"}})
	}

	if w.person != "" {
		return append(out, w.agentActions()...)
	}

	if w.existing == "" {
		args := []string{"profile", "create", w.name, "--directory", w.directory, "--auth", w.auth()}
		out = append(out, action{says: "making the profile", args: args})
	}

	as := []string{"--profile", w.name}
	switch w.signIn {
	case signLogin:
		out = append(out, action{says: "signing in", args: append(as, "login", "--no-guide"), terminal: true})
	case signKey:
		out = append(out, action{says: "enrolling the key", args: append(as, "enroll"), env: []string{"PARLEY_ENROLL_URL=" + w.enrollURL}, terminal: true})
	}

	if w.existing == "" && w.place != placeNowhere {
		out = append(out, action{says: "putting the profile to use", args: append([]string{"profile", "use", w.name}, w.placeFlag()...)})
	}

	if w.signIn != signLater {
		out = append(out, action{says: "checking who you are", args: []string{"--profile", w.name, "whoami"}})
	}

	return out
}

// agentActions signs the person in and lets them make the agent. Only the
// agent is put to use: the person did not choose their own account for that.
func (w wizard) agentActions() []action {
	var out []action
	use := w.placeFlag()
	if !w.havePerson {
		args := []string{"profile", "create", w.person, "--directory", w.directory, "--auth", profile.AuthOIDC}
		out = append(out, action{says: "making your profile", args: args})
	}

	seat := action{says: "making the agent", args: append([]string{"--profile", w.person, "agent", "create", w.name}, use...), terminal: true}
	if w.signIn == signAttach {
		seat = action{says: "choosing the agent", args: append([]string{"--profile", w.person, "agent", "attach", "--as", w.name}, use...), terminal: true}
	}

	return append(out,
		action{says: "signing in", args: []string{"--profile", w.person, "login", "--no-guide"}, terminal: true},
		seat,
		action{says: "checking who the agent is", args: []string{"--profile", w.name, "whoami"}})
}

func (m model) runPlan(w wizard) (tea.Model, tea.Cmd) {
	w.plan, w.at, w.back = w.actions(), 0, nil
	return m.runAction(w)
}

func (m model) runAction(w wizard) (tea.Model, tea.Cmd) {
	w.step, w.said = stepRunning, ""
	m.wiz = &w
	a := w.plan[w.at]
	return m, m.runner()(wizardID, a.args, a.env, a.terminal)
}

// wizardRan takes the answer of one action and starts the next one.
func (m model) wizardRan(msg ranMsg) (tea.Model, tea.Cmd) {
	if m.wiz == nil || m.wiz.step != stepRunning {
		return m, nil
	}

	w := *m.wiz
	w.said = strings.TrimSpace(msg.out)
	if msg.err != nil {
		w.step = stepFailed
		if w.said == "" {
			w.said = msg.err.Error()
		}

		m.wiz = &w
		return m, nil
	}

	if w.at+1 < len(w.plan) {
		w.at++
		return m.runAction(w)
	}

	w.step, w.enrollURL, w.plan = stepDone, "", nil
	m.wiz = &w
	m.ids = identityRows(m.env, m.channelEnv())
	return m, nil
}

// wizardFinish opens the profile. A first run has nothing to come back to.
func (m model) wizardFinish(w wizard) (tea.Model, tea.Cmd) {
	m.wiz, m.leaving = nil, w.first
	if w.name == m.env.Profile.Label() {
		m = m.reloaded()
		m.ids = identityRows(m.env, m.channelEnv())
		return m, loadList(m.channelEnv())
	}

	return m.openProfile(w.name)
}

// wizardView draws the question in front.
func (m model) wizardView(width int) string {
	w := *m.wiz
	var b strings.Builder
	line := func(s string) { b.WriteString(xansi.Wordwrap(s, max(width, 20), "") + "\n") }
	title := "NEW PROFILE"
	if w.existing != "" {
		title = "SIGN IN TO " + w.existing
	}

	if w.first {
		title = "WELCOME TO PARLEY"
	}

	line(bright.Render(title))
	if w.first && w.step == stepWhere {
		line(dim.Render("parley lets your coding agents, and people, talk in shared channels."))
		line(dim.Render("First it needs a profile: which statefs it uses, and how you sign in."))
	}

	line("")
	switch w.step {
	case stepWhere:
		line("Which statefs do you use?")
	case stepDirectory:
		line("What is the address of your organization's directory?")
	case stepSignIn:
		line("How do you sign in?")
	case stepURL:
		line("Paste the enrollment URL from your admin.")
		line(dim.Render("It is a secret, so it does not show here. It works once."))
	case stepName:
		if w.person != "" {
			if w.signIn == signAttach {
				line("Give a name to the profile that holds the agent's key here. Enter keeps the one below.")
				line(dim.Render("You choose the agent after you sign in, with the profile " + w.person + "."))
				break
			}

			line("Give the agent on this machine a name. Enter keeps the one below.")
			line(dim.Render("It gets a profile with this name. You sign in with the profile " + w.person + "."))
			break
		}

		line("Give this profile a name. Enter keeps the one below.")
		if have := m.setup.Have(w.directory, w.auth()); have != "" {
			line(dim.Render("You already have " + have + " for this. A second profile has its own sign-in. Press esc to go back."))
		}
	case stepPlace:
		switch w.signIn {
		case signLogin:
			line("Where is your account used?")
		default:
			line("Where is this agent used?")
		}
	case stepOnFor:
		line("Which agent sessions is parley on for?")
		line(dim.Render("parley records the sessions it is on for, so your agents and you can read them later."))
	case stepReview:
		m.reviewLines(w, width, line)
	case stepRunning:
		line(amber.Render(fmt.Sprintf("Step %d of %d: %s…", w.at+1, len(w.plan), w.plan[w.at].says)))
	case stepFailed:
		line(amber.Render("It stopped while " + w.plan[w.at].says + "."))
		m.saidLines(w, width, line)
		line("")
		line("Press enter to try that step again, or esc to stop here.")
	case stepDone:
		line(green.Render("✓ " + w.name + " is ready."))
		if w.signIn == signLater {
			line("To sign in later, choose it on the PROFILES screen and press l.")
		} else {
			m.saidLines(w, width, line)
		}

		if w.first {
			line("")
			line(onForNext(w.onFor))
			line("Restart the agent sessions that are open, so they find parley.")
		}

		line("")
		line("Press enter to open it.")
	}

	if opts := w.options(); opts != nil {
		line("")
		for i, o := range opts {
			line(optionLine(o, i, i == w.cursor))
		}
	}

	if w.step == stepDirectory || w.step == stepURL || w.step == stepName {
		line("")
		line("  " + w.input.View())
	}

	if w.note != "" {
		line("")
		line(amber.Render("  " + w.note))
	}

	return b.String()
}

// optionLine is an answer, and under it what it means.
func optionLine(o option, i int, here bool) string {
	mark, style := "  ", amber
	if here {
		mark, style = invert.Render("▶")+" ", bright
	}

	if o.closed != "" {
		return "  " + mark + dim.Render(fmt.Sprintf("%d  %s (%s)", i+1, o.label, o.closed))
	}

	out := "  " + mark + style.Render(fmt.Sprintf("%d  %s", i+1, o.label))
	if o.note != "" {
		out += "\n       " + dim.Render(o.note)
	}

	return out
}

// saidLines is what the last command said, cut to what fits.
func (m model) saidLines(w wizard, width int, line func(string)) {
	if w.said == "" {
		return
	}

	line("")
	lines := strings.Split(w.said, "\n")
	room := max(m.room()-12, 5)
	for i, l := range lines {
		if i == room {
			line(dim.Render("  …"))
			return
		}

		line("  " + xansi.Truncate(l, max(width-2, 20), "…"))
	}
}

func (m model) reviewLines(w wizard, width int, line func(string)) {
	line("parley will:")
	if w.first {
		line("  • " + onForSays(w.onFor))
		line("  • add itself to each agent CLI it finds (Claude Code, Codex, Cursor, Grok)")
	}

	if w.person == "" {
		line("  • make the profile " + amber.Render(w.name) + " for " + w.directory)
	} else {
		line("  • open your browser to sign in to " + w.directory + ", with the profile " + amber.Render(w.person))
		if w.signIn == signAttach {
			line("  • ask which of your agents to use, and keep its key in the profile " + amber.Render(w.name))
		} else {
			line("  • make the agent " + amber.Render(w.name) + ", with a key on this machine")
		}
	}

	switch w.signIn {
	case signLogin:
		line("  • open your browser to sign in")
	case signKey:
		line("  • make a key on this machine and enroll it")
	}

	line("  • " + w.placeSays())

	line("")
	line(dim.Render("The same in a terminal:"))
	for _, a := range w.actions() {
		cmd := "parley " + strings.Join(a.args, " ")
		if a.env != nil {
			cmd += " '<your enrollment URL>'"
		}

		line(dim.Render(xansi.Truncate("  "+cmd, width, "…")))
	}

	line("")
	line("Press enter to go ahead, or esc to go back. Nothing has changed yet.")
}

func onForSays(onFor int) string {
	switch onFor {
	case onProjects:
		return "be off, except in projects you turn on"
	case onSessions:
		return "be off, except in sessions you turn on"
	}

	return "be on for all agent sessions on this machine"
}

func onForNext(onFor int) string {
	switch onFor {
	case onProjects:
		return "To turn parley on in a project, go there and run: parley scope on --project"
	case onSessions:
		return "To turn parley on in a session, type in that session: /parley-enable"
	}

	return "parley is on for all agent sessions on this machine."
}

// wizardStatus is the keys of the moment.
func (m model) wizardStatus() string {
	switch w := *m.wiz; {
	case w.step == stepRunning:
		return " working…"
	case w.options() != nil && w.first && len(w.back) == 0:
		return " ↑/↓ or 1-3 choose · enter next · esc look around first · ctrl+c quit"
	case w.options() != nil:
		return fmt.Sprintf(" ↑/↓ or 1-%d choose · enter next · esc back", len(w.options()))
	}

	return " enter next · esc back"
}
