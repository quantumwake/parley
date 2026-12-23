package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/store"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// The 2026-12-05 incident, as a rig: an agent session whose own identity
// is an agent (agent-mac, tenant rellery) runs
// `parley --profile ana-statefs-io post general ...`, a profile that
// acts as a person's account in another org. Everything is local:
// a file store, a temp PARLEY_HOME, stubbed claims. Nothing reaches a
// directory.

const (
	rigSession = "0f1e2d3c-agent-session"
	rigPerson  = "acct-ana-1a2b"
	rigOrg     = "acme-1a2b3c"
	rigAgent   = "agent-mac"
	rigTenant  = "ana-at-example-com"
)

type gateRig struct {
	storeDir string
	home     Env // the session's own identity
	human    Env // a terminal in the same store, to make channels and count rows
	claims   map[string]Claims
}

func newGateRig(t *testing.T) *gateRig {
	t.Helper()
	t.Setenv("PARLEY_HOME", t.TempDir())
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	storeDir := t.TempDir()
	t.Setenv("STATEFS_AI_STORE", "file:"+storeDir)

	r := &gateRig{storeDir: storeDir, claims: map[string]Claims{}}
	r.home = r.identity(t, rigAgent, Profile{})
	r.home.Session = rigSession
	r.human = r.identity(t, "human-terminal", Profile{})
	r.claims[rigAgent] = Claims{Sub: rigAgent, Kind: "agent", Tenant: rigTenant}
	r.claims[rigPerson] = Claims{Sub: rigPerson, Kind: "person", Tenant: rigOrg, IsAdmin: true}

	host := "claude-code"
	prevHost, prevClaims, prevHome := agentHost, identityClaims, homeEnvOf
	agentHost = func() string { return host }
	identityClaims = func(_ context.Context, env Env) (Claims, error) {
		if cl, ok := r.claims[authorOf(env)]; ok {
			return cl, nil
		}

		return Claims{}, errors.New("no such identity in the rig")
	}
	homeEnvOf = func(Env) (Env, error) { return r.home, nil }
	t.Cleanup(func() {
		agentHost, identityClaims, homeEnvOf = prevHost, prevClaims, prevHome
		SetActAs(ActAs{})
	})

	// The channel exists, made from a terminal.
	agentHost = func() string { return "" }
	if err := CreateShared(context.Background(), r.human, "general", "", nil, io.Discard); err != nil {
		t.Fatal(err)
	}
	agentHost = func() string { return host }
	return r
}

// identity is an env acting as a fresh key file for user, in profile p.
func (r *gateRig) identity(t *testing.T, user string, p Profile) Env {
	t.Helper()
	dir := t.TempDir()
	f, _ := identityfile.Generate(user)
	if err := identityfile.Write(filepath.Join(dir, "identity"), f); err != nil {
		t.Fatal(err)
	}

	env := Env{DataDir: dir, IdentityPath: filepath.Join(dir, "identity"), Profile: p}
	if p.Named() {
		env.FileStore = "file:" + r.storeDir
	}

	return env
}

// switched is the agent session acting as user through `--profile name`.
func (r *gateRig) switched(t *testing.T, user string) Env {
	env := r.identity(t, user, Profile{Name: "ana-statefs-io", Source: profile.SourceFlag})
	env.Session = rigSession
	return env
}

// rows are the posts in general, oldest first.
func (r *gateRig) rows(t *testing.T) []event.Event {
	t.Helper()
	st, err := store.NewFile(r.storeDir)
	if err != nil {
		t.Fatal(err)
	}

	id, err := resolveShared(context.Background(), r.human, st, "general")
	if err != nil {
		t.Fatal(err)
	}

	var out []event.Event
	for e, err := range conversation.Attach(st, id).Scan(context.Background(), 0, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if e.IsPost() {
			out = append(out, e)
		}
	}

	return out
}

func allow(t *testing.T, d Delegation) {
	t.Helper()
	if err := writeDelegations(append(readDelegations(), d)); err != nil {
		t.Fatal(err)
	}
}

func TestAgentSessionWritesAsAnotherIdentity(t *testing.T) {
	now := time.Now()
	held := func(channels, kinds []string) Delegation {
		return Delegation{ID: "dlg-1", Session: rigSession, Profile: "ana-statefs-io", Channels: channels, Kinds: kinds, Created: now, Expires: now.Add(time.Hour)}
	}

	cases := []struct {
		name     string
		host     string // "" is a terminal
		user     string
		switched bool
		flags    ActAs
		deleg    *Delegation
		kind     string
		refused  string // a part of the refusal; "" is allowed
		via      bool
	}{
		{name: "terminal acts as a person", host: "-", user: rigPerson, switched: true, kind: "status"},
		{name: "agent session switches to a person", user: rigPerson, switched: true, kind: "status",
			refused: `refused: this is an agent session (claude-code) and profile "ana-statefs-io" acts as a person, acct-ana-1a2b (admin, tenant acme-1a2b3c). Post as that person only if they asked: add --as-person, or have them allow it for this session in their own terminal: parley delegate allow --profile ana-statefs-io --session 0f1e2d3c-agent-session`},
		{name: "--as-person", user: rigPerson, switched: true, flags: ActAs{AsPerson: true}, kind: "status", via: true},
		{name: "--cross-tenant does not cover a person", user: rigPerson, switched: true, flags: ActAs{CrossTenant: true}, kind: "status", refused: "acts as a person"},
		{name: "delegation for the channel and kind", user: rigPerson, switched: true, deleg: ptr(held([]string{"general"}, []string{"status"})), kind: "status", via: true},
		{name: "delegation with no bounds", user: rigPerson, switched: true, deleg: ptr(held(nil, nil)), kind: "comment", via: true},
		{name: "expired delegation", user: rigPerson, switched: true, deleg: ptr(Delegation{ID: "dlg-old", Session: rigSession, Profile: "ana-statefs-io", Created: now.Add(-9 * time.Hour), Expires: now.Add(-time.Hour)}), kind: "status", refused: "acts as a person"},
		{name: "delegation for another channel", user: rigPerson, switched: true, deleg: ptr(held([]string{"proposals"}, nil)), kind: "status", refused: "acts as a person"},
		{name: "delegation for another kind", user: rigPerson, switched: true, deleg: ptr(held(nil, []string{"comment"})), kind: "status", refused: "acts as a person"},
		{name: "delegation for another session", user: rigPerson, switched: true, deleg: ptr(Delegation{ID: "dlg-2", Session: "another-session", Profile: "ana-statefs-io", Created: now, Expires: now.Add(time.Hour)}), kind: "status", refused: "acts as a person"},
		{name: "delegation for another profile", user: rigPerson, switched: true, deleg: ptr(Delegation{ID: "dlg-3", Session: rigSession, Profile: "other", Created: now, Expires: now.Add(time.Hour)}), kind: "status", refused: "acts as a person"},
		{name: "another agent, same tenant", user: "agent-reviewer", switched: true, kind: "comment"},
		{name: "another agent, another tenant", user: "agent-elsewhere", switched: true, kind: "comment",
			refused: `refused: this is an agent session (claude-code) and profile "ana-statefs-io" acts in another tenant: agent-elsewhere (tenant other-org); this session's own identity, agent-mac, is in tenant ana-at-example-com. Post there only if the user asked: add --cross-tenant`},
		{name: "another agent, another tenant, --cross-tenant", user: "agent-elsewhere", switched: true, flags: ActAs{CrossTenant: true}, kind: "comment", via: true},
		{name: "an agent session acting as its own identity", user: rigAgent, kind: "comment"},
		{name: "an agent session whose own identity is a person", user: rigPerson, kind: "comment"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newGateRig(t)
			r.claims["agent-reviewer"] = Claims{Sub: "agent-reviewer", Kind: "agent", Tenant: rigTenant}
			r.claims["agent-elsewhere"] = Claims{Sub: "agent-elsewhere", Kind: "agent", Tenant: "other-org"}
			if c.host == "-" {
				agentHost = func() string { return "" }
			}

			env := r.switched(t, c.user)
			if !c.switched {
				env = r.identity(t, c.user, Profile{})
				env.Session = rigSession
				r.home = env
			}

			// An agent session on an agent key posts with a name (actingchange.go).
			if _, err := SetParticipant(env, "mac-agent"); err != nil {
				t.Fatal(err)
			}

			SetActAs(c.flags)
			if c.deleg != nil {
				allow(t, *c.deleg)
			}

			before := len(r.rows(t))
			var out bytes.Buffer
			err := Post(context.Background(), env, "general", c.kind, "the deploy is green", "", "", nil, &out)
			rows := r.rows(t)
			if c.refused != "" {
				if err == nil || !strings.Contains(err.Error(), c.refused) || !errors.Is(err, ErrActAsRefused) {
					t.Fatalf("want a refusal containing\n%s\ngot %v", c.refused, err)
				}

				if len(rows) != before {
					t.Fatalf("a refused write sent a row: %d -> %d", before, len(rows))
				}

				return
			}

			if err != nil {
				t.Fatalf("want the post allowed, got %v", err)
			}

			if len(rows) != before+1 {
				t.Fatalf("want one new row, got %d -> %d", before, len(rows))
			}

			got := rows[len(rows)-1].Via
			if !c.via {
				if got != nil {
					t.Fatalf("want no via stamp, got %+v", got)
				}

				return
			}

			want := event.Via{Host: "claude-code", Session: rigSession, Agent: rigAgent}
			if got == nil || *got != want {
				t.Fatalf("via = %+v, want %+v", got, want)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

// Every write the gate covers is refused before it acts, not only posts.
func TestEveryWriteIsGated(t *testing.T) {
	r := newGateRig(t)
	env := r.switched(t, rigPerson)
	ctx := context.Background()
	writes := map[string]func() error{
		"create":   func() error { return CreateShared(ctx, env, "new-channel", "", nil, io.Discard) },
		"join":     func() error { return Join(ctx, env, "general", "full", "all", "", io.Discard) },
		"leave":    func() error { return Leave(env, "general", io.Discard) },
		"grant":    func() error { return GrantAccess(ctx, env, "general", "someone", "read", io.Discard) },
		"delete":   func() error { return DeleteConversation(ctx, env, "general", io.Discard) },
		"describe": func() error { return Describe(ctx, env, "general", "t", "", nil, io.Discard) },
		"classify": func() error { return Classify(ctx, env, false, io.Discard) },
		"claim": func() error {
			return Post(ctx, env, "general", "claim", "mine", "", "", nil, io.Discard, WithSubject("x"))
		},
	}

	for name, write := range writes {
		if err := write(); !errors.Is(err, ErrActAsRefused) {
			t.Errorf("%s: want a refusal, got %v", name, err)
		}
	}

	if _, err := os.Stat(subFile(env, "general")); !os.IsNotExist(err) {
		t.Error("a refused join wrote a subscription")
	}
}

func TestReadsAreNeverGated(t *testing.T) {
	r := newGateRig(t)
	env := r.switched(t, rigPerson)
	ctx := context.Background()
	var out bytes.Buffer
	if err := Read(ctx, env, "general", 0, true, 0, &out); err != nil {
		t.Fatalf("read: %v", err)
	}

	if err := ListShared(ctx, env, "", "", &out); err != nil {
		t.Fatalf("list: %v", err)
	}

	if _, _, err := ReadPosts(ctx, env, "general", 0, 0); err != nil {
		t.Fatalf("read posts: %v", err)
	}

	if err := Classify(ctx, env, true, &out); errors.Is(err, ErrActAsRefused) {
		t.Fatalf("classify --dry-run writes nothing and is not gated: %v", err)
	}
}

func TestDelegateAllowIsRefusedInAnAgentSession(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	prev := agentHost
	t.Cleanup(func() { agentHost = prev })

	agentHost = func() string { return "claude-code" }
	_, err := AllowDelegation(DelegationRequest{Session: rigSession, Profile: profile.Legacy})
	if !errors.Is(err, ErrActAsRefused) || !strings.Contains(err.Error(), "cannot allow itself") {
		t.Fatalf("want the agent refused, got %v", err)
	}

	if _, err := os.Stat(delegationsPath()); !os.IsNotExist(err) {
		t.Fatal("a refused allow wrote the delegations file")
	}

	agentHost = func() string { return "" }
	if _, err := AllowDelegation(DelegationRequest{Session: rigSession, Profile: profile.Legacy, For: 8 * 24 * time.Hour}); err == nil {
		t.Fatal("want a delegation past seven days refused")
	}

	if _, err := AllowDelegation(DelegationRequest{Profile: profile.Legacy}); err == nil {
		t.Fatal("want a delegation with no session refused")
	}

	d, err := AllowDelegation(DelegationRequest{Session: rigSession, Profile: profile.Legacy, Channels: []string{"general"}, Kinds: []string{"post.status"}})
	if err != nil {
		t.Fatal(err)
	}

	if got := d.Expires.Sub(d.Created); got != DelegationDefault {
		t.Fatalf("default length %s, want %s", got, DelegationDefault)
	}

	if d.Kinds[0] != "status" {
		t.Fatalf("kinds are stored without post.: %v", d.Kinds)
	}

	fi, err := os.Stat(delegationsPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("delegations file mode %v (%v), want 0600", fi.Mode().Perm(), err)
	}

	if got := Delegations(rigSession); len(got) != 1 || got[0].ID != d.ID {
		t.Fatalf("list: %+v", got)
	}

	// An agent may end its delegation; only granting is a person's.
	agentHost = func() string { return "claude-code" }
	if n, err := RevokeDelegations(d.ID, "", false); err != nil || n != 1 || len(Delegations("")) != 0 {
		t.Fatalf("revoke: %d %v", n, err)
	}
}

// A person-kind approval stamped via an agent session counts as the
// agent's: it does not open a gate that needs that person (design 08).
func TestAViaStampedPersonApprovalDoesNotOpenAPersonGate(t *testing.T) {
	fold := func(via *event.Via) *WorkItem {
		l := newWorkLog()
		content := func(m map[string]any) json.RawMessage { b, _ := json.Marshal(m); return b }
		req := event.Event{ID: "01JREQ0000000000000000000A", Kind: event.KindPostRequest, Identity: "agent-planner", Content: content(map[string]any{"text": "ship it", "stage": "review"})}
		claim := event.Event{ID: "01JCLM0000000000000000000A", Kind: event.KindPostClaim, Identity: "agent-builder", SessionID: "builder", ParentID: req.ID, ReplyTo: req.ID, Content: content(map[string]any{"text": "mine"})}
		pass := event.Event{ID: "01JPAS0000000000000000000A", Kind: event.KindPostAssessment, Identity: rigPerson, By: rigPerson, SessionID: rigSession, ParentID: claim.ID, ReplyTo: claim.ID, Via: via, Content: content(map[string]any{"mark": "verified"})}
		for i, e := range []event.Event{req, claim, pass} {
			l.apply(e, int64(i+1))
		}

		return l.Items[req.ID]
	}

	gate := moveGate{Gate: gateApproval, Approvers: []string{rigPerson}}
	if why := gateRefusal(fold(nil), gate); why != "" {
		t.Fatalf("the person's own approval must open the gate: %s", why)
	}

	why := gateRefusal(fold(&event.Via{Host: "claude-code", Session: rigSession, Agent: rigAgent}), gate)
	if !strings.Contains(why, "no approver") {
		t.Fatalf("a via-stamped approval opened the person's gate: %q", why)
	}

	// With no agent identity to name, it still is not the person's.
	why = gateRefusal(fold(&event.Via{Host: "claude-code", Session: rigSession}), gate)
	if !strings.Contains(why, "no approver") {
		t.Fatalf("a via-stamped approval with no agent opened the person's gate: %q", why)
	}
}

func TestAMissingChannelNamesTheTenant(t *testing.T) {
	r := newGateRig(t)
	ctx := context.Background()
	st, _ := store.NewFile(r.storeDir)

	_, err := resolveShared(ctx, r.home, st, "nowhere")
	if err == nil || !strings.Contains(err.Error(), `"nowhere" in tenant ana-at-example-com`) {
		t.Fatalf("want the tenant named: %v", err)
	}

	for _, hint := range []string{"profile", "identity", "--"} {
		if strings.Contains(err.Error(), hint) {
			t.Fatalf("an agent session was pointed at another %q: %v", hint, err)
		}
	}

	agentHost = func() string { return "" }
	_, err = resolveShared(ctx, r.home, st, "nowhere")
	if err == nil || !strings.Contains(err.Error(), "parley profile list") {
		t.Fatalf("a terminal gets the hint: %v", err)
	}
}

func TestViaRendering(t *testing.T) {
	e := event.Event{ID: "01JX0000000000000000000000", Kind: event.KindPostComment, Identity: rigPerson, SessionID: rigSession, Content: json.RawMessage(`{"text":"hi"}`)}
	before := formatPost(e, "general", 7, 0)
	if want := "post.comment acct-ana-1a2b#0f1e2d3c (01JX0000000000000000000000) @7: hi"; before != want {
		t.Fatalf("a row with no via renders as before:\n got %s\nwant %s", before, want)
	}

	e.Via = &event.Via{Host: "claude-code", Session: rigSession, Agent: rigAgent}
	if got := formatPost(e, "general", 7, 0); !strings.Contains(got, "acct-ana-1a2b#0f1e2d3c (via claude-code session 0f1e2d3c, agent agent-mac)") {
		t.Fatalf("via not shown: %s", got)
	}

	// The member's read path can hand the via back as a JSON string; an
	// old reader ignores it, and garbage drops the field, not the row.
	got, err := event.FromRecord(map[string]any{"event_id": e.ID, "kind": "post.comment", "source": "claude-code", "ts_ms": 1, "via": `{"host":"codex","session":"s1"}`})
	if err != nil || got.Via == nil || got.Via.Host != "codex" {
		t.Fatalf("string via: %+v %v", got.Via, err)
	}

	got, err = event.FromRecord(map[string]any{"event_id": e.ID, "kind": "post.comment", "source": "claude-code", "ts_ms": 1, "via": 42})
	if err != nil || viaAuthor(got.Via, got.By) != "" {
		t.Fatalf("garbage via: %+v %v", got.Via, err)
	}
}
