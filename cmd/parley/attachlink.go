package main

// attachlink.go is `parley agent attach '<link>'`: the enrollment link of an
// agent, for example from the page "Add an agent". The link is one use, for
// one more key, so nobody has to be signed in here.
//
//  1. The link says the directory. It can say the agent's name too; the
//     directory itself says the name only when the link is used.
//  2. One summary, and one yes. The link is not used before it.
//  3. parley makes the key, uses the link, and compares the name.
//  4. The key gets a profile of its own, and the place that was chosen.
//
// When a step fails, the new key is ended with itself, and this machine is as
// it was. The link is used then, so the person needs a new one.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// createProfile is profile.Create. Tests replace it.
var createProfile = profile.Create

// askPassphrase asks for the second secret of a protected link, and askSecret
// for the link. Neither shows on the terminal. Tests replace them.
var (
	askPassphrase = func() (string, error) { return readPassphrase("") }
	askSecret     = readSecret
)

// noNameYet stands where the name of the agent goes, for a link without one.
const noNameYet = "of the link"

// isLink says that the argument is an enrollment link, or was meant to be.
func isLink(s string) bool {
	return strings.Contains(s, "://") || enroll.Hide(s) != s
}

// withoutLink is args for a text that a person or an agent reads.
func withoutLink(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if out[i] = a; isLink(a) {
			out[i] = "<link>"
		}
	}

	return out
}

// attachTarget is what the link says. The error never repeats the link.
func attachTarget(link string) (enroll.Request, error) {
	if err := checkEnrollURL(link, ""); err != nil {
		return enroll.Request{}, fmt.Errorf("agent attach: %w", err)
	}

	req, err := enroll.ParseURL(link)
	if err != nil {
		return req, errors.New("agent attach: that is not an enrollment link")
	}

	if !strings.HasPrefix(req.Token, "en_") {
		return req, errors.New("agent attach: that link is an invitation, which makes a new agent. Use it with `parley setup`, \"With an enrollment URL\"")
	}

	// The name goes into the summary, so no other words can be in it.
	if !req.ValidAgent() {
		return req, errors.New("agent attach: the agent that the link names cannot be the name of an agent. Do not use this link")
	}

	return req, nil
}

// ask reads the link from the terminal, without showing it.
func (l linkAttach) ask() (enroll.Request, error) {
	if l.p == nil {
		return enroll.Request{}, errNobodyForLink
	}

	for range tries {
		s, err := askSecret("Paste the enrollment link, and press Enter (it does not show): ")
		if err != nil {
			return enroll.Request{}, err
		}

		req, err := attachTarget(strings.Trim(strings.TrimSpace(s), `'"`))
		if err == nil {
			return req, nil
		}

		fmt.Fprintln(l.out, err)
	}

	return enroll.Request{}, errors.New("agent attach: no link was given, and nothing changed")
}

var errNobodyForLink = errors.New("agent attach asks before it uses the link, and there is nobody to ask here. Run it in your own terminal")

// linkAttach is one run of the command.
type linkAttach struct {
	env   plugin.Env // the profile that the command began with
	req   enroll.Request
	as    string
	caps  []string
	p     *prompt
	out   io.Writer
	plan  seatPlan
	scope string // the network of the new profile
}

func (l linkAttach) run(ctx context.Context, place agentPlace) error {
	if l.p == nil {
		return errNobodyForLink
	}

	scope, err := chooseScope("", l.req.Directory)
	if err != nil {
		return err
	}

	l.scope = string(scope)
	l.plan = seatPlan{who: signInAttach, place: place, have: seatChoice{agent: l.req.Agent}}
	if l.plan.have.agent == "" {
		l.plan.have.agent = noNameYet
	}

	at := plugin.Env{Directory: l.req.Directory}
	existing, err := l.profileName(ctx, at)
	if err != nil {
		return err
	}

	guide := seatGuide{env: at, p: l.p, out: l.out}
	if !place.use && !place.project && !place.session {
		if err := guide.askWhere(&l.plan); err != nil {
			return l.stopped(ctx, err)
		}
	}

	where := l.plan
	where.have.profile = "x" // the line about the key is in l.lines
	fmt.Fprintln(l.out, "\nparley will:")
	for _, line := range append(l.lines(existing), where.lines(at)...) {
		fmt.Fprintln(l.out, "  - "+line)
	}

	for _, line := range l.plan.notes(at) {
		fmt.Fprintln(l.out, line)
	}

	if ai := l.req.StatefsAI; ai != "" {
		fmt.Fprintf(l.out, "The link names statefs.ai %s. It stays off in the new profile.\n", plainText(ai))
	}

	if yes, err := l.yes(at); err != nil || !yes {
		return l.stopped(ctx, err)
	}

	if existing {
		err = l.plan.place.put(l.plan.have.profile)
	} else {
		err = l.attach(ctx)
	}

	if errors.Is(err, errInterrupted) { // at the passphrase
		return l.stopped(ctx, err)
	}

	if err != nil {
		return err
	}

	guide.done(at, l.plan.have.agent, l.plan)
	return nil
}

// yes is the one yes. Where every agent on this machine would go to another
// directory, the person types its name: Enter is too easy for that.
func (l linkAttach) yes(at plugin.Env) (bool, error) {
	if l.plan.place.use && l.plan.elsewhere(at) != "" {
		host := at.Directory
		if u, err := url.Parse(at.Directory); err == nil {
			host = u.Host
		}

		_, err := l.p.ask("To go ahead, type the name of the new directory, "+host+". To stop, press Ctrl+C: ", func(s string) error {
			if s != host {
				return errors.New("that is not " + host)
			}

			return nil
		})
		return err == nil, err
	}

	no, err := l.p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No, change nothing"}})
	return no == 0, err
}

// stopped is a "no" or Ctrl+C before the yes: neither is a failure.
func (l linkAttach) stopped(ctx context.Context, err error) error {
	if err != nil && !errors.Is(err, errInterrupted) && !errors.Is(err, errNoAnswer) && ctx.Err() == nil {
		return err
	}

	fmt.Fprintln(l.out, "\nNothing changed, and the link was not used.")
	return nil
}

// profileName settles the profile that holds the key. existing is a key of
// this agent that the machine has already: then the link is not necessary.
func (l *linkAttach) profileName(ctx context.Context, at plugin.Env) (existing bool, err error) {
	agent := l.req.Agent
	if prof := agentProfiles(at.Directory)[agent]; agent != "" && prof != "" {
		if l.as != "" && l.as != prof {
			return true, fmt.Errorf("agent attach: this machine has a key of %s already, in profile %s. Use that one: parley profile use %s", plainText(agent), prof, prof)
		}

		if err := keyWorks(ctx, at, prof); err != nil {
			return true, fmt.Errorf("agent attach: this machine has a key of %s in profile %s, and it does not work: %w\nWhen the directory refused the key, put it aside and run this again: parley profile remove %s", plainText(agent), prof, err, prof)
		}

		l.plan.have.profile = prof
		return true, nil
	}

	if l.as != "" {
		if err := profile.ValidName(l.as); err != nil {
			return false, fmt.Errorf("agent attach: %w. Give another one with --as", err)
		}

		if l.as == profile.Legacy || profileTaken(l.as) {
			return false, fmt.Errorf("agent attach: this machine already has a profile %s (%s). Give another name with --as", l.as, filepath.Dir(profile.PathsFor(l.as).Config))
		}

		l.plan.have.profile = l.as
		return false, nil
	}

	if agent != "" {
		l.plan.have.profile = profileForAgent(agent, at.Directory)
	}

	return false, nil
}

// profileForAgent is a free profile name: the agent's, when it can be one.
func profileForAgent(agent, directory string) string {
	if profile.ValidName(agent) != nil || agent == profile.Legacy {
		agent = profileBase(directory) + "-agent"
	}

	return freeProfile(agent)
}

// lines say what happens before the place, one change each. Never the link.
func (l linkAttach) lines(existing bool) []string {
	agent, in := l.req.Agent, ", in the profile "+l.plan.have.profile
	if existing {
		return []string{"use the key of the agent " + agent + " that this machine has already" + in + ". The link is not used"}
	}

	if l.plan.have.profile == "" {
		in = ", in a profile with the agent's name"
	}

	line := "make a key of the agent " + agent + " at " + plainText(l.req.Directory)
	if agent == "" {
		line = "make a key of an agent at " + plainText(l.req.Directory) + ". The link does not say the agent's name, so be sure that you know where the link is from"
	}

	return []string{line, "keep that key on this machine" + in}
}

// attach is every step after the yes.
func (l *linkAttach) attach(ctx context.Context) error {
	if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
		return err
	}

	// The name of the profile can come from the answer, so the key waits here.
	tmp, err := os.MkdirTemp(profile.Home(), ".attach-*")
	if err != nil {
		return err
	}

	defer os.RemoveAll(tmp)
	res, err := l.redeem(ctx, filepath.Join(tmp, "identity"))
	if err != nil {
		return l.linkRefusal(err)
	}

	if l.req.Agent != "" && res.Username != l.req.Agent {
		return l.undo(ctx, res.Username, "", res.Path, fmt.Errorf("the link says that it is for %s, and the directory gave a key of %s. Do not use a link from that place again", plainText(l.req.Agent), plainText(res.Username)))
	}

	prof := l.plan.have.profile
	if prof == "" {
		prof = profileForAgent(res.Username, l.req.Directory)
	}

	key := profile.PathsFor(prof).IdentityPath(profile.File{})
	if made, err := l.keep(prof, res.Path, key); err != nil {
		if !made { // the profile there is of somebody else, and so is its key
			return l.undo(ctx, res.Username, "", res.Path, err)
		}

		if _, serr := os.Stat(key); serr != nil {
			key = res.Path // it did not arrive
		}

		return l.undo(ctx, res.Username, prof, key, err)
	}

	if err := l.use(ctx, prof, key); err != nil {
		return l.undo(ctx, res.Username, prof, key, err)
	}

	l.plan.have.agent, l.plan.have.profile = res.Username, prof
	return nil
}

// passphraseTries is how often the person can type the passphrase. The
// directory ends a link after five wrong ones.
const passphraseTries = 3

func (l linkAttach) redeem(ctx context.Context, path string) (res enroll.Result, err error) {
	client := netfence.ClientFor(netfence.Policy{Scope: netfence.Scope(l.scope)}, 30*time.Second)
	for range passphraseTries {
		res, err = enroll.Enroll(ctx, l.req, enroll.Options{Path: path, Caps: l.caps, HTTP: client, Prompt: askPassphrase})
		if !errors.Is(err, enroll.ErrPassphraseInvalid) {
			return res, err
		}

		fmt.Fprintln(l.out, "That is not the passphrase of this link.")
	}

	return res, err
}

// keep makes the profile and moves the key into it. made says that the profile
// is of this run: another one can make it while the question waits.
func (l linkAttach) keep(prof, from, to string) (made bool, err error) {
	root := profile.PathsFor(prof).Root
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		return false, err
	}

	// Only one run can make the folder.
	if err := os.Mkdir(root, 0o700); profileTaken(prof) || err != nil && !errors.Is(err, os.ErrExist) {
		return false, fmt.Errorf("another command made the profile %s in the meantime", prof)
	}

	if err := createProfile(profile.File{
		Version: profile.Version, Name: prof, Directory: l.req.Directory, Tenant: l.req.Tenant,
		Network: profile.Network{Scope: l.scope}, Auth: profile.Auth{Kind: profile.AuthKeypair},
	}); errors.Is(err, profile.ErrExists) {
		return false, fmt.Errorf("another command made the profile %s in the meantime", prof)
	} else if err != nil {
		_ = os.Remove(root) // only when it is empty
		return false, err
	}

	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return true, err
	}

	return true, os.Rename(from, to)
}

// use signs in with the key, writes the organization that it is in, and puts
// the profile to use.
func (l linkAttach) use(ctx context.Context, prof, key string) error {
	plugin.SetProfileFlag(prof)
	defer plugin.SetProfileFlag(l.env.Profile.Name)
	env, claims, err := plugin.SignIn(ctx, plugin.EnvFromProcess())
	if err != nil {
		return fmt.Errorf("the new key does not work: %w", err)
	}

	tenant := env.Tenant
	if tenant == "" {
		tenant = claims.Tenant
	}

	cur := plugin.LoadConfig()
	if err := plugin.SaveConfig(reenrolled(cur, l.req.Directory, key, tenant, cur.StatefsAI)); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil { // stopped while the last step ran
		return err
	}

	return l.plan.place.put(prof)
}

// undo ends the new key, with the key itself, and puts the profile aside.
func (l linkAttach) undo(ctx context.Context, agent, prof, key string, err error) error {
	at := plugin.Env{Directory: l.req.Directory, IdentityPath: key, Tenant: l.req.Tenant}
	left := endKeyAt(ctx, at, agent, key)
	aside := ""
	if prof != "" && profileTaken(prof) {
		aside = " " + asideProfile(l.env, prof)
	}

	return fmt.Errorf("agent attach: %w\n%s%s The link is used now. To try again, make a new one", err, strings.TrimSpace(left), aside)
}

// linkRefusal is the directory's no to the link, and what to do.
func (l linkAttach) linkRefusal(err error) error {
	var lost *url.Error
	switch {
	case errors.Is(err, enroll.ErrTokenRejected):
		return fmt.Errorf("agent attach: %w\nA link works one time, for some minutes. Make a new one. Nothing changed on this machine", enroll.ErrTokenRejected)
	case errors.Is(err, enroll.ErrPassphraseInvalid):
		return fmt.Errorf("agent attach: %w\nNothing changed. Look for the passphrase and run this again", err)
	case errors.As(err, &lost):
		return fmt.Errorf("agent attach: %w\nNothing changed on this machine. Run this again. If the link is refused then, the directory took a key that no machine holds: end it on the page where you made the link", err)
	}

	return fmt.Errorf("agent attach: %w\nNothing changed on this machine", err)
}
