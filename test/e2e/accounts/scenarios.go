package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const cmdLimit = 60 * time.Second

var identityRe = regexp.MustCompile(`(?m)^identity:\s*(\S+)`)

func (w *world) scenarios(ctx context.Context) {
	ana, ok := w.owner(ctx)
	if !ok {
		return
	}

	bo, ok := w.invitedMember(ctx, ana)
	if !ok {
		return
	}

	ch := "pl-chk-" + w.runID
	if !w.step("both people post to and read one channel, and a wait wakes", w.channel(ctx, ana, bo, ch)) {
		return
	}

	w.compatPKI(ctx, ana, ch, "legacy", "")
	w.compatPKI(ctx, ana, ch, "keys", "kp")
	w.compatOldOIDC(ctx, ana, ch)
}

// owner signs the organization's owner in with the device code. On the
// first run the account holds no organization, so login says how to get
// one and `parley org create` makes the test organization; later runs
// find it and use it.
func (w *world) owner(ctx context.Context) (*actor, bool) {
	fmt.Println("== the organization owner: device login on the new binary")
	if w.state.Owner == nil {
		p := newPerson("owner", w.runID)
		if _, err := w.signUp(ctx, p); !w.step("sign up the owner at the mock provider ("+p.Username+")", err) {
			return nil, false
		}

		w.state.Owner = &p
		if err := w.saveState(); !w.step("keep the owner's test credentials in -state", err) {
			return nil, false
		}
	}

	p := *w.state.Owner
	a := w.actor("ana", "demo", w.newBin)
	if r := a.run(ctx, cmdLimit, w.profileCreate("demo", "", true)...); !w.step("profile create (oidc, device flow, no tenant)", expect(r, "next: parley --profile demo login")) {
		return nil, false
	}

	r := a.deviceLogin(ctx, p)
	if strings.Contains(r.out, "in no organization yet") {
		if !w.step("device login with no organization says how to get one", expect(r, "Signed in to "+w.issuer, "org create", "org join <invitation link or code>", "console: http://home.")) {
			return nil, false
		}

		r = a.run(ctx, cmdLimit, "org", "create", w.org, "--slug", w.org)
		if !w.step("org create "+w.org+" makes the account its admin and uses it", expect(r, "created organization "+w.org, "acting as acct-", "in tenant "+w.org, "manage")) {
			return nil, false
		}

		a.user = actingRe.FindStringSubmatch(r.out)[1]
	} else if !w.step("device login uses the account's one organization", expect(r, "acting as acct-", "in tenant "+w.org)) {
		return nil, false
	}

	r = a.run(ctx, cmdLimit, "org", "list")
	if !w.step("org list marks the organization in use", expect(r, "* "+w.org, "admin")) {
		return nil, false
	}

	r = a.run(ctx, cmdLimit, "whoami")
	return a, w.step("whoami acts as the account", expect(r, "identity: "+a.user, "exchange: ok"))
}

// invitedMember signs up a second person, whose device login finds no
// organization, then joins the owner's with an invitation link.
func (w *world) invitedMember(ctx context.Context, ana *actor) (*actor, bool) {
	fmt.Println("== a second person joins by invitation")
	link, _, ok := w.invite(ctx, ana)
	if !ok {
		return nil, false
	}

	p := newPerson("member", w.runID)
	if _, err := w.signUp(ctx, p); !w.step("sign up the second person ("+p.Username+")", err) {
		return nil, false
	}

	b := w.actor("bo", "demo", w.newBin)
	if r := b.run(ctx, cmdLimit, w.profileCreate("demo", "", true)...); !w.step("profile create for the second person", expect(r)) {
		return nil, false
	}

	r := b.deviceLogin(ctx, p)
	if !w.step("the second person's device login: no organization yet", expect(r, "in no organization yet")) {
		return nil, false
	}

	r = b.run(ctx, cmdLimit, "org", "join", link)
	if !w.step("org join <link> seats them as a member and uses the organization", expect(r, "joined organization "+w.org+" as member", "in tenant "+w.org)) {
		return nil, false
	}

	b.user = actingRe.FindStringSubmatch(r.out)[1]
	r = b.run(ctx, cmdLimit, "org", "join", link)
	return b, w.step("the single-use link does not seat anyone twice", refusedWith(r, "no such invitation"))
}

// invite has the owner mint a person invitation: link and code.
func (w *world) invite(ctx context.Context, ana *actor) (string, string, bool) {
	r := ana.run(ctx, cmdLimit, "org", "invite")
	if !w.step("org invite prints a link and a code once", expect(r, "/join#pi_", "code: pi_")) {
		return "", "", false
	}

	return linkRe.FindStringSubmatch(r.out)[1], codeRe.FindStringSubmatch(r.out)[1], true
}

// channel: the owner creates a channel and grants the member; both post
// and read; the member's wait wakes on the owner's post.
func (w *world) channel(ctx context.Context, ana, bo *actor, ch string) error {
	fmt.Println("== a channel between them")
	steps := []struct {
		a     *actor
		args  []string
		wants []string
	}{
		{ana, []string{"create", ch, "--description", "parley accounts e2e"}, nil},
		{ana, []string{"grant", ch, "--user", bo.user, "--access", "read,write"}, []string{"granted " + bo.user}},
		{bo, []string{"join", ch}, nil},
		{ana, []string{"post", ch, "--text", "hello from the owner, run " + w.runID}, nil},
		{bo, []string{"read", ch}, []string{"hello from the owner, run " + w.runID}},
		{bo, []string{"post", ch, "--text", "the member answers, run " + w.runID}, nil},
		{ana, []string{"read", ch}, []string{"the member answers, run " + w.runID}},
	}
	for _, s := range steps {
		if err := expect(s.a.run(ctx, cmdLimit, s.args...), s.wants...); err != nil {
			return err
		}
	}

	return w.wakes(ctx, bo, ana, ch, "wake the member, run "+w.runID)
}

// wakes starts waiter's `parley wait`, has poster post text, and checks
// the wait ends with it.
func (w *world) wakes(ctx context.Context, waiter, poster *actor, ch, text string) error {
	done := make(chan result, 1)
	go func() { done <- waiter.run(ctx, 2*time.Minute, "wait", "--timeout", "90s") }()
	time.Sleep(4 * time.Second)
	if err := expect(poster.run(ctx, cmdLimit, "post", ch, "--text", text)); err != nil {
		return err
	}

	select {
	case r := <-done:
		return expect(r, text)
	case <-time.After(2 * time.Minute):
		return errors.New("the wait did not end")
	}
}

// compatPKI: an OLD parley enrolls a key from an enrollment URL (the
// legacy layout when profile is "", else a named keypair profile), posts
// and reads; the NEW binary then runs on the same files, unchanged, and
// posts, reads and waits.
func (w *world) compatPKI(ctx context.Context, ana *actor, ch, name, profile string) {
	layout := "the legacy layout (~/.statefs-ai, ~/.statefs)"
	if profile != "" {
		layout = "named keypair profile " + profile
	}

	fmt.Println("== upgrade: a key enrolled by the old parley, " + layout)
	agent := "pl-agent-" + name + "-" + w.runID
	enrollURL, err := w.enrollment(ctx, w.org, agent)
	if !w.step("mint an agent seat and enrollment URL in "+w.org+" (operator)", err) {
		return
	}

	o := w.actor(name, profile, w.oldBin)
	if profile != "" {
		if r := o.run(ctx, cmdLimit, w.profileCreate(profile, w.org, false)...); !w.step("old: profile create "+profile, expect(r)) {
			return
		}
	}

	r := o.run(ctx, cmdLimit, "enroll", enrollURL)
	if !w.step("old: enroll through the enrollment URL", expect(r)) {
		return
	}

	r = o.run(ctx, cmdLimit, "whoami")
	m := identityRe.FindStringSubmatch(r.out)
	if !w.step("old: whoami", expect(r, "exchange: ok")) || m == nil {
		return
	}

	o.user = m[1]
	old := []struct {
		args  []string
		wants []string
	}{
		{[]string{"join", ch}, nil},
		{[]string{"post", ch, "--text", "from the old binary, " + name + " " + w.runID}, nil},
		{[]string{"read", ch}, []string{"from the old binary, " + name}},
	}
	if !w.step("owner grants "+o.user, expect(ana.run(ctx, cmdLimit, "grant", ch, "--user", o.user, "--access", "read,write"))) {
		return
	}

	for _, s := range old {
		if !w.step("old: "+s.args[0], expect(o.run(ctx, cmdLimit, s.args...), s.wants...)) {
			return
		}
	}

	before, err := snapshot(o.home)
	if !w.step("record the old install's files", err) {
		return
	}

	o.bin = w.newBin
	fmt.Println("    (swapped in the new binary; same HOME, same files)")
	steps := []struct {
		args  []string
		wants []string
	}{
		{[]string{"whoami"}, []string{"identity: " + o.user, "exchange: ok"}},
		{[]string{"post", ch, "--text", "from the new binary, " + name + " " + w.runID}, nil},
		{[]string{"read", ch}, []string{"from the new binary, " + name}},
	}
	for _, s := range steps {
		if !w.step("new: "+s.args[0]+" on the old install", expect(o.run(ctx, cmdLimit, s.args...), s.wants...)) {
			return
		}
	}

	if !w.step("new: a wait on the old install wakes on a post", w.wakes(ctx, o, ana, ch, "wake the old install, "+name+" "+w.runID)) {
		return
	}

	after, err := snapshot(o.home)
	if err == nil {
		err = sameConfig(before, after)
	}

	w.step("the new binary changed no config, identity or profile file", err)
}

// compatOldOIDC: a person signed in with OIDC by the OLD parley (profile
// with --tenant, scope of the time) keeps working on the new binary with
// no new login; a new login then keeps the remembered organization.
func (w *world) compatOldOIDC(ctx context.Context, ana *actor, ch string) {
	fmt.Println("== upgrade: an OIDC sign-in made by the old parley")
	_, code, ok := w.invite(ctx, ana)
	if !ok {
		return
	}

	p := newPerson("oldoidc", w.runID)
	idToken, err := w.signUp(ctx, p)
	if !w.step("sign up a third person ("+p.Username+")", err) {
		return
	}

	// The old parley has no `org join`: the person redeems in the console
	// (the same account routes, called here directly).
	if err := w.redeem(ctx, idToken, code); !w.step("the third person redeems the invitation (as the console would)", err) {
		return
	}

	c := w.actor("cy", "demo", w.oldBin)
	if r := c.run(ctx, cmdLimit, w.profileCreate("demo", w.org, true)...); !w.step("old: profile create (oidc, --tenant "+w.org+")", expect(r)) {
		return
	}

	r := c.deviceLogin(ctx, p)
	if !w.step("old: device login acts in "+w.org, expect(r, "in tenant "+w.org)) {
		return
	}

	if !w.step("owner grants "+c.user, expect(ana.run(ctx, cmdLimit, "grant", ch, "--user", c.user, "--access", "read,write"))) {
		return
	}

	for _, args := range [][]string{{"join", ch}, {"post", ch, "--text", "old oidc " + w.runID}} {
		if !w.step("old: "+args[0], expect(c.run(ctx, cmdLimit, args...))) {
			return
		}
	}

	before, err := snapshot(c.home)
	if !w.step("record the old sign-in's files", err) {
		return
	}

	c.bin = w.newBin
	fmt.Println("    (swapped in the new binary; no new login)")
	steps := []struct {
		args  []string
		wants []string
	}{
		{[]string{"auth", "status"}, []string{"signed in:  yes, as " + c.user}},
		{[]string{"post", ch, "--text", "new binary, old sign-in " + w.runID}, nil},
		{[]string{"read", ch}, []string{"new binary, old sign-in " + w.runID}},
	}
	for _, s := range steps {
		if !w.step("new: "+strings.Join(s.args[:1], " ")+" on the old sign-in", expect(c.run(ctx, cmdLimit, s.args...), s.wants...)) {
			return
		}
	}

	if !w.step("new: a wait on the old sign-in wakes on a post", w.wakes(ctx, c, ana, ch, "wake the old sign-in "+w.runID)) {
		return
	}

	after, err := snapshot(c.home)
	if err == nil {
		err = sameConfig(before, after)
	}

	if !w.step("the new binary changed no profile or token file of the old sign-in", err) {
		return
	}

	r = c.deviceLogin(ctx, p)
	if err := expect(r, "in tenant "+w.org); err == nil && strings.Contains(r.out, "remembered") {
		err = errors.New("login rewrote an organization the profile already had")
	}
	w.step("new: login again keeps the organization the old profile named", err)
}

func (w *world) redeem(ctx context.Context, idToken, code string) error {
	if status, body, err := w.accountCall(ctx, "/api/v1/account", idToken, nil); err != nil || status != http.StatusOK {
		return fmt.Errorf("POST /api/v1/account: HTTP %d %v %s", status, err, firstLines(string(body), 1))
	}

	status, body, err := w.accountCall(ctx, "/api/v1/account/invitations/redeem", idToken, map[string]string{"token": code})
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("redeem: HTTP %d %v %s", status, err, firstLines(string(body), 1))
	}

	var out struct {
		Tenant struct {
			Slug string `json:"slug"`
		} `json:"tenant"`
	}
	if json.Unmarshal(body, &out) != nil || out.Tenant.Slug != w.org {
		return fmt.Errorf("redeem seated in %q, want %s", out.Tenant.Slug, w.org)
	}

	return nil
}

// profileCreate is the profile create command line for this demo.
func (w *world) profileCreate(name, tenant string, oidc bool) []string {
	args := []string{"profile", "create", name, "--directory", w.directory, "--network", "loopback"}
	if tenant != "" {
		args = append(args, "--tenant", tenant)
	}

	if oidc {
		args = append(args, "--auth", "oidc", "--issuer", w.issuer, "--client-id", "parley", "--flow", "device")
	}

	return args
}

func refusedWith(r result, want string) error {
	if r.ok() {
		return fmt.Errorf("parley %s succeeded, want a refusal", strings.Join(r.args, " "))
	}

	if !strings.Contains(r.both(), want) {
		return fmt.Errorf("parley %s said %q, want %q", strings.Join(r.args, " "), firstLines(r.both(), 3), want)
	}

	return nil
}

// configFiles are what an installation's settings and credentials live
// in; snapshot hashes them (spool, logs, caches and subscriptions change
// with use and are left out).
var configFiles = regexp.MustCompile(`(^|/)(config\.json|profile\.json|identity|default|oidc\.json)$`)

// snapshot hashes every config file under home, by path.
func snapshot(home string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		rel, _ := filepath.Rel(home, path)
		if !configFiles.MatchString(rel) {
			return nil
		}

		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		sum := sha256.Sum256(b)
		out[rel] = hex.EncodeToString(sum[:8])
		return nil
	})
	return out, err
}

// sameConfig names every config file that appeared, went or changed.
// tokens/oidc.json may change only by a refresh, so its hash is compared
// only for presence.
func sameConfig(before, after map[string]string) error {
	var diffs []string
	for path, h := range before {
		a, ok := after[path]
		switch {
		case !ok:
			diffs = append(diffs, "removed "+path)
		case a != h && !strings.HasSuffix(path, "oidc.json"):
			diffs = append(diffs, "changed "+path)
		}
	}

	for path := range after {
		if _, ok := before[path]; !ok {
			diffs = append(diffs, "added "+path)
		}
	}

	if len(diffs) > 0 {
		return errors.New(strings.Join(diffs, ", "))
	}

	files := make([]string, 0, len(before))
	for p := range before {
		files = append(files, p)
	}

	fmt.Printf("    (unchanged: %s)\n", strings.Join(sorted(files), ", "))
	return nil
}

func sorted(s []string) []string {
	sort.Strings(s)
	return s
}
