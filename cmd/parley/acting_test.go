package main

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

	"github.com/quantumwake/parley/pkg/plugin"
)

// pinWorld is keypairWorld with a file store, so a post is read back
// without a member: alice is the profile's default, bot a named identity,
// and conversation "pins" exists, created by alice. Nothing leaves
// t.TempDir() and nothing dials beyond the loopback fake directory.
func pinWorld(t *testing.T) plugin.Env {
	t.Helper()
	keypairWorld(t, "--allow-env-override")
	t.Setenv("STATEFS_AI_STORE", "file:"+filepath.Join(t.TempDir(), "store"))
	if err := cmdConversation(context.Background(), []string{"create", "pins"}); err != nil {
		t.Fatalf("create: %v", err)
	}

	return plugin.EnvFromProcess()
}

// postAs posts text to "pins" with the CLI's own argument parsing, extra
// flags appended, and answers the identity the store recorded for it.
func postAs(t *testing.T, env plugin.Env, text string, extra ...string) string {
	t.Helper()
	// An agent session posts with a name (pkg/plugin/actingchange.go).
	if s := plugin.SessionFromEnv(); s != "" {
		e := plugin.EnvFromProcess()
		e.Session = s
		if _, err := plugin.SetParticipant(e, "tester"); err != nil {
			t.Fatal(err)
		}
	}

	args := append([]string{"post", "pins", "--text", text}, extra...)
	if err := cmdConversation(context.Background(), args); err != nil {
		t.Fatalf("post %q: %v", text, err)
	}

	var out bytes.Buffer
	if err := plugin.Replay(context.Background(), env, "pins", 0, true, "", &out); err != nil {
		t.Fatalf("replay: %v", err)
	}

	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var row struct {
			Identity string          `json:"identity"`
			Content  json.RawMessage `json:"content"`
		}
		if json.Unmarshal([]byte(line), &row) == nil && strings.Contains(string(row.Content), text) {
			return row.Identity
		}
	}

	t.Fatalf("post %q is not in the conversation:\n%s", text, out.String())
	return ""
}

// The worked example: in a session pinned to bot, `parley post` posts as
// bot, as the session's MCP tools and wait already did. Before, it posted
// as alice, the profile's default.
func TestPostFollowsTheSessionPin(t *testing.T) {
	env := pinWorld(t)
	if got := postAs(t, env, "no session, no pin"); got != "alice" {
		t.Fatalf("outside a session with no pin, post acted as %q; want alice as before", got)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-pinned")
	if err := cmdIdentity(context.Background(), []string{"use", "bot", "--session"}); err != nil {
		t.Fatal(err)
	}

	if got := postAs(t, env, "pinned session"); got != "bot" {
		t.Fatalf("in a session pinned to bot, post acted as %q", got)
	}

	if mcp := plugin.ActingEnv(env); plugin.Username(mcp) != "bot" {
		t.Fatalf("the shared resolver (wait, tui, MCP) acts as %q; the CLI must agree", plugin.Username(mcp))
	}

	// An explicit --identity beats the pin.
	if got := postAs(t, env, "flag wins", "--identity", "default"); got != "alice" {
		t.Fatalf("--identity default in a pinned session acted as %q", got)
	}

	// Another session on the same machine is not pinned.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-other")
	if got := postAs(t, env, "other session"); got != "alice" {
		t.Fatalf("an unpinned session acted as %q", got)
	}
}

// The project pin applies in its directory, with or without a session,
// and a session pin beats it.
func TestPostFollowsTheProjectPinBelowTheSessionPin(t *testing.T) {
	env := pinWorld(t)
	if err := cmdIdentity(context.Background(), []string{"use", "bot", "--project"}); err != nil {
		t.Fatal(err)
	}

	if got := postAs(t, env, "project pin"); got != "bot" {
		t.Fatalf("with .parley-identity naming bot, post acted as %q", got)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-project")
	if err := cmdIdentity(context.Background(), []string{"use", "default", "--session"}); err != nil {
		t.Fatal(err)
	}

	if got := postAs(t, env, "session over project"); got != "alice" {
		t.Fatalf("a session pin to default under a project pin to bot acted as %q", got)
	}
}

// `identity use` writes the pin and the default; the pin it is changing
// never decides what it writes. Re-pinning a pinned session, and moving
// the machine default while a session pin holds, both land as asked.
func TestIdentityUseIsNotSteeredByThePin(t *testing.T) {
	env := pinWorld(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-repin")
	for _, step := range []struct{ name, want string }{{"bot", "bot"}, {"default", "alice"}, {"bot", "bot"}} {
		if err := cmdIdentity(context.Background(), []string{"use", step.name, "--session"}); err != nil {
			t.Fatal(err)
		}

		if got := postAs(t, env, "repin "+step.name+step.want); got != step.want {
			t.Fatalf("after identity use %s --session, post acted as %q", step.name, got)
		}
	}

	// The machine default moves to bot and back to default under the pin. That
	// is for a person: the same session, with no agent host.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("PARLEY_SESSION", "sess-repin")
	if err := cmdIdentity(context.Background(), []string{"use", "bot"}); err != nil {
		t.Fatal(err)
	}

	if got := plugin.IdentityName(plugin.EnvFromProcess()); got != "bot" {
		t.Fatalf("identity use bot (machine) under a session pin set the default to %q", got)
	}

	if err := cmdIdentity(context.Background(), []string{"use", "default"}); err != nil {
		t.Fatal(err)
	}

	if got := plugin.IdentityName(plugin.EnvFromProcess()); got != "default" {
		t.Fatalf("identity use default (machine) under a session pin to bot set the default to %q", got)
	}

	if got := postAs(t, env, "session pin still holds"); got != "bot" {
		t.Fatalf("after moving the machine default, the session pin to bot no longer applied: %q", got)
	}
}

// With no session and no project pin, every converted command builds the
// same env it built before: the resolver adds nothing.
func TestNoPinIsTheOldEnv(t *testing.T) {
	_ = pinWorld(t)
	before := plugin.EnvFromProcess()
	after := actingEnv()
	if after.IdentityPath != before.IdentityPath || after.Directory != before.Directory || after.Tenant != before.Tenant || after.Profile.Label() != before.Profile.Label() {
		t.Fatalf("with no pin the acting env changed:\nbefore %+v\nafter  %+v", before, after)
	}

	if _, err := os.Stat(".parley-identity"); err == nil {
		t.Fatal("the test directory holds a project pin")
	}
}

// stdoutOf runs fn and answers what it printed to stdout.
func stdoutOf(t *testing.T, fn func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	stdout := os.Stdout
	os.Stdout = w
	runErr := fn()
	os.Stdout = stdout
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if runErr != nil {
		t.Fatalf("%v\n%s", runErr, out)
	}

	return string(out)
}

// The status line names the identity the session posts as, and
// `identity list` marks it and says which pin chose it.
func TestStatusLineAndIdentityListFollowThePin(t *testing.T) {
	_ = pinWorld(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-line")
	line := stdoutOf(t, func() error { return cmdStatusLine(nil) })
	if !strings.Contains(line, "alice") {
		t.Fatalf("unpinned status line: %q", line)
	}

	if err := cmdIdentity(context.Background(), []string{"use", "bot", "--session"}); err != nil {
		t.Fatal(err)
	}

	line = stdoutOf(t, func() error { return cmdStatusLine(nil) })
	if !strings.Contains(line, "bot") || strings.Contains(line, "alice") {
		t.Fatalf("status line in a session pinned to bot: %q", line)
	}

	list := stdoutOf(t, func() error { return cmdIdentity(context.Background(), []string{"list"}) })
	if !strings.Contains(list, "* bot") || strings.Contains(list, "* default") || !strings.Contains(list, "(* is chosen by session pin; the profile's default is default)") {
		t.Fatalf("identity list in a session pinned to bot:\n%s", list)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	list = stdoutOf(t, func() error { return cmdIdentity(context.Background(), []string{"list"}) })
	if !strings.Contains(list, "* default") || strings.Contains(list, "chosen by") {
		t.Fatalf("identity list outside the session:\n%s", list)
	}
}

// An agent session on an agent key with no name cannot post: its post would
// look like that of every other session of the key.
func TestAnAgentSessionWithNoNameCannotPost(t *testing.T) {
	pinWorld(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-no-name")
	err := cmdConversation(context.Background(), []string{"post", "pins", "--text", "who am I"})
	if !errors.Is(err, plugin.ErrNoName) || !strings.Contains(err.Error(), "parley participant <name>") {
		t.Fatalf("no name: %v", err)
	}

	// A script on the same machine is not changed.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if err := cmdConversation(context.Background(), []string{"post", "pins", "--text", "from a script"}); err != nil {
		t.Errorf("a script: %v", err)
	}
}

// The roster: the user adds and removes names; an agent session is refused.
func TestTheRosterCommand(t *testing.T) {
	pinWorld(t)
	if err := cmdRoster([]string{"add", "plumb", "--identity", "nosuch"}); err == nil || !strings.Contains(err.Error(), "no such profile") {
		t.Errorf("a profile that is not here: %v", err)
	}

	if err := cmdRoster([]string{"add", "plumb"}); err == nil {
		t.Error("a name with no identity")
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "sess-roster")
	if err := cmdRoster([]string{"add", "plumb", "--identity", plugin.CurrentProfile().Name}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("an agent session: %v", err)
	}

	if err := cmdRoster([]string{"remove", "plumb"}); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("an agent session removes a name: %v", err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	name := plugin.CurrentProfile().Name
	if err := cmdRoster([]string{"add", "plumb", "--identity", name, "--identity", name + "/bot"}); err != nil {
		t.Fatal(err)
	}

	r, ok, err := plugin.LoadRoster()
	if err != nil || !ok || strings.Join(r.Participants["plumb"].Identities, ",") != name+","+name+"/bot" {
		t.Fatalf("%+v %v %v", r, ok, err)
	}

	if err := cmdRoster([]string{"remove", "plumb", "--identity", name}); err != nil {
		t.Fatal(err)
	}

	if r, _, _ := plugin.LoadRoster(); strings.Join(r.Participants["plumb"].Identities, ",") != name+"/bot" {
		t.Errorf("after one remove: %+v", r)
	}

	if err := cmdRoster([]string{"remove", "plumb"}); err != nil {
		t.Fatal(err)
	}

	if r, _, _ := plugin.LoadRoster(); len(r.Participants) != 0 {
		t.Errorf("after the remove: %+v", r)
	}

	// A roster that cannot be read: add and remove stop, say where and what
	// to do, and do not write over it.
	broken := []byte("{not json")
	if err := os.WriteFile(plugin.RosterPath(), broken, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{"add", "tern", "--identity", name}, {"remove", "plumb"}} {
		err := cmdRoster(args)
		if err == nil || !strings.Contains(err.Error(), plugin.RosterPath()) || !strings.Contains(err.Error(), "repair the file, or remove it") {
			t.Errorf("roster %s on a broken roster: %v", args[0], err)
		}

		if b, _ := os.ReadFile(plugin.RosterPath()); string(b) != string(broken) {
			t.Errorf("roster %s wrote over a broken roster: %s", args[0], b)
		}
	}
}

// Q3: a placement for the machine or a project says that an open agent
// session keeps its identity.
func TestAPlacementSaysOpenSessionsKeepTheirIdentity(t *testing.T) {
	for _, a := range []agentPlace{{use: true}, {project: true, dir: "/p"}} {
		var b strings.Builder
		a.say("bot", &b)
		if !strings.Contains(b.String(), "An agent session that is open") || !strings.Contains(b.String(), "keeps its identity; a new one uses bot") {
			t.Errorf("%+v: %s", a, b.String())
		}
	}
}
