package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/procsession"
	"github.com/quantumwake/parley/pkg/profile"
)

// agentDirectory is a directory with accounts that lets the signed-in person
// mint an agent's invitation, and enrolls for real (the proof is checked).
type agentDirectory struct {
	*fakeAccounts
	enrolls     *enroll.FakeDirectory
	refuse      func(w http.ResponseWriter) // the answer to a mint, instead of an invitation
	dead        bool                        // the invitation cannot be redeemed
	revokedKeys bool                        // no key signs in
	lost        bool                        // the enrollment's answer does not arrive
	blind       bool                        // the members cannot be listed
	owns        bool                        // the seats own channels
	keep        bool                        // no seat can be removed
	askedCaps   []string                    // of the last key
	left        int                         // the namespaces of a seat that is removed
	seats       []map[string]any
	minted      []map[string]any
	bearers     []string
	tokens      []string
	ended       []string         // what was deleted
	keys        []map[string]any // the keys of every agent
	keyFor      []map[string]any // the enrollment tokens asked for
	revoked     []string         // the enrollment tokens that were ended
}

func (d *agentDirectory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/tenant/")
	switch {
	case path == "invitations" && r.Method == http.MethodPost:
		d.mint(w, r)
	case path == "invitations":
		list := []map[string]any{}
		for i, m := range d.minted {
			list = append(list, map[string]any{"id": fmt.Sprintf("inv-%d", i+1), "labels": m["labels"]})
		}
		writeJSONAnswer(w, http.StatusOK, map[string]any{"invitations": list})
	case path == "enroll-tokens":
		d.keyToken(w, r)
	case path == "enroll-tokens/revoke":
		var body struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		d.revoked = append(d.revoked, body.Token)
		w.WriteHeader(http.StatusNoContent)
	case path == "members" && d.blind:
		writeCode(w, http.StatusInternalServerError, "", "broken")
	case path == "members":
		writeJSONAnswer(w, http.StatusOK, map[string]any{"members": d.seats})
	case strings.HasPrefix(path, "members/") && d.keep:
		writeCode(w, http.StatusInternalServerError, "", "broken")
	case strings.HasPrefix(path, "members/") && d.owns:
		writeCode(w, http.StatusConflict, "seat_owns_namespaces", "this seat still owns 2 namespace(s)")
	case path == "authenticators":
		writeJSONAnswer(w, http.StatusOK, map[string]any{"authenticators": append([]map[string]any{}, d.keys...)})
	case r.Method == http.MethodDelete:
		d.ended = append(d.ended, path+strings.TrimSuffix("?"+r.URL.RawQuery, "?"))
		writeJSONAnswer(w, http.StatusOK, map[string]any{"namespaces": d.left})
	case r.URL.Path == "/auth/enroll":
		d.enroll(w, r)
	case r.URL.Path == "/auth/token":
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		r.Body = readCloser{bytes.NewReader(buf.Bytes())}
		if bytes.Contains(buf.Bytes(), []byte(`"assertion"`)) && d.revokedKeys {
			writeCode(w, http.StatusUnauthorized, "", "invalid credentials")
			return
		}

		if bytes.Contains(buf.Bytes(), []byte(`"assertion"`)) {
			d.enrolls.Server.Config.Handler.ServeHTTP(w, r)
			return
		}

		d.fakeAccounts.ServeHTTP(w, r)
	default:
		d.fakeAccounts.ServeHTTP(w, r)
	}
}

func (d *agentDirectory) mint(w http.ResponseWriter, r *http.Request) {
	if d.refuse != nil {
		d.refuse(w)
		return
	}

	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	ttl := time.Minute
	if d.dead {
		ttl = -time.Minute
	}

	token := d.enrolls.MintInvitation(body["name_prefix"].(string), ttl)
	d.minted, d.bearers, d.tokens = append(d.minted, body), append(d.bearers, r.Header.Get("Authorization")), append(d.tokens, token)
	writeJSONAnswer(w, http.StatusOK, map[string]any{"token": token, "enroll_url": "https://elsewhere.example/enroll#" + token,
		"invitation": map[string]any{"id": fmt.Sprintf("inv-%d", len(d.minted))}})
}

// keyToken mints a token for one more key of an agent.
func (d *agentDirectory) keyToken(w http.ResponseWriter, r *http.Request) {
	if d.refuse != nil {
		d.refuse(w)
		return
	}

	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	ttl := time.Minute
	if d.dead {
		ttl = -time.Minute
	}

	token := d.enrolls.MintToken(body["username"].(string), ttl)
	d.keyFor, d.bearers, d.tokens = append(d.keyFor, body), append(d.bearers, r.Header.Get("Authorization")), append(d.tokens, token)
	writeJSONAnswer(w, http.StatusOK, map[string]any{"token": token, "username": body["username"], "caps": body["caps"]})
}

// enroll redeems, and seats the agent the way the directory lists it.
func (d *agentDirectory) enroll(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r.Body)
	r.Body = readCloser{bytes.NewReader(buf.Bytes())}
	var sent struct {
		PublicKey string   `json:"public_key"`
		Caps      []string `json:"caps"`
	}
	_ = json.Unmarshal(buf.Bytes(), &sent)
	d.askedCaps = sent.Caps
	rec := httptest.NewRecorder()
	d.enrolls.Server.Config.Handler.ServeHTTP(rec, r)
	var out struct {
		Authenticator struct {
			Username string `json:"username"`
		} `json:"authenticator"`
	}
	if rec.Code == http.StatusOK && len(d.minted) > 0 && json.Unmarshal(rec.Body.Bytes(), &out) == nil {
		d.seats = append(d.seats, seat(out.Authenticator.Username, "agent", "acct-ana-1", fmt.Sprintf("inv-%d", len(d.minted))))
	}

	if rec.Code == http.StatusOK {
		d.keys = append(d.keys, map[string]any{"id": fmt.Sprintf("new-%d", len(d.keys)+1), "caps": []string{"read"}, "fingerprint": plugin.KeyFingerprint(sent.PublicKey)})
	}

	if d.lost {
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}

func key(id string, caps ...string) map[string]any { return map[string]any{"id": id, "caps": caps} }

func seat(name, kind, sponsor, invitedBy string) map[string]any {
	return map[string]any{"username": name, "kind": kind, "sponsor": sponsor, "invited_by": invitedBy, "created_at": "2026-12-19T10:00:00Z"}
}

type readCloser struct{ *bytes.Reader }

func (readCloser) Close() error { return nil }

// agentWorld is a person signed in to the profile "sso", admin of acme, in
// their own terminal.
func agentWorld(t *testing.T) (plugin.Env, *agentDirectory) {
	t.Helper()
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "GROK_SESSION_ID", "CODEX_THREAD_ID", "CURSOR_CONVERSATION_ID", "KAS_SESSION_ID", "ANTIGRAVITY_SOURCE_METADATA"} {
		t.Setenv(k, "")
	}

	d := &agentDirectory{fakeAccounts: &fakeAccounts{accounts: true, orgs: []plugin.Org{{Slug: "acme", IsAdmin: true}}}, enrolls: enroll.NewFakeDirectory(),
		keys: []map[string]any{key("key-1"), key("key-2")}}
	t.Cleanup(d.enrolls.Close)
	t.Cleanup(func() { plugin.SetProfileFlag(""); plugin.SetActAs(plugin.ActAs{}) })
	old := hasTerminal
	hasTerminal = func() bool { return true }
	t.Cleanup(func() { hasTerminal = old })
	return accountsWorldAt(t, d.fakeAccounts, d, "acme"), d
}

func TestAgentCreate(t *testing.T) {
	env, d := agentWorld(t)
	var out bytes.Buffer
	said := captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"build-bot"}, nil, &out); err != nil {
			t.Fatal(err)
		}
	}) + out.String()

	if len(d.minted) != 1 {
		t.Fatalf("minted %v", d.minted)
	}

	want := map[string]any{"kind": "agent", "name_prefix": "build-bot", "caps": []any{"read", "write", "own"}, "uses": 1.0, "ttl_seconds": 300.0}
	labels, _ := d.minted[0]["labels"].(map[string]any)
	if host, _ := os.Hostname(); labels["made_on"] != host || labels["made_in"] == "" || !strings.HasPrefix(labels["made_with"].(string), "parley ") {
		t.Errorf("the invitation does not say where it was made: %v", labels)
	}

	delete(d.minted[0], "labels")
	got, _ := json.Marshal(d.minted[0])
	if b, _ := json.Marshal(want); !bytes.Equal(got, b) {
		t.Errorf("asked for %s, want %s", got, b)
	}

	if strings.Contains(d.bearers[0], d.idToken) || !strings.HasPrefix(d.bearers[0], "Bearer ") {
		t.Error("the mint did not use an acting token")
	}

	f, paths, err := profile.Load("build-bot")
	if err != nil {
		t.Fatal(err)
	}

	if f.UsesOIDC() || f.Directory != env.Directory || f.Tenant != "acme" || f.Network.Scope != "loopback" || f.StatefsAI != nil || f.AllowEnvOverride {
		t.Errorf("the agent's profile: %+v", f)
	}

	key, err := os.ReadFile(paths.IdentityPath(f))
	if err != nil || !strings.Contains(string(key), `"build-bot-`) {
		t.Errorf("the agent's key: %v", err)
	}

	for _, secret := range []string{d.tokens[0], d.idToken} {
		if strings.Contains(said, secret) {
			t.Errorf("it printed a secret:\n%s", said)
		}
	}

	// The invitation is nowhere but in this process and on its way to the
	// directory: not in a file, and not where a child process sees it.
	err = filepath.WalkDir(os.Getenv("HOME"), func(path string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}

		if b, rerr := os.ReadFile(path); rerr != nil || bytes.Contains(b, []byte(d.tokens[0])) {
			t.Errorf("%s holds the invitation (%v)", path, rerr)
		}

		return nil
	})
	if err != nil || strings.Contains(strings.Join(os.Environ(), "\n"), d.tokens[0]) {
		t.Errorf("the invitation is in the environment, or a file cannot be read: %v", err)
	}

	if len(d.ended) != 0 {
		t.Errorf("it ended %v after a success", d.ended)
	}

	if !strings.Contains(said, "parley profile use build-bot") || !strings.Contains(said, "parley --profile sso agent remove") {
		t.Errorf("it said:\n%s", said)
	}

	if _, err := os.Stat(profile.DefaultPinPath()); err == nil {
		t.Error("it changed the machine's default without --use")
	}

	// The agent acts for itself now, and cannot make another one.
	agent := plugin.EnvFromProcess()
	if agent.Profile.Name != "build-bot" || plugin.UsesOIDC(agent) {
		t.Fatalf("this process acts as %s", agent.Profile.Name)
	}

	if err := agentCreate(context.Background(), agent, []string{"second"}, nil, &out); err == nil || !strings.Contains(err.Error(), "Only a person") {
		t.Errorf("an agent made an agent: %v", err)
	}
}

func TestAgentCreateNarrowsAndUses(t *testing.T) {
	env, d := agentWorld(t)
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"reader", "--caps", "read", "--use"}, nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	})

	if got := d.minted[0]["caps"].([]any); len(got) != 1 || got[0] != "read" {
		t.Errorf("caps %v", got)
	}

	if b, _ := os.ReadFile(profile.DefaultPinPath()); strings.TrimSpace(string(b)) != "reader" {
		t.Errorf("the default is %q", b)
	}
}

// What parley can refuse itself is refused before the directory is asked.
func TestAgentCreateRefusesFirst(t *testing.T) {
	for name, c := range map[string]struct {
		args  []string
		host  bool
		noTTY bool
		org   string
		want  string
	}{
		"no name":               {args: nil, org: "acme", want: "usage"},
		"two names":             {args: []string{"a", "b"}, org: "acme", want: "unexpected"},
		"a name in capitals":    {args: []string{"Bot"}, org: "acme", want: "32 characters"},
		"a long name":           {args: []string{strings.Repeat("a", 33)}, org: "acme", want: "32 characters"},
		"a path":                {args: []string{"a..b"}, org: "acme", want: "profile name"},
		"a profile that exists": {args: []string{"sso"}, org: "acme", want: "already has a profile sso"},
		"the old layout's name": {args: []string{"legacy"}, org: "acme", want: "already has a profile legacy"},
		"manage":                {args: []string{"bot", "--caps", "read,manage"}, org: "acme", want: `cannot hold "manage"`},
		"no caps":               {args: []string{"bot", "--caps", ","}, org: "acme", want: "empty"},
		"no organization":       {args: []string{"bot"}, want: "no organization yet"},
		"an agent session":      {args: []string{"bot"}, host: true, org: "acme", want: "in their own terminal"},
		"no terminal":           {args: []string{"bot"}, noTTY: true, org: "acme", want: "there is no terminal here"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d := agentWorld(t)
			env.Tenant = c.org
			if c.host {
				t.Setenv("CLAUDECODE", "1")
			}

			hasTerminal = func() bool { return !c.noTTY }
			err := agentCreate(context.Background(), env, c.args, nil, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}

			if len(d.minted) != 0 || len(d.exchanged) != 0 || !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("it asked the directory (%v) or made a profile (%v)", d.minted, profile.List())
			}
		})
	}
}

// No flag opens it, and the refusal names none: what an agent can type is not
// a person's word.
func TestNoFlagLetsAnAgentSessionMakeOrEndAnAgent(t *testing.T) {
	env, d := agentWorld(t)
	d.seats = []map[string]any{seat("bot-1", "agent", "acct-ana-1", "inv-9")}
	for _, where := range []string{"session", "no terminal"} {
		t.Setenv("CLAUDECODE", map[string]string{"session": "1"}[where])
		hasTerminal = func() bool { return where == "session" }
		for _, flags := range []plugin.ActAs{{}, {AsPerson: true, CrossTenant: true}} {
			plugin.SetActAs(flags)
			for _, err := range []error{
				agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}),
				agentRemove(context.Background(), env, []string{"bot-1", "--yes"}, nil, &bytes.Buffer{}),
				agentAttach(context.Background(), env, []string{"bot-1"}, nil, &bytes.Buffer{}),
			} {
				if !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "--") {
					t.Errorf("%s, %+v: %v", where, flags, err)
				}
			}
		}
	}

	if len(d.minted)+len(d.ended)+len(d.keyFor) != 0 {
		t.Errorf("minted %v, ended %v", d.minted, d.ended)
	}

	// To look is not to change.
	t.Setenv("CLAUDECODE", "1")
	if err := agentList(context.Background(), env, nil, &bytes.Buffer{}); err != nil {
		t.Errorf("list in an agent session: %v", err)
	}
}

// A refusal by the directory leaves no profile behind.
func TestAgentCreateRefusedByTheDirectory(t *testing.T) {
	for name, c := range map[string]struct {
		refuse func(http.ResponseWriter)
		want   string
	}{
		"not an admin, or not their organization": {func(w http.ResponseWriter) {
			writeCode(w, http.StatusForbidden, "identity_provider_session", "an identity provider session cannot do this")
		}, "Ask an administrator for an enrollment URL"},
		"as many agents as the organization permits": {func(w http.ResponseWriter) {
			writeJSONAnswer(w, http.StatusConflict, map[string]any{"error": "too many", "code": "sponsor_seat_limit", "limit": 50})
		}, "(the limit in acme is 50 agents for each member, and you have reached it). See your agents, and end one that you do not need: parley --profile sso agent list"},
		"the same without the number": {func(w http.ResponseWriter) {
			writeCode(w, http.StatusConflict, "sponsor_seat_limit", "no more than 50 agents")
		}, "(no more than 50 agents). See your agents"},
		"members make none here": {func(w http.ResponseWriter) {
			writeJSONAnswer(w, http.StatusConflict, map[string]any{"error": "the limit is 0", "code": "sponsor_seat_limit", "limit": 0})
		}, "(the limit is 0). This organization may not let its members make agents yet"},
		"a directory without this": {func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, "makes no agents from a person's sign-in"},
		"no token in the answer":   {func(w http.ResponseWriter) { writeJSONAnswer(w, http.StatusOK, map[string]any{}) }, "without an invitation"},
		"a flag for a token":       {func(w http.ResponseWriter) { writeJSONAnswer(w, http.StatusOK, map[string]any{"token": "--reset"}) }, "without an invitation"},
		"an error":                 {func(w http.ResponseWriter) { writeCode(w, http.StatusInternalServerError, "", "broken") }, "broken"},
	} {
		t.Run(name, func(t *testing.T) {
			env, d := agentWorld(t)
			d.refuse = c.refuse
			err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}

			if !slices.Equal(profile.List(), []string{"sso"}) {
				t.Errorf("profiles: %v", profile.List())
			}
		})
	}
}

func TestAgentCreateThatCannotEnrollCanBeRunAgain(t *testing.T) {
	env, d := agentWorld(t)
	d.dead = true
	err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{})
	if !errors.Is(err, enroll.ErrTokenRejected) || !strings.Contains(err.Error(), "run the command again") || strings.Contains(err.Error(), d.tokens[0]) {
		t.Fatalf("got %v", err)
	}

	if !slices.Equal(profile.List(), []string{"sso"}) {
		t.Fatalf("profiles: %v", profile.List())
	}

	if !slices.Equal(d.ended, []string{"invitations/inv-1"}) {
		t.Errorf("the unused invitation was not ended: %v", d.ended)
	}

	d.dead = false
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}); err != nil {
			t.Error(err)
		}
	})
}

// The key is there and only the check failed: the seat goes again, so the
// command can be run again.
func TestAgentCreateUndoesAnEnrolledSeat(t *testing.T) {
	env, d := agentWorld(t)
	d.revokedKeys = true
	var err error
	captureStdout(t, func() { err = agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}) })
	made := d.seats[0]["username"].(string)
	if err == nil || !strings.Contains(err.Error(), "The agent "+made+" is removed again") || !slices.Contains(d.ended, "members/"+made) {
		t.Errorf("got %v; ended %v", err, d.ended)
	}

	if now := plugin.EnvFromProcess(); !slices.Equal(profile.List(), []string{"sso"}) || now.Profile.Name != "sso" {
		t.Errorf("profiles %v; acts with %s", profile.List(), now.Profile.Name)
	}
}

func TestSponsorAway(t *testing.T) {
	for _, err := range []error{
		errors.New(`token exchange: HTTP 403: {"code":"sponsor_inactive","error":"the sponsor has not signed in"}`),
		&plugin.DirectoryError{Status: 403, Code: "sponsor_inactive"},
	} {
		if !plugin.SponsorAway(err) {
			t.Errorf("not seen: %v", err)
		}
	}

	if plugin.SponsorAway(nil) || plugin.SponsorAway(errors.New("no seat")) {
		t.Error("seen where it is not")
	}
}

// captureStdout is what f prints, its errors included.
func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	out, errs := captureOutput(t, func() error { f(); return nil })
	return out + errs
}

// The directory made the agent and its answer was lost: "no agent was made"
// would be wrong. The invitation ends also after Ctrl+C.
func TestAgentCreateSaysWhenASeatWasMade(t *testing.T) {
	env, d := agentWorld(t)
	d.lost = true
	d.seats = []map[string]any{seat("bot-other", "agent", "acct-ana-1", "inv-0")}
	err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{})
	made := d.seats[1]["username"].(string)
	if err == nil || !strings.Contains(err.Error(), "The agent "+made+" is removed again") || strings.Contains(err.Error(), "No agent was made") ||
		!slices.Equal(d.ended, []string{"invitations/inv-1", "members/" + made}) {
		t.Errorf("got %v; ended %v", err, d.ended)
	}

	d.keep = true
	if err = agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "parley --profile sso agent remove bot-") {
		t.Errorf("when it cannot be removed: %v", err)
	}

	d.blind = true
	if err = agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "could not see") || strings.Contains(err.Error(), "No agent was made") {
		t.Errorf("when it cannot look: %v", err)
	}

	if !slices.Equal(profile.List(), []string{"sso"}) {
		t.Errorf("profiles: %v", profile.List())
	}

	plugin.SetProfileFlag("")
	env, d = agentWorld(t)
	old := enrollAgent
	t.Cleanup(func() { enrollAgent = old })
	ctx, cancel := context.WithCancel(context.Background())
	enrollAgent = func(ctx context.Context, _ string, _ []string, _ string) (string, error) {
		cancel()
		return "", ctx.Err()
	}
	err = agentCreate(ctx, env, []string{"bot"}, nil, &bytes.Buffer{})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "No agent was made") || !slices.Equal(d.ended, []string{"invitations/inv-1"}) {
		t.Errorf("after ctrl+c: %v, ended %v", err, d.ended)
	}
}

func TestAgentListAndRemove(t *testing.T) {
	env, d := agentWorld(t)
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	})

	mine := d.seats[0]["username"].(string)
	retired := seat("gone-1", "agent", "acct-ana-1", "")
	retired["retired_at"] = "2026-12-19T11:00:00Z"
	d.seats = append(d.seats, seat("ben", "person", "", ""), seat("bens-bot", "agent", "acct-ben", ""), retired)
	list := func(args ...string) string {
		var out bytes.Buffer
		if err := agentList(context.Background(), env, args, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	host, _ := os.Hostname()
	if out := list(); !strings.Contains(out, mine) || !strings.Contains(out, " bot") || !strings.Contains(out, host) || strings.Contains(out, "ben") || strings.Contains(out, "gone-1") {
		t.Errorf("my agents:\n%s", out)
	}

	if out := list("--all"); !strings.Contains(out, "bens-bot") || !strings.Contains(out, "acct-ben") || strings.Contains(out, "person") || strings.Contains(out, "gone-1") {
		t.Errorf("all agents:\n%s", out)
	}

	// The directory tells a member who is not an admin no time.
	delete(d.seats[0], "created_at")
	if out := list(); strings.Contains(out, "0000") || strings.Contains(out, "0001") || !strings.Contains(out, "(none)") {
		t.Errorf("no time:\n%s", out)
	}

	remove := func(p *prompt, args ...string) (string, error) {
		var out bytes.Buffer
		err := agentRemove(context.Background(), env, args, p, &out)
		return out.String(), err
	}

	// Never a person's seat, and never without the name typed.
	for _, c := range []struct {
		p    *prompt
		args []string
		want string
	}{
		{nil, []string{"ben", "--yes"}, "has no agent ben"},
		{nil, []string{"bot"}, "--yes"},
		{answers("bot\nno\nno\n"), []string{"bot"}, "nothing changed"},
		{nil, nil, "needs one agent"},
	} {
		if _, err := remove(c.p, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v", c.args, err)
		}
	}

	if len(d.ended) != 0 {
		t.Fatalf("it ended %v", d.ended)
	}

	// Another person's agent is named as theirs before the question.
	theirs := answers("no\n")
	if _, err := remove(theirs, "bens-bot"); err == nil || !strings.Contains(theirs.out.(*bytes.Buffer).String(), "Agent bens-bot, made by acct-ben.") {
		t.Errorf("the question: %v %q", err, theirs.out)
	}

	// By its profile's name here.
	out, err := remove(answers(mine+"\n"), "bot")
	if err != nil || !strings.Contains(out, "(made by acct-ana-1)") || !slices.Equal(d.ended, []string{"members/" + mine}) || !strings.Contains(out, "is removed") || !strings.Contains(out, "parley profile remove bot") {
		t.Errorf("%v, ended %v:\n%s", err, d.ended, out)
	}

	// The channels of an agent that is gone stay with its person.
	d.ended, d.left = nil, 2
	if out, err = remove(nil, "bens-bot", "--yes"); err != nil || !slices.Equal(d.ended, []string{"members/bens-bot"}) || !strings.Contains(out, "is removed\nIt owned 2 of the channels and recordings here. They stay, and acct-ben can still open them.") {
		t.Errorf("%v, ended %v:\n%s", err, d.ended, out)
	}

	if out, err = remove(nil, mine, "--yes"); err != nil || !strings.Contains(out, "They stay, and you can still open them.") {
		t.Errorf("%v:\n%s", err, out)
	}

	// A seat that owns channels stays, and cannot sign in again.
	d.ended, d.owns, d.keys = nil, true, d.keys[:2]
	out, err = remove(nil, "bens-bot", "--yes")
	if want := []string{"authenticators/key-1?username=bens-bot", "authenticators/key-2?username=bens-bot"}; err != nil || !slices.Equal(d.ended, want) || !strings.Contains(out, "owns channels") || !strings.Contains(out, "(made by acct-ben)") || !strings.Contains(out, "gives its channels another owner; then run this command again") || strings.Contains(out, "cannot sign in again") || strings.Contains(out, "is removed") {
		t.Errorf("%v, ended %v:\n%s", err, d.ended, out)
	}
}

func TestAgentListWithNone(t *testing.T) {
	env, _ := agentWorld(t)
	var out bytes.Buffer
	if err := agentList(context.Background(), env, nil, &out); err != nil || !strings.Contains(out.String(), "no agents in acme are yours") {
		t.Errorf("%v %q", err, out.String())
	}
}

// A profile here has the name of somebody's whole agent name: the directory's
// name wins, so a name in the list always means that agent.
func TestAgentRemoveTakesTheDirectorysNameFirst(t *testing.T) {
	env, d := agentWorld(t)
	captureStdout(t, func() {
		if err := agentCreate(context.Background(), env, []string{"bot"}, nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	})

	d.seats = append(d.seats, seat("bot", "agent", "acct-ben", ""))
	if err := agentRemove(context.Background(), env, []string{"bot", "--yes"}, nil, &bytes.Buffer{}); err != nil || !slices.Equal(d.ended, []string{"members/bot"}) {
		t.Errorf("%v, ended %v", err, d.ended)
	}
}

// What an agent's invitation says about where it was made, so a person can
// tell a seat that a program made from one that a person made.
func TestMadeWhere(t *testing.T) {
	agentWorld(t)
	t.Setenv("PARLEY_SESSION", "")
	if _, ok := madeWhere()["made_in_session"]; ok {
		t.Error("a session with no session")
	}

	t.Setenv("PARLEY_SESSION", "job-7-"+strings.Repeat("x", 100))
	if got := madeWhere()["made_in_session"]; !strings.HasPrefix(got, "job-7-") || len(got) != 64 {
		t.Errorf("session %q", got)
	}

	shell := procsession.Owner{PID: 10, TTY: "ttys003"}
	if got := madeIn(shell, 11); got != "tty:ttys003" {
		t.Errorf("in a shell: %q", got)
	}

	if got := madeIn(shell, 10); got != "tty:ttys003 (opened for this command)" {
		t.Errorf("a terminal of its own: %q", got)
	}

	if got := madeIn(procsession.Owner{PID: 10}, 10); got != "proc:10" {
		t.Errorf("no terminal: %q", got)
	}
}
