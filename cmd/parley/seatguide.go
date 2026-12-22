package main

// seatguide.go is the one set of questions about who acts in the agent
// sessions, and where. `parley login` asks them after the sign-in, and
// `parley setup` too:
//
//  1. Who acts here: a new agent, an agent that the person has, or the
//     person's own account.
//  2. The name of a new agent, or which of theirs.
//  3. Where: this project, this terminal session, or all agents on this
//     machine. The last one sets the machine's default, and only the person
//     can choose it.
//  4. One summary, and one yes. Nothing changes before it, here or at the
//     directory.
//
// parley does not ask if the person may make an agent. The directory answers
// that, and after its no the guide offers the other ways.
//
// A flag answers each question (seatAnswers). The yes is always asked, so a
// wrong name in a flag makes no seat.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/scope"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// seatAnswers are the answers that flags gave.
type seatAnswers struct {
	agent string // --agent: one that the person has, else a new one
	own   bool   // --own-account
	place agentPlace
	// way is the action of the accounts guide (accountsguide.go), no flag:
	// signInAgent asks only the name of a new agent, signInAttach only which
	// of theirs. With no agent of theirs, the question of who acts is asked.
	way signInWay
}

func (a *seatAnswers) flags(fs *flag.FlagSet) {
	fs.StringVar(&a.agent, "agent", "", "who acts in the agent sessions: an agent that you have, or the name of a new one")
	fs.BoolVar(&a.own, "own-account", false, "your own account acts in the agent sessions")
	fs.BoolVar(&a.place.project, "project", false, "use it in this project only ("+profile.ProjectFile+")")
	fs.Var(sessionFlag{&a.place}, "session", "use it in this terminal session only; with an id, in that agent session only")
	fs.BoolVar(&a.place.use, "default", false, "use it for all agents on this machine")
}

// sessionFlag is --session, with an id or without one.
type sessionFlag struct{ place *agentPlace }

func (f sessionFlag) IsBoolFlag() bool { return true }
func (f sessionFlag) String() string   { return "" }
func (f sessionFlag) Set(v string) error {
	f.place.session = v != "false"
	if v != "true" && v != "false" {
		f.place.sessionID = v
	}

	return nil
}

// joinSession writes `--session <id>` as --session=<id>: the flag package
// reads no separate value for a flag that can stand alone.
func joinSession(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if a := args[i]; (a == "--session" || a == "-session") && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			out = append(out, a+"="+args[i+1])
			i++
			continue
		}

		out = append(out, args[i])
	}

	return out
}

func (a seatAnswers) who() bool   { return a.agent != "" || a.own || a.way != "" }
func (a seatAnswers) where() bool { return a.place.project || a.place.session || a.place.use }
func (a seatAnswers) any() bool   { return a.who() || a.where() }

func (a *seatAnswers) check(what string) error {
	if a.agent != "" && a.own {
		return fmt.Errorf("%s: give one of --agent and --own-account", what)
	}

	return a.place.check(what)
}

// seatGuide asks and does. env is the profile that the person signed in with,
// or the one that holds the key of an admin's enrollment URL.
type seatGuide struct {
	env     plugin.Env
	p       *prompt
	out     io.Writer
	given   seatAnswers
	setup   *setupFirst // parley setup runs it, and has the last word
	refused string      // why the directory makes no agent for this person, once it said so
}

// setupFirst is what parley setup does after the one yes and before the agent.
type setupFirst struct {
	lines []string
	do    func(ctx context.Context) error
}

// errSaidNo is a "no" in parley setup, which then does not say what is next.
var errSaidNo = errors.New("the person said no")

// seatPlan is what the person chose.
type seatPlan struct {
	who   signInWay // signInAgent, signInAttach, or signInLogin for the profile itself
	org   string    // an organization to make first
	name  string    // the new agent
	have  seatChoice
	place agentPlace
	used  string // the session, in words
	runs  string // the directory that session runs in
}

// seatChoice is an agent that the person has.
type seatChoice struct {
	agent, profile, label string
}

// errNobodyToAsk is the guide where nobody can say yes.
var errNobodyToAsk = errors.New("parley login asks before it changes something, and there is nobody to ask here. Run it in your own terminal, or only sign in: parley login --no-guide")

// errNobody is "nobody now", and errKeep "as everywhere on this machine".
var errNobody, errKeep = errors.New("nobody"), errors.New("keep")

// run asks what the flags did not answer, and does it. A "no" and a stop
// before the yes are not failures.
func (g seatGuide) run(ctx context.Context) error {
	if err := atTerminal("a choice of who acts in the agent sessions"); err != nil {
		return err // whoever calls it: an agent can have a terminal too, and could answer
	}

	if err := g.given.check("login"); err != nil { // it also finds the project
		return err
	}

	plan, err := g.plan(ctx)
	switch {
	case errors.Is(err, errNobody):
		return nil
	case errors.Is(err, errInterrupted), errors.Is(err, errNoAnswer), err != nil && ctx.Err() != nil:
		return g.nothing()
	case err != nil:
		return err
	case plan.who == signInKeep && g.setup == nil:
		return nil
	}

	fmt.Fprintln(g.out, "\nparley will:")
	if g.setup != nil {
		for _, line := range g.setup.lines {
			fmt.Fprintln(g.out, "  - "+line)
		}
	}

	for _, line := range plan.lines(g.env) {
		fmt.Fprintln(g.out, "  - "+line)
	}

	for _, line := range plan.notes(g.env) {
		fmt.Fprintln(g.out, line)
	}

	if no, err := g.p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No, change nothing"}}); err != nil || no == 1 {
		return g.nothing()
	}

	if g.setup != nil && g.setup.do != nil {
		if err := g.setup.do(ctx); err != nil {
			return err
		}

		g.setup = &setupFirst{}
	}

	if plan.who == signInKeep {
		return nil
	}

	err = g.do(ctx, plan)
	var no *refusedError
	if !errors.As(err, &no) {
		return err
	}

	// No agent was made. An organization that was made for it stays. The place
	// stays as the person said it.
	g.env = reread(g.env)
	g.refused = g.saysNo(ctx, no)
	if plan.org != "" {
		g.refused = "The organization " + plan.org + " is made. " + g.refused
	}

	g.given = seatAnswers{place: plan.place}
	return g.run(ctx)
}

// plan is the answers. A place that has its answer already is not asked again:
// the person only signed in.
func (g seatGuide) plan(ctx context.Context) (seatPlan, error) {
	if !g.given.any() {
		if line := g.answered(); line != "" {
			fmt.Fprintln(g.out, line)
			return seatPlan{who: signInKeep}, nil
		}
	}

	plan, err := g.ask(ctx)
	if errors.Is(err, errKeep) {
		if g.setup == nil {
			fmt.Fprintln(g.out, "\nNothing changed. For an agent of its own here, choose \"A new agent\" next time: parley login")
		}

		return seatPlan{who: signInKeep}, nil
	}

	return plan, err
}

// saysNo is the directory's no in the words of the guide.
func (g seatGuide) saysNo(ctx context.Context, no *refusedError) string {
	if no.full {
		return no.Error() + ". Or choose another way:"
	}

	org := reread(g.env).Tenant
	if acct, err := plugin.ReadAccount(ctx, g.env); err == nil {
		for _, o := range acct.Orgs() {
			if o.Slug == org && !o.IsAdmin {
				return org + " does not let members make agents yet (the directory says: " + no.reason + "). Ask an administrator, or choose another way:"
			}
		}
	}

	return "The directory made no agent: " + no.reason + ". Choose another way:"
}

// nothing says what there is when the person did not say yes.
func (g seatGuide) nothing() error {
	signedIn := "You are signed in. "
	if !plugin.UsesOIDC(g.env) {
		signedIn = ""
	}

	if g.setup != nil && g.setup.do == nil { // the machine is set up by now
		fmt.Fprintln(g.out, "\n"+signedIn+"parley is set up, and no agent session uses it here yet. To go on: parley login")
		return errSaidNo
	}

	if g.setup != nil {
		fmt.Fprintln(g.out, "\n"+signedIn+"Nothing else changed. To go on later: parley setup")
		return errSaidNo
	}

	fmt.Fprintln(g.out, "\n"+signedIn+"No agent was made, and nothing else changed. To go on later: parley login")
	return nil
}

// answered is what there is to say in a place that has its answer already:
// the person only signed in again. "" when there is none.
func (g seatGuide) answered() string {
	sel, err := plugin.ProfileHere()
	if err != nil || sel.Legacy() || sel.Source == profile.SourceDefault {
		return "" // the machine's default is no answer for this place
	}

	f, paths, err := profile.Load(sel.Name)
	if err != nil || !plugin.SameDirectory(f.Directory, g.env.Directory) {
		return ""
	}

	where, option := "This session uses ", "--session"
	switch sel.Source {
	case profile.SourceProject:
		where, option = "This project uses ", "--project"
	case profile.SourceTerminal:
		where = "This terminal session uses "
	}

	change := ". To change it: parley login --agent <name> " + option
	if f.UsesOIDC() {
		return where + "your own account (profile " + sel.Name + ")" + change
	}

	id, err := identityfile.Read(paths.IdentityPath(f))
	if err != nil {
		return ""
	}

	return where + "the agent " + plainText(id.Username) + change
}

// everywhere is the agent that is the machine's default and acts here too, ""
// when there is none.
func (g seatGuide) everywhere() string {
	sel, err := plugin.ProfileHere()
	if err != nil || sel.Source != profile.SourceDefault {
		return ""
	}

	f, paths, err := profile.Load(sel.Name)
	if err != nil || f.UsesOIDC() || !plugin.SameDirectory(f.Directory, g.env.Directory) {
		return ""
	}

	id, err := identityfile.Read(paths.IdentityPath(f))
	if err != nil {
		return ""
	}

	return plainText(id.Username)
}

// ask fills the plan.
func (g seatGuide) ask(ctx context.Context) (plan seatPlan, err error) {
	plan.place = g.given.place
	if g.p == nil {
		return plan, errNobodyToAsk
	}

	if err := g.askWho(ctx, &plan); err != nil {
		return plan, err
	}

	if !g.given.where() {
		if err := g.askWhere(&plan); err != nil {
			return plan, err
		}
	}

	return plan, nil
}

// askWho settles who acts.
func (g seatGuide) askWho(ctx context.Context, plan *seatPlan) error {
	plan.who = signInLogin
	if g.given.own || !plugin.UsesOIDC(g.env) {
		return nil // a key from an admin acts itself: there is nobody else to choose
	}

	have, err := g.agents(ctx)
	if err != nil {
		return err
	}

	newOrg, err := g.needsOrg(ctx)
	if err != nil {
		return err
	}

	switch {
	case g.given.way == signInAgent && g.refused == "":
		plan.who = signInAgent
		return g.askNew(plan, newOrg)
	case g.given.way == signInAttach && len(have) > 0:
		plan.who = signInAttach
		return g.askHave(plan, have)
	case g.given.way == signInAttach:
		fmt.Fprintln(g.out, "You have no agent that can act here yet. Choose another way:")
	}

	if g.given.agent != "" {
		err := plan.named(g.given.agent, have)
		if err != nil || !newOrg {
			return err
		}

		return g.askOrg(plan)
	}

	var choices []choice
	var ways []signInWay
	add := func(way signInWay, label string) {
		ways, choices = append(ways, way), append(choices, choice{Label: label})
	}
	question := "Who acts in your agent sessions?"
	if name := g.everywhere(); name != "" && !g.given.any() {
		add(signInKeep, "Use "+name+", as everywhere on this machine")
	}

	if g.refused == "" {
		question += "\nAn agent of its own is safer: you can end it alone, and its posts have its name."
		add(signInAgent, "A new agent. It has its own seat and key, and it is tied to you")
	} else {
		fmt.Fprintln(g.p.out, "\n"+g.refused)
		add(signInLater, "Nobody now. I ask an administrator for an enrollment URL") // Enter gives nothing away
	}

	if len(have) > 0 {
		add(signInAttach, "An agent that I have")
	}

	add(signInLogin, "My own account")

	i, err := g.p.choose(question, choices)
	if err != nil {
		return err
	}

	switch plan.who = ways[i]; plan.who {
	case signInAgent:
		return g.askNew(plan, newOrg)
	case signInAttach:
		return g.askHave(plan, have)
	case signInKeep:
		return errKeep
	case signInLater:
		fmt.Fprintln(g.out, "When you have the URL: parley setup, then \"With an enrollment URL\"")
		return errNobody
	}

	return nil
}

// needsOrg says that the person is in no organization yet, and can make one.
func (g seatGuide) needsOrg(ctx context.Context) (bool, error) {
	if g.env.Tenant != "" {
		return false, nil
	}

	acct, err := plugin.ReadAccount(ctx, g.env)
	if accountless(err) {
		return false, nil
	}

	return err == nil && acct.CanCreate, err
}

// agents are the ones the person can use here: tied to them, or with a key on
// this machine.
func (g seatGuide) agents(ctx context.Context) ([]seatChoice, error) {
	if g.env.Tenant == "" {
		return nil, nil
	}

	all, err := plugin.Agents(ctx, g.env)
	if de := (*plugin.DirectoryError)(nil); errors.As(err, &de) && de.Status == 403 {
		return nil, nil // the person cannot see any, and can still go on
	}

	if err != nil {
		return nil, fmt.Errorf("the directory did not list your agents: %w", err)
	}

	here, me := agentProfiles(g.env.Directory), plugin.MyClaims(ctx, g.env).Sub
	var out []seatChoice
	for _, a := range all {
		prof := here[a.Username]
		if prof == "" && (me == "" || a.Sponsor != me) {
			continue
		}

		out = append(out, seatChoice{agent: a.Username, profile: prof, label: agentLabel(a, prof)})
	}

	return out, nil
}

// agentLabel is an agent in one line of a list. prof is the profile on this
// machine that holds its key, if one does: the agent and that profile are
// one thing, so the list says so by name.
func agentLabel(a plugin.AgentSeat, prof string) string {
	label := plainText(a.Username)
	if !a.CreatedAt.IsZero() {
		label += ", made " + a.CreatedAt.Local().Format("2006-01-02")
	}

	if on := a.Labels["made_on"]; on != "" {
		label += " on " + plainText(on)
	}

	if prof != "" {
		label += " (its key is here, in the profile " + plainText(prof) + ")"
	}

	return label
}

// named is --agent: an agent that the person has, by its name or by its
// profile here, else a new one.
func (plan *seatPlan) named(name string, have []seatChoice) error {
	i := slices.IndexFunc(have, func(c seatChoice) bool { return c.agent == name })
	if i < 0 {
		i = slices.IndexFunc(have, func(c seatChoice) bool { return c.profile == name })
	}

	if i >= 0 {
		plan.who, plan.have = signInAttach, have[i]
		return nil
	}

	if err := checkAgentName(name); err != nil {
		return fmt.Errorf("%w. Choose another name", err)
	}

	plan.who, plan.name = signInAgent, name
	return nil
}

func (g seatGuide) askOrg(plan *seatPlan) (err error) {
	plan.org, err = g.p.ask("You have no organization yet, and an agent needs one. A name for it, such as My team: ", func(s string) error {
		if s == "" {
			return errors.New("type a name, or press Ctrl+C to stop")
		}

		return nil
	})
	return err
}

func (g seatGuide) askNew(plan *seatPlan, newOrg bool) (err error) {
	if newOrg {
		if err := g.askOrg(plan); err != nil {
			return err
		}
	}

	free := freeAgentName(plan.place.dir)
	plan.name, err = g.p.ask("A name for the agent (Enter for "+free+"): ", func(s string) error {
		if s == "" {
			return nil
		}

		return checkAgentName(s)
	})
	if plan.name == "" {
		plan.name = free
	}

	return err
}

func (g seatGuide) askHave(plan *seatPlan, have []seatChoice) error {
	choices := make([]choice, len(have))
	for i, c := range have {
		choices[i].Label = c.label
	}

	i, err := g.p.choose("Which agent?", choices)
	if err == nil {
		plan.have = have[i]
	}

	return err
}

func (g seatGuide) askWhere(plan *seatPlan) error {
	project := "This directory: " + plan.place.dir
	home := isHome(plan.place.dir)
	switch {
	case home: // no project is here, and a pin here would reach none
		project = "One project: I type its directory"
	case scope.InGit(profile.ProjectRoot(plan.place.dir)):
		project = "This project: " + plan.place.dir
	}

	terminal, known := plugin.ThisTerminal()
	session := "This terminal session only. The choice ends with the session"
	if !known {
		session = "One agent session only"
	}

	question := "Where is this agent used?"
	if plan.who == signInLogin && plugin.UsesOIDC(g.env) {
		question = "Where is your account used?"
	}

	choices := []choice{
		{Label: project + ". It is used again next time"},
		{Label: session},
		{Label: "All agents on this machine. It becomes the default"}, // only the person can choose this one
	}

	// For an agent, Enter takes this session: a project pin makes every
	// session there act as the same agent, so it is a choice, not a default.
	if plan.who != signInLogin {
		choices[1].Default = true
	}

	i, err := g.p.choose(question, choices)
	if err != nil {
		return err
	}

	switch i {
	case 0:
		plan.place.project = true
		if home {
			return g.askProject(plan)
		}
	case 1:
		if !known {
			return g.askSession(plan)
		}

		plan.place.session, plan.place.terminal, plan.place.sessionID = true, true, terminal
	case 2:
		plan.place.use = true
	}

	return nil
}

func isHome(dir string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}

	a, aerr := os.Stat(dir)
	b, berr := os.Stat(home)
	return aerr == nil && berr == nil && os.SameFile(a, b)
}

func (g seatGuide) askProject(plan *seatPlan) error {
	_, err := g.p.ask("The directory of the project: ", func(s string) error {
		if rest, ok := strings.CutPrefix(s, "~/"); ok {
			home, _ := os.UserHomeDir()
			s = filepath.Join(home, rest)
		}

		if fi, err := os.Stat(s); s == "" || err != nil || !fi.IsDir() {
			return errors.New("there is no such directory")
		}

		abs, err := filepath.Abs(s)
		plan.place.dir = profile.PinDir(abs)
		return err
	})
	return err
}

// runningSessions is the list of sessions. Tests replace it.
var runningSessions = plugin.RunningSessions

// sessionsShown bounds the list; the last ones to act are first.
const sessionsShown = 15

func (g seatGuide) askSession(plan *seatPlan) error {
	plan.place.session = true
	running := runningSessions()
	running = running[:min(len(running), sessionsShown)]
	if len(running) > 0 {
		choices := make([]choice, 0, len(running)+1)
		for _, line := range sessionLines(running, time.Now()) {
			choices = append(choices, choice{Label: line})
		}

		i, err := g.p.choose("Which session?", append(choices, choice{Label: "Another one: I type its id"}))
		if err != nil {
			return err
		}

		if i < len(running) {
			s := running[i]
			plan.place.sessionID, plan.used, plan.runs = s.ID, s.Program+", "+homeShort(s.Dir), s.Dir
			return nil
		}
	}

	id, err := g.p.ask("The id of the session: ", func(s string) error {
		if profile.SessionPinPath(s) == "" {
			return errors.New("that is not a session id")
		}

		return nil
	})
	plan.place.sessionID = id
	return err
}

// sessionLines are the sessions in columns.
func sessionLines(running []plugin.RunningSession, now time.Time) []string {
	rows := make([][3]string, len(running))
	var wide [3]int
	for i, s := range running {
		rows[i] = [3]string{s.Program, homeShort(s.Dir), plainText(s.Handle)}
		for c, v := range rows[i] {
			wide[c] = max(wide[c], len([]rune(v)))
		}
	}

	out := make([]string, len(running))
	for i, r := range rows {
		out[i] = fmt.Sprintf("%-*s  %-*s  %-*s  %s", wide[0], r[0], wide[1], r[1], wide[2], r[2], ago(now.Sub(running[i].At)))
	}

	return out
}

// homeShort writes the home directory as ~.
func homeShort(dir string) string {
	dir = plainText(dir)
	home, err := os.UserHomeDir()
	if err != nil {
		return dir
	}

	if rest, ok := strings.CutPrefix(dir, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}

	return dir
}

func ago(d time.Duration) string {
	switch {
	case d < 2*time.Minute:
		return "active now"
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	}

	return fmt.Sprintf("%d days ago", int(d.Hours())/24)
}

// lines say what the plan does, one change each.
func (plan seatPlan) lines(env plugin.Env) []string {
	if plan.who == signInKeep {
		return nil
	}

	var out []string
	org := env.Tenant
	if plan.org != "" {
		org = plan.org
		out = append(out, "make the organization "+plan.org+", with you as its admin")
	}

	switch {
	case plan.who == signInAgent:
		out = append(out, "make the agent "+plan.name+" in "+org+". It can read, write and make channels",
			"keep its key on this machine, in the profile "+plan.name)
	case plan.who == signInAttach && plan.have.profile == "":
		out = append(out, "make a key of the agent "+plainText(plan.have.agent)+" on this machine, with the rights that its other keys have")
	}

	who := map[signInWay]string{signInAgent: "it", signInAttach: "the agent " + plainText(plan.have.agent), signInLogin: "the profile " + env.Profile.Name}[plan.who]
	switch {
	case plan.place.use:
		line := "use " + who + " for all agents on this machine, as the default"
		if now, err := profile.Select(profile.Inputs{}); err == nil && !now.Legacy() {
			line += ". The default is " + now.Name + " now"
		}

		out = append(out, line)
	case plan.place.project:
		line := "use " + who + " in " + plan.place.dir + ", with the file " + profile.ProjectFile
		if _, err := os.Stat(filepath.Join(plan.place.dir, profile.ProjectFile)); err == nil {
			line += ", which is there already" // git may track it, and then it stays in
		} else if scope.InGit(profile.ProjectRoot(plan.place.dir)) {
			line += ". The file is kept out of git commits"
		}

		out = append(out, line)
	case plan.place.terminal:
		out = append(out, "use "+who+" for the agents that you start in this terminal, until you close it")
		if plan.who == signInAgent {
			out = append(out, fmt.Sprintf("end the agent when it is not used for %d days", int(sessionSeatIdle.Hours())/24))
		}
	case plan.place.session:
		used := plan.place.sessionID
		if plan.used != "" {
			used += " (" + plan.used + ")"
		}

		out = append(out, "use "+who+" in the session "+used)
		if plan.who == signInAgent {
			out = append(out, fmt.Sprintf("end the agent when that session does not use it for %d days", int(sessionSeatIdle.Hours())/24))
		}
	}

	return out
}

// notes say what stays as it is, and what does not.
func (plan seatPlan) notes(env plugin.Env) []string {
	var out []string
	if plan.who == signInKeep {
		return nil
	}

	switch {
	case plan.place.use:
		out = append(out, "A project or a session with its own choice keeps it.")
	case plan.place.project && profile.IsMainCheckout(plan.place.dir):
		out = append(out, plan.place.dir+" is the main checkout. Its worktrees use it too, from their next command. Other projects do not change.")
	default:
		out = append(out, "Other projects and sessions do not change.")
	}

	if by := multiplexer(); plan.place.terminal && by != "" {
		out = append(out, "A new pane of "+by+" does not get this choice.")
	}

	if line := plan.elsewhere(env); line != "" {
		out = append(out, line)
	} else if line := plan.leaves(env); line != "" {
		out = append(out, line)
	}

	return out
}

// multiplexer names the program whose panes are not below this terminal.
func multiplexer() string {
	switch {
	case os.Getenv("TMUX") != "":
		return "tmux"
	case os.Getenv("STY") != "":
		return "screen"
	}

	return ""
}

// now is the profile that the place uses today, and the start of a sentence
// about it.
func (plan seatPlan) now() (profile.Selection, string) {
	in, where := profile.Inputs{CWD: plan.place.dir}, "This project uses "
	switch {
	case plan.place.use:
		in, where = profile.Inputs{}, "The agents on this machine use "
	case plan.place.terminal:
		in.Terminal, where = []string{plan.place.sessionID}, "This terminal session uses "
	case plan.place.session:
		in.Session, where = plan.place.sessionID, "That session uses "
		if plan.runs != "" {
			in.CWD = plan.runs
		}
	}

	sel, err := profile.Select(in)
	if err != nil {
		return profile.Selection{}, ""
	}

	return sel, where
}

// elsewhere says that the place goes to another directory: nothing of the old
// one is seen there, and all that is recorded goes to the new one. "" when it
// stays, or when nothing is there today.
func (plan seatPlan) elsewhere(env plugin.Env) string {
	sel, where := plan.now()
	old := ""
	if sel.Legacy() {
		old = plugin.LegacyDirectory()
	} else if f, _, err := profile.Load(sel.Name); err == nil {
		old = f.Directory
	}

	if old == "" || plugin.SameDirectory(old, env.Directory) {
		return ""
	}

	return where + "the directory " + plainText(old) + " now. " + plainText(env.Directory) + " is another directory: the sessions there do not see their channels of today, and what they post and record goes to the new one."
}

// leaves says whose channels go out of sight: a new choice for a place that
// has work in it. "" when there is nothing to lose there.
func (plan seatPlan) leaves(env plugin.Env) string {
	if plan.who == signInLogin || plan.org != "" {
		return ""
	}

	sel, where := plan.now()
	if sel.Name == "" || sel.Legacy() {
		return ""
	}

	f, paths, err := profile.Load(sel.Name)
	if err != nil || !plugin.SameDirectory(f.Directory, env.Directory) {
		return ""
	}

	old := "your own account"
	if !f.UsesOIDC() {
		id, err := identityfile.Read(paths.IdentityPath(f))
		if err != nil || id.Username == plan.have.agent {
			return ""
		}

		old = plainText(id.Username)
	}

	if plan.who == signInAttach {
		return where + old + " now. The agent " + plainText(plan.have.agent) + " does not see its channels, except the ones that it has access to already."
	}

	return where + old + " now. The new agent does not see its channels until you give them."
}

// do is every step after the yes.
func (g seatGuide) do(ctx context.Context, plan seatPlan) error {
	env, agent := g.env, plan.have.agent
	if plan.org != "" {
		if err := orgCreate(ctx, env, []string{"--", plan.org}, g.out); err != nil {
			return err
		}

		env = reread(env)
	}

	switch {
	case plan.who == signInAgent:
		made, err := makeAgent(ctx, env, plan.name, agentCaps, plan.place)
		if err != nil {
			return fmt.Errorf("parley could not make the agent: %w", err)
		}

		agent = made
	case plan.who == signInAttach:
		args := []string{agent}
		if plan.have.profile == "" {
			args = append(args, "--as", freeProfile(agent))
		}

		if err := agentAttach(ctx, env, append(args, plan.place.args()...), g.p, io.Discard); err != nil {
			return err
		}
	default:
		if err := plan.place.put(env.Profile.Name); err != nil {
			return err
		}
	}

	g.done(env, agent, plan)
	return nil
}

// done says what is there now, and what to do next.
func (g seatGuide) done(env plugin.Env, agent string, plan seatPlan) {
	agent = plainText(agent)
	who := "The agent " + agent + " is ready, and it is"
	if plan.who == signInLogin {
		who = "The profile " + env.Profile.Name + " is"
	}

	where, next := "for all agents on this machine", "Restart the agent sessions that are open."
	switch {
	case plan.place.project:
		where, next = "in "+plan.place.dir, "Restart the agent sessions that are open in this project."
	case plan.place.terminal:
		where, next = "in this terminal session", "Start your agents in this terminal."
	case plan.place.session:
		where, next = "in the session "+plan.place.sessionID, "Restart that session."
	}

	fmt.Fprintf(g.out, "\n%s used %s.\n", who, where)
	if g.setup == nil { // parley setup says it at its end
		fmt.Fprintln(g.out, next)
	}

	if by := strings.TrimSpace(os.Getenv("PARLEY_PROFILE")); by != "" {
		fmt.Fprintf(g.out, "note: PARLEY_PROFILE is %s in this shell, and it wins over this choice\n", by)
	}

	if plan.who == signInAgent {
		as := "parley --profile " + env.Profile.Name
		fmt.Fprintf(g.out, "It sees the channels that it makes, and the ones that you give it: %s grant <channel> --user %s --access read,write\n", as, agent)
		fmt.Fprintf(g.out, "To end the agent: %s agent remove %s\n", as, agent)
	}
}

// args are the flags of `agent attach` for the place.
func (a agentPlace) args() []string {
	switch {
	case a.use:
		return []string{"--default"}
	case a.project:
		return []string{"--project"}
	case a.session:
		return []string{"--session", a.sessionID}
	}

	return nil
}

// freeProfile is a profile name for an agent's key.
func freeProfile(agent string) string {
	name := agent
	for n := 2; profileTaken(name); n++ {
		name = fmt.Sprintf("%s-%d", agent, n)
	}

	return name
}
