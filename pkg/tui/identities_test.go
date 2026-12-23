package tui

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

const kindDirectory = "http://127.0.0.1:30080"

// identitiesWorld is a throwaway HOME with two profiles: "kind" (keypair,
// alice its default and bot a named identity) which the TUI runs in, and
// "sso" (oidc, never signed in). Nothing outside t.TempDir() is touched.
func identitiesWorld(t *testing.T) plugin.Env {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "PARLEY_PROFILE", "PARLEY_SESSION", "PARLEY_IDENTITY", "CLAUDE_SESSION_ID"} {
		t.Setenv(k, "")
	}
	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })

	if err := profile.Create(profile.File{Name: "kind", Directory: kindDirectory, Network: profile.Network{Scope: "loopback"}}); err != nil {
		t.Fatal(err)
	}

	sso := profile.File{Name: "sso", Directory: "http://127.0.0.1:1", Network: profile.Network{Scope: "loopback"},
		Auth: profile.Auth{Kind: profile.AuthOIDC, Issuer: "http://127.0.0.1:2", ClientID: "parley"}}
	if err := profile.Create(sso); err != nil {
		t.Fatal(err)
	}

	paths := profile.PathsFor("kind")
	writeIdentity(t, paths.DefaultIdentity, "alice")
	writeIdentity(t, filepath.Join(paths.Identities, "bot", "identity"), "bot")
	t.Setenv("PARLEY_PROFILE", "kind")
	return plugin.EnvFromProcess()
}

func writeIdentity(t *testing.T, path, username string) {
	t.Helper()
	f, err := identityfile.Generate(username)
	if err != nil {
		t.Fatal(err)
	}

	f.Directory = kindDirectory
	if err := identityfile.Write(path, f); err != nil {
		t.Fatal(err)
	}
}

// rowNamed is the row for a profile ("" name) or an identity in it.
func rowNamed(t *testing.T, rows []idRow, prof, name string) (int, idRow) {
	t.Helper()
	for i, r := range rows {
		if r.Profile == prof && r.Name == name {
			return i, r
		}
	}

	t.Fatalf("no row %s/%s in %+v", prof, name, rows)
	return 0, idRow{}
}

// The screen lists every profile with its auth kind, and the identities
// of the one this TUI runs in, marking the one this session acts as.
func TestTheIdentitiesScreenListsProfilesAndIdentities(t *testing.T) {
	env := identitiesWorld(t)
	rows := identityRows(env, env)

	_, kind := rowNamed(t, rows, "kind", "")
	_, alice := rowNamed(t, rows, "kind", "default")
	_, bot := rowNamed(t, rows, "kind", "bot")
	_, sso := rowNamed(t, rows, "sso", "")
	if !kind.Here || kind.Auth != "keypair" || sso.Here || sso.Auth != "oidc" {
		t.Fatalf("profile rows: kind %+v, sso %+v", kind, sso)
	}

	// The layout from before profiles is listed only where it has a key.
	if rows[0].Profile == profile.Legacy {
		t.Fatalf("an empty legacy layout is listed: %+v", rows[0])
	}

	writeIdentity(t, filepath.Join(os.Getenv("HOME"), ".statefs", "identity"), "old")
	if _, legacy := rowNamed(t, identityRows(env, env), profile.Legacy, ""); legacy.Here {
		t.Fatalf("legacy row: %+v", legacy)
	}

	if alice.Username != "alice" || !alice.Acting || !alice.Viewing || bot.Username != "bot" || bot.Acting || bot.Viewing {
		t.Fatalf("identity rows: alice %+v, bot %+v", alice, bot)
	}

	out := identitiesPanel(rows, 0, 120, plugin.MachineView{}, "")
	for _, want := range []string{"signs in to 127.0.0.1:30080", "kind", "sso", "login", "key", "in use here", "key default · alice · this session acts as it", "bot"} {
		if !strings.Contains(visible(out), want) {
			t.Fatalf("the identities screen does not say %q:\n%s", want, visible(out))
		}
	}
}

// Enter on another identity browses its channels in this TUI only: the
// next screen reads as bot, and nothing on disk changes, so the session
// and the machine still act as alice.
func TestBrowsingAsAnIdentityChangesNothingOnDisk(t *testing.T) {
	env := identitiesWorld(t)
	before := snapshot(t, os.Getenv("HOME"))

	m := model{env: env, view: viewIdentities, ids: identityRows(env, env)}
	m.cursor, _ = rowNamed(t, m.ids, "kind", "bot")
	next, cmd := m.identityEnter()
	got := next.(model)
	if got.view != viewList || cmd == nil || got.channelEnv().IdentityPath != filepath.Join(profile.PathsFor("kind").Identities, "bot", "identity") {
		t.Fatalf("enter on bot: view %d, cmd %v, channels as %q", got.view, cmd != nil, got.channelEnv().IdentityPath)
	}

	if got.env.IdentityPath != env.IdentityPath || got.viewingAs() != "bot" {
		t.Fatalf("the session's own env moved to %q (viewing %q)", got.env.IdentityPath, got.viewingAs())
	}

	if !strings.Contains(visible(got.chrome(120)), "channels as bot") {
		t.Fatalf("the title does not say whose channels these are: %q", visible(got.chrome(120)))
	}

	// A list read as alice that arrives late is not shown as bot's.
	stale, _ := got.Update(listMsg{rows: []plugin.SharedRow{{Name: "alice-only"}}, as: env.IdentityPath})
	if len(stale.(model).rows) != 0 {
		t.Fatal("a list read as the session's identity was shown as bot's")
	}

	if after := snapshot(t, os.Getenv("HOME")); !slices.Equal(before, after) {
		t.Fatalf("browsing wrote to disk:\nbefore %v\nafter  %v", before, after)
	}

	if now := plugin.EnvFromProcess(); now.IdentityPath != env.IdentityPath {
		t.Fatalf("the machine now acts as %q", now.IdentityPath)
	}

	// Enter on the session's own identity browses as it again.
	got.view = viewIdentities
	got.ids = identityRows(got.env, got.channelEnv())
	got.cursor, _ = rowNamed(t, got.ids, "kind", "default")
	back, _ := got.identityEnter()
	if back.(model).viewer != nil {
		t.Fatal("enter on the session's identity kept browsing as bot")
	}
}

// Enter on another profile runs that profile's own TUI, by --profile for
// that one command: no pin, no default changed.
func TestEnterOnAnotherProfileRunsItsOwnTUI(t *testing.T) {
	env := identitiesWorld(t)
	env.Self = "/opt/parley/bin/parley"
	m := model{env: env, view: viewIdentities, ids: identityRows(env, env)}
	m.cursor, _ = rowNamed(t, m.ids, "sso", "")
	next, cmd := m.identityEnter()
	if cmd == nil || next.(model).view != viewIdentities {
		t.Fatalf("enter on sso: cmd %v, view %d", cmd != nil, next.(model).view)
	}

	if got := profileTUI(env.Self, "sso").Args; !slices.Equal(got, []string{"/opt/parley/bin/parley", "--profile", "sso", "tui"}) {
		t.Fatalf("runs %q", got)
	}

	back, _ := next.(model).Update(profileExitMsg{name: "sso"})
	if !strings.Contains(back.(model).flash, "back from profile sso") {
		t.Fatalf("flash %q", back.(model).flash)
	}
}

// Four tabs: CHANNELS, ACCOUNTS, SESSIONS, SETTINGS, then CHANNELS again; the
// stream is a part of CHANNELS, not a tab stop. ACCOUNTS reads the profiles.
func TestTabReachesTheIdentitiesScreen(t *testing.T) {
	env := identitiesWorld(t)
	m := model{env: env, view: viewList}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if got := next.(model); got.view != viewIdentities || len(got.ids) == 0 {
		t.Fatalf("tab from channels: view %d, %d rows", got.view, len(got.ids))
	}

	for _, want := range []view{viewSeats, viewControls, viewList} {
		next, _ = next.(model).Update(tea.KeyMsg{Type: tea.KeyTab})
		if next.(model).view != want {
			t.Fatalf("tab: view %d, want %d", next.(model).view, want)
		}
	}

	m.view = viewStream
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyTab})
	if next.(model).view != viewIdentities {
		t.Errorf("tab from a conversation: view %d", next.(model).view)
	}

	for d, want := range map[string]view{"1": viewList, "2": viewIdentities, "3": viewSeats, "4": viewControls} {
		next, _ = model{env: env, view: viewSeats}.Update(key(d))
		if next.(model).view != want {
			t.Errorf("%s: view %d, want %d", d, next.(model).view, want)
		}
	}

	head := xansi.Strip(model{env: env, view: viewList, width: 140}.chrome(140))
	if !strings.Contains(head, "1 CHANNELS  2 ACCOUNTS  3 SESSIONS  4 SETTINGS") || strings.Contains(head, "ACCOUNT ") || strings.Contains(head, "5 ") {
		t.Errorf("the tabs: %s", head)
	}
}

// snapshot is every file under root with its size and modification time.
func snapshot(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		out = append(out, fmt.Sprintf("%s %s %d", path, info.ModTime().Format(time.RFC3339Nano), info.Size()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}
