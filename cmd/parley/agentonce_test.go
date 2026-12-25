package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// onceIdP is a provider with the device grant that approves at once, a
// refresh token whatever the scopes, and revocation. It records what it got.
type onceIdP struct {
	srv                    *httptest.Server
	idToken, access, fresh string

	mu      sync.Mutex
	scopes  []string
	revoked []string
	hits    int
}

func newOnceIdP(t *testing.T) *onceIdP {
	t.Helper()
	p := &onceIdP{access: "at-person-access-secret", fresh: "rt-person-refresh-secret"}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.hits++
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeJSONAnswer(w, http.StatusOK, map[string]any{"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize",
				"token_endpoint": p.srv.URL + "/token", "device_authorization_endpoint": p.srv.URL + "/device", "revocation_endpoint": p.srv.URL + "/revoke"})
		case "/device":
			p.scopes = strings.Fields(r.PostForm.Get("scope"))
			writeJSONAnswer(w, http.StatusOK, map[string]any{"device_code": "dev-1", "user_code": "WDJB-MJHT",
				"verification_uri": p.srv.URL + "/activate", "expires_in": 600, "interval": 1})
		case "/token":
			writeJSONAnswer(w, http.StatusOK, map[string]any{"id_token": p.idToken, "access_token": p.access, "refresh_token": p.fresh,
				"token_type": "Bearer", "expires_in": 3600})
		case "/revoke":
			p.revoked = append(p.revoked, r.PostForm.Get("token"))
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(p.srv.Close)
	p.idToken = testJWT(fmt.Sprintf(`{"iss":%q,"sub":"subject-1","aud":"parley","exp":%d}`, p.srv.URL, time.Now().Add(time.Hour).Unix()))
	return p
}

func (p *onceIdP) got() (hits int, revoked []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits, slices.Clone(p.revoked)
}

// onceWorld is a machine with no profile at all, in the person's terminal,
// a provider, and a directory with accounts that lists it.
func onceWorld(t *testing.T, orgs ...plugin.Org) (*onceIdP, *agentDirectory, string) {
	t.Helper()
	isolatedProfiles(t)
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA", "PARLEY_SESSION"} {
		t.Setenv(k, "")
	}

	t.Chdir(t.TempDir())
	if len(orgs) == 0 {
		orgs = []plugin.Org{{Slug: "acme", IsAdmin: true}}
	}

	idp := newOnceIdP(t)
	d := &agentDirectory{fakeAccounts: &fakeAccounts{accounts: true, orgs: orgs, idToken: idp.idToken}, enrolls: enroll.NewFakeDirectory()}
	t.Cleanup(d.enrolls.Close)
	t.Cleanup(func() { plugin.SetProfileFlag(""); plugin.SetActAs(plugin.ActAs{}) })
	old := hasTerminal
	hasTerminal = func() bool { return true }
	t.Cleanup(func() { hasTerminal = old })

	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth/providers" {
			writeJSONAnswer(w, http.StatusOK, map[string]any{"providers": []map[string]string{{"issuer": idp.srv.URL, "client_id": "parley", "scope": "openid email offline_access"}}})
			return
		}

		d.ServeHTTP(w, r)
	}))
	t.Cleanup(dir.Close)
	return idp, d, dir.URL
}

// nothingOfThePerson fails when the person's sign-in is on disk: a profile
// besides the agents', a tokens directory with something in it, or a file
// that holds a token.
func nothingOfThePerson(t *testing.T, idp *onceIdP, d *agentDirectory, agents ...string) {
	t.Helper()
	if got := profile.List(); !slices.Equal(got, agents) {
		t.Errorf("the profiles on this machine are %v, want %v", got, agents)
	}

	for _, name := range agents {
		if left, _ := os.ReadDir(filepath.Join(profile.PathsFor(name).Root, "tokens")); len(left) > 0 {
			t.Errorf("the profile %s has a sign-in: %v", name, left)
		}
	}

	secrets := append([]string{idp.idToken, idp.access, idp.fresh}, d.tokens...)
	err := filepath.WalkDir(os.Getenv("HOME"), func(path string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}

		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		for _, s := range secrets {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("%s holds a token of the person (%.8s...)", path, s)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if env := strings.Join(os.Environ(), "\n"); strings.Contains(env, idp.fresh) || strings.Contains(env, idp.idToken) {
		t.Error("a token of the person is in the environment")
	}
}

// A machine with no profile: one sign-in in memory makes the agent, and
// only the agent's key stays. The refresh token is revoked at the provider.
func TestAgentCreateSignInOnce(t *testing.T) {
	idp, d, dir := onceWorld(t)
	var out bytes.Buffer
	said := captureStdout(t, func() {
		err := agentCreate(context.Background(), plugin.EnvFromProcess(), []string{"build-bot", "--sign-in-once", "--directory", dir, "--default"}, nil, &out)
		if err != nil {
			t.Fatal(err)
		}
	}) + out.String()
	t.Logf("agent create --sign-in-once said:\n%s", said)

	if len(d.minted) != 1 || d.minted[0]["name_prefix"] != "build-bot" {
		t.Fatalf("minted %v", d.minted)
	}

	if strings.Contains(d.bearers[0], idp.idToken) || !strings.HasPrefix(d.bearers[0], "Bearer ") {
		t.Error("the mint did not use an acting token")
	}

	f, paths, err := profile.Load("build-bot")
	if err != nil {
		t.Fatal(err)
	}

	if f.UsesOIDC() || f.Directory != dir || f.Tenant != "acme" || f.Network.Scope != "loopback" {
		t.Errorf("the agent's profile: %+v", f)
	}

	if key, err := os.ReadFile(paths.IdentityPath(f)); err != nil || !strings.Contains(string(key), `"build-bot-`) {
		t.Errorf("the agent's key: %v", err)
	}

	if now, err := profile.Select(profile.Inputs{}); err != nil || now.Name != "build-bot" {
		t.Errorf("the machine's default: %+v, %v", now, err)
	}

	if _, revoked := idp.got(); !slices.Equal(revoked, []string{idp.fresh}) {
		t.Errorf("revoked at the provider: %v", revoked)
	}

	if slices.Contains(idp.scopes, "offline_access") || !slices.Contains(idp.scopes, "openid") {
		t.Errorf("the sign-in asked for %v", idp.scopes)
	}

	nothingOfThePerson(t, idp, d, "build-bot")
	for _, s := range []string{idp.idToken, idp.access, idp.fresh, d.tokens[0]} {
		if strings.Contains(said, s) {
			t.Errorf("it printed a secret:\n%s", said)
		}
	}

	for _, want := range []string{"does not keep", "build-bot is now the machine default", "works again when you sign in on any machine"} {
		if !strings.Contains(said, want) {
			t.Errorf("it did not say %q:\n%s", want, said)
		}
	}

	if plugin.ProfileFlag() != "" {
		t.Errorf("this process acts with --profile %s now", plugin.ProfileFlag())
	}
}

// A failure after the sign-in ends it too: the provider revokes it, and
// nothing is left. With several organizations and nobody to ask, --org.
func TestAgentCreateSignInOnceThatFails(t *testing.T) {
	idp, d, dir := onceWorld(t, plugin.Org{Slug: "acme", IsAdmin: true}, plugin.Org{Slug: "zeta"})
	var out bytes.Buffer
	err := agentCreate(context.Background(), plugin.EnvFromProcess(), []string{"bot", "--sign-in-once", "--directory", dir}, nil, &out)
	if err == nil || !strings.Contains(err.Error(), "acme, zeta") || !strings.Contains(err.Error(), "--org") {
		t.Fatalf("several organizations: %v", err)
	}

	if _, revoked := idp.got(); len(d.minted) != 0 || !slices.Equal(revoked, []string{idp.fresh}) {
		t.Errorf("minted %v, revoked %v", d.minted, revoked)
	}

	nothingOfThePerson(t, idp, d)

	// The directory says no: the sign-in ends all the same.
	d.refuse = func(w http.ResponseWriter) {
		writeCode(w, http.StatusForbidden, "sponsor_seat_limit", "members may not make agents")
	}
	err = agentCreate(context.Background(), plugin.EnvFromProcess(), []string{"bot", "--sign-in-once", "--directory", dir, "--org", "zeta"}, nil, &out)
	var no *refusedError
	if !errors.As(err, &no) {
		t.Fatalf("refused: %v", err)
	}

	if _, revoked := idp.got(); len(revoked) != 2 {
		t.Errorf("revoked %v", revoked)
	}

	nothingOfThePerson(t, idp, d)
	if plugin.ProfileFlag() != "" {
		t.Errorf("this process acts with --profile %s now", plugin.ProfileFlag())
	}
}

// What parley can refuse, it refuses before anybody signs in.
func TestAgentCreateSignInOnceRefusesFirst(t *testing.T) {
	idp, _, dir := onceWorld(t)
	for want, args := range map[string][]string{
		"goes with --sign-in-once only": {"bot", "--directory", dir},
		"an agent cannot hold":          {"bot", "--sign-in-once", "--directory", dir, "--caps", "manage"},
		"one of --project":              {"bot", "--sign-in-once", "--directory", dir, "--project", "--default"},
		"a-z, 0-9":                      {"Bot!", "--sign-in-once", "--directory", dir},
	} {
		if err := agentCreate(context.Background(), plugin.EnvFromProcess(), args, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}

	for want, args := range map[string][]string{
		"not --own-account":             {"--sign-in-once", "--own-account", "--directory", dir},
		"needs --agent NAME":            {"--sign-in-once", "--directory", dir},
		"goes with --sign-in-once only": {"--directory", dir},
		"--no-guide only signs in":      {"--sign-in-once", "--no-guide", "--directory", dir},
	} {
		if err := cmdLogin(context.Background(), args); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("login %v: %v", args, err)
		}
	}

	t.Setenv("CLAUDECODE", "1")
	if err := agentCreate(context.Background(), plugin.EnvFromProcess(), []string{"bot", "--sign-in-once", "--directory", dir}, nil, &bytes.Buffer{}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("in an agent session: %v", err)
	}

	if err := cmdLogin(context.Background(), []string{"--agent", "bot", "--sign-in-once", "--directory", dir}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("login in an agent session: %v", err)
	}

	if hits, _ := idp.got(); hits != 0 || len(profile.List()) != 0 {
		t.Errorf("the provider got %d requests, and the profiles are %v", hits, profile.List())
	}
}

// A script: parley login --agent NAME --sign-in-once --project.
func TestLoginSignInOnceForAScript(t *testing.T) {
	idp, d, dir := onceWorld(t)
	captureStdout(t, func() {
		if err := cmdLogin(context.Background(), []string{"--agent", "ci-bot", "--sign-in-once", "--directory", dir, "--project"}); err != nil {
			t.Fatal(err)
		}
	})

	cwd, _ := os.Getwd()
	pin, err := os.ReadFile(filepath.Join(cwd, profile.ProjectFile))
	if err != nil || !strings.Contains(string(pin), "ci-bot") {
		t.Errorf("the project's pin: %q, %v", pin, err)
	}

	if _, revoked := idp.got(); len(revoked) != 1 {
		t.Errorf("revoked %v", revoked)
	}

	nothingOfThePerson(t, idp, d, "ci-bot")
}

// The guide, before a sign-in that the machine would keep: "A new agent,
// and do not keep my sign-in on this machine".
func TestSeatGuideSignInOnce(t *testing.T) {
	idp, d, dir := onceWorld(t)
	cwd, _ := os.Getwd()
	var out bytes.Buffer
	p := answers("2\nhelper\n1\n1\n")
	ask := onceAsk{env: plugin.EnvFromProcess(), p: p, out: &out, given: seatAnswers{place: agentPlace{dir: profile.PinDir(cwd)}}, req: AgentOnce{Directory: dir}}
	var done bool
	var err error
	said := captureStdout(t, func() { done, err = ask.first(context.Background()) })
	if !done || err != nil {
		t.Fatalf("done %v, %v", done, err)
	}

	asked := p.out.(*bytes.Buffer).String()
	for _, want := range []string{"A new agent, and do not keep my sign-in on this machine", "A name for the agent", "Go ahead?"} {
		if !strings.Contains(asked, want) {
			t.Errorf("it did not ask %q:\n%s", want, asked)
		}
	}

	said += out.String()
	t.Logf("the guide asked:\n%s\nand said:\n%s", asked, said)
	for _, want := range []string{"only to make the agent. This machine does not keep your sign-in", "make the agent helper in your organization", "the agent helper-"} {
		if !strings.Contains(said, want) {
			t.Errorf("it did not say %q:\n%s", want, said)
		}
	}

	if _, revoked := idp.got(); len(d.minted) != 1 || len(revoked) != 1 {
		t.Errorf("minted %v, revoked %v", d.minted, revoked)
	}

	nothingOfThePerson(t, idp, d, "helper")
	if signedInHere("") {
		t.Error("login sees a sign-in that is kept here")
	}

	// The first choice signs in as before, and the guide goes on after it.
	ask.p = answers("1\n")
	if done, err := ask.first(context.Background()); done || err != nil {
		t.Errorf("keep the sign-in: done %v, %v", done, err)
	}
}

// The TUI's guide: the sign-in is drawn by the TUI, and it chooses the
// organization.
func TestCreateAgentOnceForTheTUI(t *testing.T) {
	idp, d, dir := onceWorld(t, plugin.Org{Slug: "acme", IsAdmin: true}, plugin.Org{Slug: "zeta", IsAdmin: true})
	var shown []oidcauth.SignInPrompt
	var offered []string
	req := AgentOnce{Name: "tui-bot", Directory: dir, Prompt: io.Discard,
		Show: func(p oidcauth.SignInPrompt) { shown = append(shown, p) },
		ChooseOrg: func(orgs []plugin.Org) (int, error) {
			offered = plugin.Slugs(orgs)
			return 1, nil
		}}
	var out bytes.Buffer
	agent, err := CreateAgentOnce(context.Background(), req, &out)
	if err != nil || !strings.HasPrefix(agent, "tui-bot-") {
		t.Fatalf("%s, %v", agent, err)
	}

	if len(shown) != 1 || shown[0].UserCode != "WDJB-MJHT" || !slices.Equal(offered, []string{"acme", "zeta"}) {
		t.Errorf("shown %+v, offered %v", shown, offered)
	}

	if f, _, err := profile.Load("tui-bot"); err != nil || f.Tenant != "zeta" {
		t.Errorf("the agent's profile: %+v, %v", f, err)
	}

	nothingOfThePerson(t, idp, d, "tui-bot")
}
