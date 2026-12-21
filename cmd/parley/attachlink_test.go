package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

const helper = "acme.helper"

// linkWorld is a project on a machine where a person is signed in, and a link
// for the agent acme.helper from the page that names it.
func linkWorld(t *testing.T) (d *agentDirectory, shop, link string) {
	t.Helper()
	env, d, shop := inShop(t)
	d.enrolls.ActingClaims = map[string]any{"tenant": "acme"}
	return d, shop, env.Directory + "/enroll#" + d.enrolls.MintToken(helper, time.Minute) + "&agent=" + helper
}

// byLink runs the command with what a person types. "-" is nobody to ask.
func byLink(t *testing.T, typed string, args ...string) (said string, err error) {
	t.Helper()
	plugin.SetProfileFlag("")
	var out bytes.Buffer
	var p *prompt
	if typed != "-" {
		p = &prompt{in: answers(typed).in, out: &out}
	}

	said = captureStdout(t, func() { err = runAgent(context.Background(), append([]string{"attach"}, args...), p, &out) })
	said += out.String()
	for _, a := range args {
		if _, secret, ok := strings.Cut(a, "en_"); ok && len(secret) > 10 && (strings.Contains(said, secret[:10]) || err != nil && strings.Contains(readable(err).Error(), secret[:10])) {
			t.Errorf("the link is in:\n%s\n%v", said, err)
		}
	}

	return said, err
}

// untouched says that the machine is as it was.
func untouched(t *testing.T, shop string) {
	t.Helper()
	if got := profile.List(); !slices.Equal(got, []string{"sso"}) || chosenIn(t, "s-1", shop) != "sso" {
		t.Errorf("profiles %v, the project uses %s", got, chosenIn(t, "s-1", shop))
	}

	if left, _ := filepath.Glob(filepath.Join(profile.Home(), ".attach-*")); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}

func TestAttachByLink(t *testing.T) {
	d, shop, link := linkWorld(t)
	said, err := byLink(t, "1\n", link, "--project", "--caps", "read")
	if err != nil {
		t.Fatal(err)
	}

	if now := plugin.EnvFromProcess().Profile; now.Name != "sso" || !slices.Equal(d.askedCaps, []string{"read"}) {
		t.Errorf("this process goes on as %s (%s); the key may %v", now.Name, now.Source, d.askedCaps)
	}

	summary, after, _ := strings.Cut(said, "Go ahead?")
	has(t, summary, "make a key of the agent acme.helper at "+strings.TrimSuffix(strings.Split(link, "/enroll")[0], "/")+"\n", "in the profile acme.helper", "use the agent acme.helper in "+shop)
	has(t, after, "The agent acme.helper is ready, and it is used in "+shop)
	f, paths, err := profile.Load(helper)
	if err != nil || f.UsesOIDC() || f.Tenant != "acme" || f.Network.Scope != "loopback" || !holdsKey(helper, helper) {
		t.Fatalf("the profile: %+v, %v", f, err)
	}

	if fi, err := os.Stat(paths.IdentityPath(f)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the key: %v, %v", fi, err)
	}

	if chosenIn(t, "s-1", shop) != helper || !excluded(shop) || len(d.bearers) != 0 {
		t.Errorf("the project uses %s; the person's sign-in was used %d times", chosenIn(t, "s-1", shop), len(d.bearers))
	}

	// The machine has a key now: another link is not used.
	other := f.Directory + "/enroll#" + d.enrolls.MintToken(helper, time.Minute) + "&agent=" + helper
	said, err = byLink(t, "1\n", other, "--session", "s-9")
	if err != nil || d.enrolls.Enrolled != 1 || !strings.Contains(said, "that this machine has already, in the profile acme.helper. The link is not used") || chosenIn(t, "s-9", t.TempDir()) != helper {
		t.Errorf("again: %v, enrolled %d:\n%s", err, d.enrolls.Enrolled, said)
	}

	if _, err := byLink(t, "1\n", other, "--as", "b"); err == nil || !strings.Contains(err.Error(), "already, in profile acme.helper") {
		t.Errorf("under another name: %v", err)
	}
}

// A machine that has no parley profile, and no flag for the place.
func TestAttachByLinkOnANewMachineAsksWhere(t *testing.T) {
	d, shop, link := linkWorld(t)
	t.Setenv("PARLEY_HOME", t.TempDir())
	if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(profile.DefaultPinPath(), []byte("sso\n"), 0o600); err != nil { // for inProject's last check
		t.Fatal(err)
	}

	said, err := byLink(t, "1\n1\n", link)
	if err != nil || d.enrolls.Enrolled != 1 || !holdsKey(helper, helper) {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "Where is this agent used?", "This project: "+shop)
	if pin, _ := os.ReadFile(filepath.Join(shop, profile.ProjectFile)); strings.TrimSpace(string(pin)) != helper {
		t.Errorf("the project uses %q", pin)
	}
}

// The link is not used before the yes.
func TestAttachByLinkChangesNothingWithoutAYes(t *testing.T) {
	d, shop, link := linkWorld(t)
	for name, c := range map[string]struct {
		typed string
		args  []string
	}{"no": {"2\n", []string{"--project"}}, "the end of the input": {"", []string{"--project"}}, "at the place": {"", nil}} {
		said, err := byLink(t, c.typed, append([]string{link}, c.args...)...)
		if err != nil || !strings.Contains(said, "Nothing changed, and the link was not used.") {
			t.Errorf("%s: %v\n%s", name, err, said)
		}
	}

	if _, err := byLink(t, "-", link, "--project"); err == nil || !strings.Contains(err.Error(), "nobody to ask") {
		t.Errorf("nobody: %v", err)
	}

	untouched(t, shop)
	if d.enrolls.Enrolled != 0 {
		t.Error("the link was used")
	}
}

// A link that does not name the agent says so, and the directory names it.
func TestAttachByLinkWithoutAName(t *testing.T) {
	_, shop, link := linkWorld(t)
	link = strings.TrimSuffix(link, "&agent="+helper)
	said, err := byLink(t, "1\n", link, "--project")
	if err != nil || chosenIn(t, "s-1", shop) != helper {
		t.Fatalf("%v\n%s", err, said)
	}

	if strings.Count(said, "make a key of") != 1 {
		t.Errorf("one key, and not one line:\n%s", said)
	}

	has(t, said, "The link does not say the agent's name", "The agent of the link does not see its channels", "The agent acme.helper is ready")
}

// The page said one agent, and the directory gives another.
func TestAttachByLinkComparesTheName(t *testing.T) {
	d, shop, link := linkWorld(t)
	_, err := byLink(t, "1\n", strings.Replace(link, "&agent="+helper, "&agent=acme.other", 1), "--project")
	if err == nil || !strings.Contains(err.Error(), "for acme.other, and the directory gave a key of acme.helper") || !strings.Contains(err.Error(), "The new key is ended.") {
		t.Errorf("%v", err)
	}

	if want := []string{"authenticators/new-3?username=" + helper}; !slices.Equal(d.ended, want) {
		t.Errorf("ended %v", d.ended)
	}

	untouched(t, shop)
}

func TestAttachByLinkUndoes(t *testing.T) {
	for name, c := range map[string]struct {
		mut   func(d *agentDirectory, shop string)
		ended int
		want  string
	}{
		"the key does not sign in": {func(d *agentDirectory, _ string) { d.revokedKeys = true }, 0, "the new key does not work"},
		"the project cannot be written": {func(_ *agentDirectory, shop string) {
			if err := os.Mkdir(filepath.Join(shop, profile.ProjectFile), 0o755); err != nil {
				t.Fatal(err)
			}
		}, 1, "The new key is ended. The new profile is put aside. The link is used now."},
		"a used link":   {func(d *agentDirectory, _ string) { d.enrolls.Close(); d.enrolls = enroll.NewFakeDirectory() }, 0, "Make a new one. Nothing changed"},
		"a lost answer": {func(d *agentDirectory, _ string) { d.lost = true }, 0, "Nothing changed on this machine"},
	} {
		t.Run(name, func(t *testing.T) {
			d, shop, link := linkWorld(t)
			c.mut(d, shop)
			_, err := byLink(t, "1\n", link, "--project")
			if err == nil || !strings.Contains(err.Error(), c.want) || len(d.ended) != c.ended {
				t.Errorf("%v; ended %v", err, d.ended)
			}

			_ = os.Remove(filepath.Join(shop, profile.ProjectFile))
			untouched(t, shop)
		})
	}
}

func TestAttachByLinkRefusesFirst(t *testing.T) {
	d, shop, link := linkWorld(t)
	token := link[strings.Index(link, "en_"):strings.Index(link, "&")]
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no address":          {[]string{token}, "paste the whole enrollment URL"},
		"not a link":          {[]string{"https://directory.example/other#" + token}, "that is not an enrollment URL"},
		"a broken link":       {[]string{"https://directory.example\x7f/enroll#" + token}, "that is not an enrollment URL"},
		"no https":            {[]string{"http://directory.example/enroll#" + token}, "not safe"},
		"an invitation":       {[]string{strings.Replace(link, "#en_", "#in_", 1)}, "is an invitation"},
		"two places":          {[]string{link, "--project", "--default"}, "give one of"},
		"manage":              {[]string{link, "--project", "--caps", "manage"}, `cannot hold "manage"`},
		"a taken profile":     {[]string{link, "--project", "--as", "sso"}, "already has a profile sso"},
		"no name":             {[]string{link, "--project", "--as", "../x"}, "profile name"},
		"something after it":  {[]string{"bot", link}, "unexpected"},
		"a link as a session": {[]string{link, "--session", "x/" + token}, "is not a session id"},
	} {
		if _, err := byLink(t, "1\n1\n", c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	untouched(t, shop)
	if d.enrolls.Enrolled != 0 {
		t.Error("the link was used")
	}
}

// An agent session gets the command for its person, without the link.
func TestAttachByLinkIsForAPerson(t *testing.T) {
	d, shop, link := linkWorld(t)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	_, err := byLink(t, "1\n", link, "--project")
	if !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "&& parley agent attach '<link>' --project") || strings.Contains(err.Error(), "en_") {
		t.Errorf("%v", err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	hasTerminal = func() bool { return false }
	if _, err := byLink(t, "1\n", link, "--project"); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("no terminal: %v", err)
	}

	untouched(t, shop)
	if d.enrolls.Enrolled != 0 {
		t.Error("the link was used")
	}
}

func TestAttachByLinkWithAPassphrase(t *testing.T) {
	d, shop, link := linkWorld(t)
	old := askPassphrase
	t.Cleanup(func() { askPassphrase = old })
	var typed []string
	askPassphrase = func() (string, error) {
		next := typed[0]
		typed = typed[1:]
		return next, nil
	}

	dir, _, _ := strings.Cut(link, "/enroll")
	protected := func() string {
		return dir + "/enroll?p=1#" + d.enrolls.MintProtectedToken(helper, "two words", time.Minute) + "&agent=" + helper
	}

	typed = []string{"a", "b", "c", "two words"}
	if _, err := byLink(t, "1\n", protected(), "--project"); !errors.Is(err, enroll.ErrPassphraseInvalid) || len(typed) != 1 {
		t.Errorf("three wrong ones: %v, %d left", err, len(typed))
	}

	untouched(t, shop)
	typed = []string{"a", "two words"}
	said, err := byLink(t, "1\n", protected(), "--project")
	if err != nil || chosenIn(t, "s-1", shop) != helper || strings.Contains(said, "two words") {
		t.Errorf("%v\n%s", err, said)
	}

	has(t, said, "That is not the passphrase of this link.")
}

// The profile of an agent whose name cannot be one gets another name.
func TestProfileForAgent(t *testing.T) {
	linkWorld(t)
	for agent, want := range map[string]string{helper: helper, "sso": "sso-2", "Big Bot": "directory-example-com-agent", "../x": "directory-example-com-agent", "legacy": "directory-example-com-agent"} {
		if got := profileForAgent(agent, "https://directory.example.com"); got != want {
			t.Errorf("%s: %s, want %s", agent, got, want)
		}
	}
}

func TestReadableHidesAToken(t *testing.T) {
	const token = "en_AbCdEfGhIjKlMnOpQrStUvWx-_12"
	if got := readable(errors.New("https://d.example/enroll?p=1#" + token + "&agent=a: no")).Error(); got != "https://d.example/enroll?p=1#en_...&agent=a: no" {
		t.Error(got)
	}

	var out bytes.Buffer
	unknownCommand(&out, "https://d.example/enroll#"+token)
	if strings.Contains(out.String(), "AbCd") || readable(errors.New("the agent en_short stays")).Error() != "the agent en_short stays" {
		t.Error(out.String())
	}
}
