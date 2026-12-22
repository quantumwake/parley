package main

// guide.go is `parley setup` with no arguments: a few questions for the
// person at the terminal, then the commands they would have typed.
//
//  1. Which statefs: statefs.io (the default), or their own directory.
//     statefs.ai is listed and cannot be chosen: it is not open yet.
//  2. How this machine signs in: the person logs in, or a key that an
//     organization's admin issued. "Not now" leaves the sign-in for later.
//  3. Which sessions parley is on for: all, chosen projects, or chosen
//     sessions.
//
// Nothing changes until the person confirms. Where parley is on is applied
// first, so no session is recorded that the person did not choose. After the
// sign-in, the questions of `parley login` follow (seatguide.go): who acts in
// the agent sessions, and where.
//
// It asks only on a terminal. Scripts and agents use the commands it names.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
	"github.com/quantumwake/parley/pkg/tui"
)

// signInWay is how the machine signs in.
type signInWay string

const (
	signInLogin  signInWay = "login"  // a person, through the directory's sign-in provider
	signInKey    signInWay = "key"    // a keypair, enrolled with an admin's URL
	signInAgent  signInWay = "agent"  // a new agent of the person (seatguide.go)
	signInAttach signInWay = "attach" // an agent that they have (seatguide.go)
	signInLater  signInWay = "later"  // not now
	signInKeep   signInWay = "keep"   // who acts here already (seatguide.go)
)

// onFor is the sessions parley is on for.
type onFor string

const (
	onEverywhere onFor = "all"
	onProjects   onFor = "projects"
	onSessions   onFor = "sessions"
)

// statefs.ai cannot be chosen yet, from the list or by its URL.
const (
	statefsAI = "statefs.ai"
	notYet    = "not available yet"
)

// setupPlan is what the person answered.
type setupPlan struct {
	Keep      string // the profile to keep using; "" makes one
	Directory string
	SignIn    signInWay
	EnrollURL string
	OnFor     onFor
}

// errNoAnswer ends the questions: the input closed, or three answers in a
// row were not usable. Nothing has changed then.
var errNoAnswer = errors.New("stopped: no usable answer. Nothing changed")

// errSetupNeedsTerminal is `parley setup` where nobody can answer.
var errSetupNeedsTerminal = errors.New(`parley setup asks questions, so it needs a terminal. Without one, use the commands:
  parley setup auto                                 add the hooks and the skill to each agent CLI
  parley profile create statefs-io --use            then: parley login
  parley profile create <name> --auth keypair --use then: parley enroll '<enrollment url>'
  parley scope off                                  then: parley enable --project, or parley scope on --session`)

// setupActions are the commands the plan runs. Tests replace them.
type setupActions struct {
	Hosts  func(ctx context.Context) error
	Create func(args []string) error
	Login  func(ctx context.Context, p *prompt) error
	Enroll func(ctx context.Context, url string) error
	Seat   func(ctx context.Context, p *prompt, name string, first *setupFirst) error // who acts, and where, for the profile name
}

func realSetupActions() setupActions {
	return setupActions{
		Hosts:  func(ctx context.Context) error { return cmdSetup(ctx, []string{"auto"}) },
		Create: quietProfile,
		Login: func(ctx context.Context, p *prompt) error {
			return login(ctx, plugin.EnvFromProcess(), []oidcauth.Option{oidcauth.WithPrompt(os.Stderr)}, "", p, os.Stdout)
		},
		Enroll: func(ctx context.Context, url string) error { return enrollWith(ctx, []string{url}, false) },
		Seat: func(ctx context.Context, p *prompt, name string, first *setupFirst) error {
			env := plugin.EnvFromProcess()
			if env.Profile.Name != name { // the key's profile is made after the yes
				env = plugin.Env{Profile: plugin.Profile{Name: name}}
			}

			return seatGuide{env: env, p: p, out: os.Stdout, setup: first}.run(ctx)
		},
	}
}

// guidedSetup asks, confirms, then does what was asked.
func guidedSetup(ctx context.Context, p *prompt, do setupActions, w io.Writer) error {
	return guidedSetupWith(ctx, p, do, w, true)
}

// guidedSetupWith is guidedSetup. Without askKeep, a profile in use is kept
// without a question: the accounts guide shows every profile, and signing in
// is an action of its own there (accountsguide.go).
func guidedSetupWith(ctx context.Context, p *prompt, do setupActions, w io.Writer, askKeep bool) error {
	if p == nil {
		return errSetupNeedsTerminal
	}

	// An agent can have a terminal. These questions are not for it.
	if err := atTerminal("parley setup with its questions"); err != nil {
		return err
	}

	plan, err := askSetupWith(p, plugin.EnvFromProcess(), askKeep)
	if err != nil {
		return err
	}

	if plan.Keep == "" && plan.SignIn != signInLater {
		return plan.withSeat(ctx, p, do, w)
	}

	fmt.Fprintln(p.out, "\nparley will:")
	for _, line := range plan.lines() {
		fmt.Fprintln(p.out, "  - "+line)
	}

	yes, err := p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No, change nothing"}})
	if err != nil {
		return err
	}

	if yes != 0 {
		fmt.Fprintln(w, "nothing changed")
		return nil
	}

	if err := plan.machine(ctx, do); err != nil {
		return err
	}

	fmt.Fprintln(w, plan.next())
	return nil
}

// withSeat is the way with a sign-in: the guide of parley login asks who acts
// and where, and shows the one summary for all of it. A person signs in before
// that, because parley must know their agents. An enrollment URL works one
// time, so it is used after the yes.
func (plan setupPlan) withSeat(ctx context.Context, p *prompt, do setupActions, w io.Writer) error {
	name, exists := plan.profile()
	first := &setupFirst{lines: plan.lines(), do: func(ctx context.Context) error { return plan.machine(ctx, do) }}
	if plan.SignIn == signInKey {
		first.do = func(ctx context.Context) error {
			if err := plan.machine(ctx, do); err != nil {
				return err
			}

			if err := plan.signIn(ctx, p, do, name, exists); err != nil {
				return fmt.Errorf("%w\nparley is set up, but not signed in. Run `parley setup` again, or `parley whoami` to see why", err)
			}

			return nil
		}
	} else {
		fmt.Fprintln(p.out, "\nFirst you sign in. Nothing else changes before your yes.")
		if err := plan.signIn(ctx, p, do, name, exists); err != nil {
			return fmt.Errorf("%w\nYou are not signed in, and parley is not set up. Run `parley setup` again", err)
		}
	}

	err := do.Seat(ctx, p, name, first)
	switch {
	case errors.Is(err, errSaidNo):
		return nil
	case err != nil:
		return fmt.Errorf("%w\nTo go on: parley setup, or parley login when you are signed in", err)
	}

	fmt.Fprintln(w, plan.next())
	return nil
}

// askSetup asks every question. It changes nothing.
func askSetup(p *prompt, env plugin.Env) (setupPlan, error) { return askSetupWith(p, env, true) }

func askSetupWith(p *prompt, env plugin.Env, askKeep bool) (setupPlan, error) {
	var plan setupPlan
	if name := profileInUse(env); name != "" && !askKeep {
		plan.Keep = name
	} else if name != "" {
		i, err := p.choose("This machine already uses the profile "+name+" ("+orNone(env.Directory)+").",
			[]choice{{Label: "Keep it", Hint: "parley accounts shows every profile on this machine"}, {Label: "Set up another one", Hint: "sign in to another directory, or with another account"}})
		if err != nil {
			return plan, err
		}

		if i == 0 {
			plan.Keep = name
		}
	}

	if plan.Keep == "" {
		if err := plan.askSignIn(p); err != nil {
			return plan, err
		}
	}

	i, err := p.choose("Which agent sessions is parley on for? Parley records the sessions it is on for.", []choice{
		{Label: "All sessions on this machine", Hint: "every agent session here is recorded"},
		{Label: "Only in projects I turn on", Hint: "then, in a project: parley enable --project"},
		{Label: "Only in sessions I turn on", Hint: "then, in a session: /parley-enable"},
	})
	if err != nil {
		return plan, err
	}

	plan.OnFor = []onFor{onEverywhere, onProjects, onSessions}[i]
	return plan, nil
}

// profileInUse is the profile this machine can already act with, or "". The
// layout from before profiles counts when a key is enrolled in it.
func profileInUse(env plugin.Env) string {
	if env.Profile.Err != nil {
		return ""
	}

	if env.Profile.Named() {
		return env.Profile.Name
	}

	if _, err := os.Stat(env.IdentityPath); env.IdentityPath == "" || err != nil {
		return ""
	}

	return profile.Legacy
}

// askSignIn asks which statefs, and how to sign in there.
func (plan *setupPlan) askSignIn(p *prompt) error {
	i, err := p.choose("Which statefs does parley use?", []choice{
		{Label: "statefs.io", Hint: "the public directory"},
		{Label: "My organization's own statefs", Hint: "you type the URL of its directory"},
		{Label: statefsAI, Closed: notYet},
	})
	if err != nil {
		return err
	}

	plan.Directory = defaultDirectory
	if i == 1 {
		if plan.Directory, err = p.ask("The URL of its directory (https://...): ", checkDirectory); err != nil {
			return err
		}
	}

	i, err = p.choose("How does this machine sign in?", []choice{
		{Label: "Log in, in a browser", Hint: "your own account; then you choose who acts in your agent sessions"},
		{Label: "With an enrollment URL from your organization's admin", Hint: "a key for this machine; you paste the URL"},
		{Label: "Not now", Hint: "sign in later: parley login"},
	})
	if err != nil {
		return err
	}

	plan.SignIn = []signInWay{signInLogin, signInKey, signInLater}[i]
	if plan.SignIn != signInKey {
		return nil
	}

	plan.EnrollURL, err = p.ask("The enrollment URL: ", func(s string) error { return checkEnrollURL(s, plan.Directory) })
	return err
}

// freeAgentName is the name that parley suggests for an agent: after the
// project in dir, such as shop-agent.
func freeAgentName(dir string) string {
	base := strings.Trim(notInName.ReplaceAllString(strings.ToLower(filepath.Base(dir)), "-"), "-._")
	base = strings.TrimRight(base[:min(len(base), 20)], "-._") + "-agent"
	if dir == "" || isHome(dir) || plugin.ValidAgentName(base) != nil {
		base = "my-agent"
	}

	name := base
	for n := 2; checkAgentName(name) != nil; n++ {
		name = base + "-" + strconv.Itoa(n)
	}

	return name
}

// notInName is what an agent's name cannot hold.
var notInName = regexp.MustCompile(`[^a-z0-9_-]+`)

// checkAgentName accepts a name that the agent and its profile can both have.
func checkAgentName(name string) error {
	if err := plugin.ValidAgentName(name); err != nil {
		return err
	}

	if name == profile.Legacy || profileTaken(name) {
		return fmt.Errorf("this machine already has a profile %s (%s)", name, filepath.Dir(profile.PathsFor(name).Config))
	}

	return nil
}

// checkDirectory accepts an http or https URL with a host. A host of
// statefs.ai is refused, as it is in the list.
func checkDirectory(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("that is not a URL such as https://directory.example.com")
	}

	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == statefsAI || strings.HasSuffix(host, "."+statefsAI) {
		return errors.New(statefsAI + " is " + notYet + ".")
	}

	return nil
}

// checkEnrollURL accepts an enrollment URL for directory, or a bare token.
// With no directory to compare with, the URL chooses it: then it must be one
// that checkDirectory takes, over https unless it is this machine.
// It never repeats the URL: the URL holds a secret.
func checkEnrollURL(s, directory string) error {
	req, err := enroll.ParseURL(s)
	if err != nil {
		return errors.New("that is not an enrollment URL")
	}

	if directory == "" {
		return checkNewDirectory(req.Directory)
	}

	if req.Directory != "" && !plugin.SameDirectory(req.Directory, directory) {
		return fmt.Errorf("that URL is for %s, not for %s", req.Directory, directory)
	}

	return nil
}

// checkNewDirectory is checkDirectory for an address that came in a URL: a
// secret goes there, so plain http is for this machine only.
func checkNewDirectory(s string) error {
	if s == "" {
		return errors.New("paste the whole enrollment URL, with its address")
	}

	if err := checkDirectory(s); err != nil {
		return err
	}

	u, _ := url.Parse(s)
	if strings.ContainsFunc(u.Host, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return errors.New("that URL is not safe: the name of its host has letters that can look like others")
	}

	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("that URL is not safe: it uses http, not https, for %s", u.Hostname())
	}

	return nil
}

// lines say what the plan does, one change each. Never the enrollment URL.
func (plan setupPlan) lines() []string {
	var out []string
	switch plan.OnFor {
	case onEverywhere:
		out = append(out, "be on for all sessions on this machine")
	case onProjects:
		out = append(out, "be off, except in projects you turn on")
	case onSessions:
		out = append(out, "be off, except in sessions you turn on")
	}

	out = append(out, "add its hooks and skill to each agent CLI it finds")
	if plan.Keep != "" {
		return append(out, "keep the profile "+plan.Keep)
	}

	switch plan.SignIn {
	case signInLogin:
		// done already: see withSeat
	case signInKey:
		out = append(out, "enroll a key at "+plan.Directory)
	case signInLater:
		out = append(out, "not sign in now")
	}

	return out
}

// machine sets where parley is on, and adds it to the agent CLIs. Where parley
// is on comes first, so no session is recorded that the person did not choose.
func (plan setupPlan) machine(ctx context.Context, do setupActions) error {
	if _, err := scope.SetMachine(plan.OnFor == onEverywhere); err != nil {
		return err
	}

	return do.Hosts(ctx)
}

func (plan setupPlan) auth() string {
	if plan.SignIn == signInKey {
		return profile.AuthKeypair
	}

	return profile.AuthOIDC
}

// profile is the profile to sign in with, and whether this machine has it.
func (plan setupPlan) profile() (name string, exists bool) {
	return profileFor(plan.Directory, plan.auth())
}

// signIn makes the profile and signs in. The new profile is this process's
// from then on, whatever PARLEY_PROFILE or a project pin says. It is not the
// machine's default: the person says where it is used.
func (plan setupPlan) signIn(ctx context.Context, p *prompt, do setupActions, name string, exists bool) error {
	if !exists {
		if err := do.Create([]string{name, "--directory", plan.Directory, "--auth", plan.auth()}); err != nil {
			return err
		}
	}

	plugin.SetProfileFlag(name)
	if plan.SignIn == signInKey {
		return do.Enroll(ctx, plan.EnrollURL)
	}

	return do.Login(ctx, p)
}

// profileFor names the profile for a directory and a way to sign in: the
// one this machine already has for both, else a free name.
func profileFor(directory, auth string) (name string, exists bool) {
	base := profileBase(directory)
	if auth == profile.AuthKeypair {
		base += "-key"
	}

	for n := 1; ; n++ {
		name = base
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}

		f, _, err := profile.Load(name)
		if err != nil {
			if !profileTaken(name) {
				return name, false
			}

			continue // a profile that cannot be read is never written over
		}

		kind := f.Auth.Kind
		if kind == "" {
			kind = profile.AuthKeypair
		}

		if plugin.SameDirectory(f.Directory, directory) && kind == auth {
			return name, true
		}
	}
}

// freeProfileName is a name that no profile has yet.
func freeProfileName(directory, auth string) string {
	base := profileBase(directory)
	if auth == profile.AuthKeypair {
		base += "-key"
	}

	name := base
	for n := 2; profileTaken(name); n++ {
		name = base + "-" + strconv.Itoa(n)
	}

	return name
}

// profileTaken says a profile of that name has a file, or a key that was left
// behind: a new profile would act with it.
func profileTaken(name string) bool {
	paths := profile.PathsFor(name)
	_, err := os.Stat(paths.Config)
	_, kerr := os.Stat(paths.IdentityPath(profile.File{}))
	return err == nil || kerr == nil
}

// profileBase is a profile name for a directory: statefs-io, or the host
// with dashes.
func profileBase(directory string) string {
	if directory == defaultDirectory {
		return "statefs-io"
	}

	u, err := url.Parse(directory)
	if err != nil || u.Hostname() == "" {
		return "statefs"
	}

	base := strings.NewReplacer(".", "-", ":", "-").Replace(strings.ToLower(u.Hostname()))
	if profile.ValidName(base) != nil {
		return "statefs"
	}

	return base
}

// next is what the person does now.
func (plan setupPlan) next() string {
	var out []string
	if plan.Keep == "" && plan.SignIn == signInLater {
		out = append(out, "To sign in later, run: parley setup")
	}

	switch plan.OnFor {
	case onProjects:
		out = append(out, "To turn parley on in a project, go to the project and run: parley enable --project")
	case onSessions:
		out = append(out, "To turn parley on in a session, type in that session: /parley-enable (or ask the agent to run: parley scope on --session)")
	}

	out = append(out, "Restart the agent sessions that are open. Then check with: parley whoami")
	return strings.Join(out, "\n")
}

// choice is one answer to a question.
type choice struct {
	Label   string
	Closed  string // why it cannot be chosen; "" when it can
	Default bool   // Enter takes it; with none, Enter takes the first
	// Hint is a line under the label, shown with the arrow keys only: the
	// numbered lines stay as they were, for scripts and tests. With none,
	// a label "A. B" shows as A, with B under it.
	Hint string
}

// defaultChoice is the choice that Enter takes.
func defaultChoice(choices []choice) int {
	for i, c := range choices {
		if c.Default {
			return i
		}
	}

	return 0
}

// tries is how many unusable answers a question takes.
const tries = 3

// choose asks a question with numbered answers. An empty line is the first.
// The lines of the question after its first one are a hint. On a terminal
// (p.pick) the answers are chosen with the arrow keys instead.
func (p *prompt) choose(question string, choices []choice) (int, error) {
	if p.pick != nil {
		i, err := p.pick(p.question(question, choices))
		switch {
		case errors.Is(err, tui.ErrBack):
			return 0, errInterrupted
		case err == nil:
			return i, nil
		}

		p.pick = nil // it cannot be drawn here: the lines, from now on
	}

	ui := newPrinter(p.out)
	question, hint, hinted := strings.Cut(question, "\n")
	fmt.Fprintln(p.out, "\n"+ui.Strong(question))
	if hinted {
		fmt.Fprintln(p.out, ui.Faint(hint))
	}

	def := defaultChoice(choices)
	for i, c := range choices {
		note := ""
		switch {
		case c.Closed != "":
			note = " (" + c.Closed + ")"
		case i == def:
			note = " (default)"
		}

		label := c.Label
		if c.Closed != "" {
			label = ui.Faint(label)
		}

		fmt.Fprintf(p.out, "  %s %s%s\n", ui.Accent(strconv.Itoa(i+1)+")"), label, ui.Faint(note))
	}

	for range tries {
		fmt.Fprintf(p.out, "Choose 1-%d: ", len(choices))
		line, err := p.line()
		if errors.Is(err, errInterrupted) {
			return 0, err
		}

		if err != nil && line == "" {
			return 0, errNoAnswer // a closed input is not "the default"
		}

		line = strings.TrimSpace(line)
		if line == "" {
			return def, nil
		}

		n, err := strconv.Atoi(line)
		if err != nil || n < 1 || n > len(choices) {
			continue
		}

		if c := choices[n-1]; c.Closed != "" {
			fmt.Fprintf(p.out, "%s is %s.\n", c.Label, c.Closed)
			continue
		}

		return n - 1, nil
	}

	return 0, errNoAnswer
}

// question is a choice for the arrow keys: the header says where the person
// is, and each label "A. B" shows as A, with B under it.
func (p *prompt) question(question string, choices []choice) tui.Question {
	title, note, _ := strings.Cut(question, "\n")
	q := tui.Question{Title: title, Note: note, Default: defaultChoice(choices)}
	if len(p.path) > 0 {
		q.Header = strings.Join(append(slices.Clone(p.path), stepOf(title)...), " › ")
	}

	for _, c := range choices {
		label, hint := c.Label, c.Hint
		if hint == "" {
			if a, b, ok := strings.Cut(label, ". "); ok {
				label, hint = a, b
			}
		}

		q.Choices = append(q.Choices, tui.Choice{Label: label, Hint: hint, Closed: c.Closed})
	}

	return q
}

// steps name the questions in the header, by how they start.
var steps = []struct{ starts, step string }{
	{"Who acts", "who acts"},
	{"Where is", "where"},
	{"Go ahead", "confirm"},
	{"Which agent sessions", "on for"},
	{"Which agent", "which agent"},
	{"Which session", "which session"},
	{"Which statefs", "directory"},
	{"How does this machine sign in", "how to sign in"},
	{"Which profile", "which profile"},
	{"Which organization", "organization"},
	{"This machine already uses", "profile"},
	{"What changes in the roster", "roster"},
	{"Who does", "acts as"},
	{"Which name", "which name"},
	{"Which sign-in", "sign out"},
	{"What do you want to do", "what to do"},
}

// stepOf is the step of a question, for the header; none when it has no name.
func stepOf(title string) []string {
	for _, s := range steps {
		if strings.HasPrefix(title, s.starts) {
			return []string{s.step}
		}
	}

	return nil
}

// ask reads one line that check accepts.
func (p *prompt) ask(question string, check func(string) error) (string, error) {
	for range tries {
		fmt.Fprint(p.out, question)
		line, err := p.line()
		if errors.Is(err, errInterrupted) {
			return "", err
		}

		if err != nil && line == "" {
			return "", errNoAnswer
		}

		line = strings.TrimSpace(line)
		if err := check(line); err != nil {
			fmt.Fprintln(p.out, err)
			continue
		}

		return line, nil
	}

	return "", errNoAnswer
}
