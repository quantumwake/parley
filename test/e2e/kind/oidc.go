package main

// oidc.go is -auth oidc: every actor's profile signs in at the demo's
// mock identity provider with `parley login` (flow device) instead of
// enrolling a key, and the harness plays the person who approves it.
//
// The provider is http://idp.statefs.localhost:<port>, reached through the
// trap like everything else. Its native public client "parley" may use the
// device grant; approving a user code on /device with a username signs in
// as that username, and the directory seats the sign-in on first sight as
// demo.<username> with read, write and own. The demo brought up by this
// harness gives id_tokens two minutes (STATEFS_DEMO_IDP_LOGIN_TTL=2m), so
// oidc-refresh can watch a wait ride through a refresh.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// demoClientID is the demo IdP's native public client for parley.
const demoClientID = "parley"

// issuer is the demo's identity provider.
func (d *demo) issuer() string { return "http://idp." + demoDomain + ":" + d.port }

var (
	userCodeRe = regexp.MustCompile(`^\s+([B-DF-HJ-NP-TV-XZ]{4}-[B-DF-HJ-NP-TV-XZ]{4})\s*$`)
	actingRe   = regexp.MustCompile(`acting as (\S+) in tenant (\S+)`)
)

// login signs a in with the device flow and proves the sign-in with
// whoami: the directory's name for it, the provider, and the exchange.
func (s *suite) login(a *actor) func(context.Context) error {
	return func(ctx context.Context) error {
		user, err := s.deviceLogin(ctx, a, a.name)
		if err != nil {
			return err
		}

		if want := s.w.tenant + "." + a.name; user != want {
			return fmt.Errorf("signed in as %s, want the demo's first-sight seat %s", user, want)
		}

		a.user = user
		r := a.run(ctx, cmdLimit, "whoami")
		if !r.ok() {
			return r.failed()
		}

		for _, want := range []string{"identity: " + user + "\n", "auth: oidc (" + s.w.issuer + ")\n", "directory: " + s.w.directory + "\n", "exchange: ok\n"} {
			if !strings.Contains(r.out, want) {
				return fmt.Errorf("whoami printed %q, want %q", firstLines(r.out, 6), strings.TrimSpace(want))
			}
		}

		st := a.run(ctx, cmdLimit, "auth", "status")
		if !st.ok() || !strings.Contains(st.out, "signed in:  yes, as "+user) || !strings.Contains(st.out, "refreshes unattended") {
			return fmt.Errorf("auth status after login: %q", firstLines(st.both(), 8))
		}

		return nil
	}
}

// deviceLogin runs `parley login` for a and approves its user code as
// person, the way they would on another device. It answers the username
// the directory acts as.
func (s *suite) deviceLogin(ctx context.Context, a *actor, person string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	cmd := a.command(ctx, "login")
	var out bytes.Buffer
	cmd.Stdout = &out
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}

	start := time.Now()
	if err := cmd.Start(); err != nil {
		return "", err
	}

	codes := make(chan string, 1)
	var errLines []string
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			errLines = append(errLines, sc.Text())
			if m := userCodeRe.FindStringSubmatch(sc.Text()); m != nil {
				select {
				case codes <- m[1]:
				default:
				}
			}
		}
	}()

	var approveErr error
	select {
	case code := <-codes:
		approveErr = s.approveDevice(ctx, code, person)
	case <-drained:
		approveErr = errors.New("parley login printed no user code")
	case <-ctx.Done():
		approveErr = errors.New("parley login printed no user code within 2m")
	}

	if approveErr != nil {
		_ = cmd.Process.Kill()
	}

	<-drained
	waitErr := cmd.Wait()
	r := result{args: []string{"login"}, out: out.String(), err: strings.Join(errLines, "\n"), took: time.Since(start), ended: time.Now()}
	var ee *exec.ExitError
	switch {
	case errors.As(waitErr, &ee):
		r.code = ee.ExitCode()
	case waitErr != nil:
		r.code, r.runErr = -1, waitErr
	}

	a.w.log.cmd(a.name, r)
	if approveErr != nil {
		return "", approveErr
	}

	if !r.ok() {
		return "", r.failed()
	}

	m := actingRe.FindStringSubmatch(r.out)
	if m == nil || m[2] != s.w.tenant {
		return "", fmt.Errorf("login printed %q, want `acting as <user> in tenant %s`", firstLines(r.out, 3), s.w.tenant)
	}

	return m[1], nil
}

// approveDevice is the person on /device: the code and a username,
// approved. It goes through the trap, as parley's own requests do.
func (s *suite) approveDevice(ctx context.Context, code, username string) error {
	proxy, err := url.Parse(s.w.trap.URL())
	if err != nil {
		return err
	}

	hc := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
	form := url.Values{"user_code": {code}, "username": {username}, "action": {"approve"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.w.issuer+"/device", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("approving the device code: %w", err)
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("Approved")) {
		return fmt.Errorf("the provider's /device answered HTTP %d without approving", res.StatusCode)
	}

	s.w.log.note("approved device code " + code + " as " + username)
	return nil
}

// enrollRefused: an oidc profile has no key to enroll. `parley enroll`
// says to sign in instead, and nothing is written or sent.
func (s *suite) enrollRefused(ctx context.Context) error {
	e, err := s.d.mintEnrollment(ctx, s.w.tenant, s.alice.name, false)
	if err != nil {
		return err
	}

	m := s.w.trap.mark()
	before := s.w.trap.total()
	r := s.alice.run(ctx, cmdLimit, "enroll", e.URL, "--tenant", s.w.tenant)
	if r.ok() || !strings.Contains(r.err, "IdP identities don't enroll keys") || !strings.Contains(r.err, "parley login --profile alice") {
		return fmt.Errorf("enroll in an oidc profile: exit %d: %s", r.code, firstLines(r.both(), 3))
	}

	if s.w.trap.total() != before || len(s.w.trap.refusedSince(m)) > 0 {
		return errors.New("a refused enroll sent a request")
	}

	if entries, _ := os.ReadDir(filepath.Join(s.alice.dir, "parley-home", "profiles", s.alice.name, "identities")); len(entries) > 0 {
		return errors.New("a refused enroll wrote an identity")
	}

	return nil
}

// idTokenExp is the exp of a's stored id_token: the one field of
// tokens/oidc.json the harness reads (it never reads or prints a token).
func (a *actor) idTokenExp() (time.Time, error) {
	b, err := os.ReadFile(filepath.Join(a.dir, "parley-home", "profiles", a.name, "tokens", "oidc.json"))
	if err != nil {
		return time.Time{}, err
	}

	var st struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(b, &st); err != nil || st.Exp == 0 {
		return time.Time{}, fmt.Errorf("%s's token store has no exp (%v)", a.name, err)
	}

	return time.Unix(st.Exp, 0), nil
}

// refreshTTLMax is the longest id_token oidc-refresh waits out.
const refreshTTLMax = 4 * time.Minute

// oidcRefresh: bob's wait outlives the id_token it started with. The
// directory caps every acting token at the id_token's exp, so the wait
// can only keep reading if `parley auth id-token` refreshed it, unattended.
// Posts made after the refresh are delivered once each, in order.
func (s *suite) oidcRefresh(ctx context.Context) error {
	ch := s.name("refresh")
	id, err := s.create(ctx, ch, s.bob)
	if err != nil {
		return err
	}

	if err := s.join(ctx, s.bob, ch, id); err != nil {
		return err
	}

	exp0, err := s.bob.idTokenExp()
	if err != nil {
		return err
	}

	if left := time.Until(exp0); left > refreshTTLMax {
		return fmt.Errorf("bob's id_token lives %s more; bring the demo up with STATEFS_DEMO_IDP_LOGIN_TTL=2m (make up NAME=%s PORT=%s) so a refresh happens within a run", left.Round(time.Second), s.d.name, s.d.port)
	}

	wt, err := s.bob.startWait("--timeout", "8m")
	if err != nil {
		return err
	}
	defer wt.kill()

	past := exp0.Add(15 * time.Second)
	s.w.log.note(fmt.Sprintf("oidc-refresh: bob's id_token expires in %s; waiting it out", time.Until(exp0).Round(time.Second)))
	for time.Now().Before(past) {
		if !wt.running() {
			return fmt.Errorf("the wait exited before its id_token expired: exit %d: %s", wt.res.code, firstLines(wt.res.both(), 3))
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	exp1, err := s.bob.idTokenExp()
	if err != nil {
		return err
	}

	if !exp1.After(exp0) {
		return fmt.Errorf("the wait rode past its id_token's exp %s but the sign-in was not refreshed", exp0.Format(time.RFC3339))
	}

	s.w.log.note(fmt.Sprintf("oidc-refresh: refreshed under the wait, id_token now until %s", exp1.Format(time.RFC3339)))
	want := []string{s.text("rf1"), s.text("rf2"), s.text("rf3")}
	for _, t := range want {
		if err := s.post(ctx, s.alice, ch, t); err != nil {
			return err
		}
	}

	r, err := wt.finish(wakeLimit)
	if err != nil {
		return err
	}

	if !r.ok() {
		return fmt.Errorf("the wait exited %d (%v) after the refresh: %s", r.code, r.runErr, firstLines(r.both(), 3))
	}

	got := texts(parsePosts(r.out))
	rest := s.bob.run(ctx, cmdLimit, "read", ch)
	if !rest.ok() {
		return rest.failed()
	}

	got = append(got, texts(parsePosts(rest.out))...)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		return fmt.Errorf("delivered %q across the wake and the read after it, want %q once each, in order", got, want)
	}

	return nil
}

// oidcLogout: `parley logout` from another process ends a running wait
// at its next request with exit 3 and one line saying to sign in; the
// sign-in, the seat record and the ticket cache are gone; every command
// then needs `parley login` again (exit 3), `parley auth id-token` refuses
// without contacting the provider, and signing the same person in again
// gives the same seat back, grants intact.
func (s *suite) oidcLogout(ctx context.Context) error {
	c := s.carol
	if err := s.join(ctx, c, s.ch, s.chID); err != nil {
		return err
	}

	wt, err := c.startWait("--timeout", "3m")
	if err != nil {
		return err
	}
	defer wt.kill()

	time.Sleep(settle)
	if !wt.running() {
		return fmt.Errorf("carol's wait exited before the logout: %s", firstLines(wt.res.both(), 3))
	}

	if r := c.run(ctx, cmdLimit, "logout"); !r.ok() || !strings.Contains(r.out, "Signed out") {
		return fmt.Errorf("logout: exit %d: %s", r.code, firstLines(r.both(), 3))
	}

	hint := "parley login --profile " + c.name
	w, err := wt.finish(wakeLimit)
	if err != nil {
		return fmt.Errorf("the running wait did not notice the logout: %w", err)
	}

	if w.code != 3 || !strings.Contains(w.err, "profile "+c.name+" is not signed in") || !strings.Contains(w.err, hint) {
		return fmt.Errorf("the wait under a logout: exit %d (want 3 and one line saying to sign in): %s", w.code, firstLines(w.both(), 3))
	}

	home := filepath.Join(c.dir, "parley-home", "profiles", c.name)
	for _, gone := range []string{filepath.Join(home, "tokens", "oidc.json"), filepath.Join(home, "data", "oidc-seat.json"), filepath.Join(home, "data", "cache")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			return fmt.Errorf("%s survived the logout", gone)
		}
	}

	r := c.run(ctx, cmdLimit, "read", s.chID, "--from", "0", "--peek")
	if r.code != 3 || !strings.Contains(r.err, hint) {
		return fmt.Errorf("read after logout: exit %d (want 3, %q): %s", r.code, hint, firstLines(r.both(), 3))
	}

	idp := "idp." + demoDomain + ":" + s.d.port
	before := s.w.trap.forwarded(idp)
	r = c.run(ctx, cmdLimit, "auth", "id-token")
	if r.code != 3 || r.out != "" || !strings.Contains(r.err, hint) {
		return fmt.Errorf("auth id-token after logout: exit %d, %d bytes on stdout: %s", r.code, len(r.out), firstLines(r.err, 2))
	}

	if n := s.w.trap.forwarded(idp) - before; n != 0 {
		return fmt.Errorf("auth id-token sent %d requests to the provider with no sign-in (it must never sign in)", n)
	}

	if st := c.run(ctx, cmdLimit, "auth", "status"); !st.ok() || !strings.Contains(st.out, "signed in:  no") {
		return fmt.Errorf("auth status after logout: %q", firstLines(st.both(), 8))
	}

	return s.signInAgain(ctx, c)
}

// signInAgain signs a in as itself and checks it is the seat it was, with
// its read grant on the main channel.
func (s *suite) signInAgain(ctx context.Context, a *actor) error {
	user, err := s.deviceLogin(ctx, a, a.name)
	if err != nil {
		return err
	}

	if user != a.user {
		return fmt.Errorf("signed in again as %s, was %s: the provider's person got a second seat", user, a.user)
	}

	if r := a.run(ctx, cmdLimit, "read", s.chID, "--from", "0", "--peek"); !r.ok() {
		return fmt.Errorf("%s, signed in again, lost the read grant: %w", a.name, r.failed())
	}

	return nil
}

// oidcSwitch: the profile is signed in again as another person while a
// wait runs in it. The wait stops with a line saying so instead of
// carrying on as the new person, and the next command acts as the new
// sign-in. Carol is then signed back in as herself.
func (s *suite) oidcSwitch(ctx context.Context) error {
	c := s.carol
	wt, err := c.startWait("--timeout", "3m")
	if err != nil {
		return err
	}
	defer wt.kill()

	time.Sleep(settle)
	if !wt.running() {
		return fmt.Errorf("carol's wait exited before the switch: %s", firstLines(wt.res.both(), 3))
	}

	other, err := s.deviceLogin(ctx, c, "mallory")
	if err != nil {
		return err
	}

	if other != s.w.tenant+".mallory" {
		return fmt.Errorf("carol's profile signed in as %s, want %s.mallory", other, s.w.tenant)
	}

	w, err := wt.finish(wakeLimit)
	if err != nil {
		return fmt.Errorf("the running wait did not notice the new sign-in: %w", err)
	}

	if w.ok() || !strings.Contains(w.err, "is now signed in as someone else") {
		return fmt.Errorf("the wait under a switched sign-in: exit %d: %s", w.code, firstLines(w.both(), 3))
	}

	if r := c.run(ctx, cmdLimit, "whoami"); !r.ok() || !strings.Contains(r.out, "identity: "+other+"\n") {
		return fmt.Errorf("whoami after the switch: %s", firstLines(r.both(), 3))
	}

	return s.signInAgain(ctx, c)
}
