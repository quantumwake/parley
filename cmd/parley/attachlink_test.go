package main

import (
	"bufio"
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
	"github.com/quantumwake/statefs/pkg/identityfile"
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

	for dir := filepath.Dir(paths.IdentityPath(f)); dir != profile.Home(); dir = filepath.Dir(dir) {
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 && dir != filepath.Dir(paths.Root) {
			t.Errorf("%s: %v, %v", dir, fi.Mode(), err)
		}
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
	link = strings.TrimSuffix(link, "&agent="+helper) + "&tenant=beta&statefs_ai=https://ai.example"
	said, err := byLink(t, "1\n", link, "--project")
	if err != nil || chosenIn(t, "s-1", shop) != helper {
		t.Fatalf("%v\n%s", err, said)
	}

	if strings.Count(said, "make a key of") != 1 {
		t.Errorf("one key, and not one line:\n%s", said)
	}

	has(t, said, "The link does not say the agent's name", "The agent of the link does not see its channels", "The agent acme.helper is ready", "The link names statefs.ai https://ai.example. It stays off")
	if f, _, err := profile.Load(helper); err != nil || f.Tenant != "beta" || f.StatefsAI != nil {
		t.Errorf("the organization of the link: %+v, %v", f, err)
	}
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

// lateReader answers after something else happened, as when the question waits.
type lateReader struct {
	first func()
	rest  *strings.Reader
}

func (r *lateReader) Read(p []byte) (int, error) {
	if r.first != nil {
		r.first()
		r.first = nil
	}

	return r.rest.Read(p)
}

// A profile that another run made while the question waited is not this run's
// to end or to put aside.
func TestAttachByLinkLeavesTheProfileOfAnotherRun(t *testing.T) {
	for _, keyOnly := range []bool{false, true} {
		d, shop, link := linkWorld(t)
		dir, _, _ := strings.Cut(link, "/enroll")
		key := profile.PathsFor(helper).IdentityPath(profile.File{})
		other := func() {
			if !keyOnly {
				if err := profile.Create(profile.File{Version: profile.Version, Name: helper, Directory: dir, Auth: profile.Auth{Kind: profile.AuthKeypair}}); err != nil {
					t.Fatal(err)
				}
			}

			id, err := identityfile.Generate(helper)
			if err != nil {
				t.Fatal(err)
			}

			if err := errors.Join(os.MkdirAll(filepath.Dir(key), 0o700), identityfile.Write(key, id)); err != nil {
				t.Fatal(err)
			}
		}

		plugin.SetProfileFlag("")
		var out bytes.Buffer
		p := &prompt{in: bufio.NewReader(&lateReader{first: other, rest: strings.NewReader("1\n")}), out: &out}
		err := runAgent(context.Background(), []string{"attach", link, "--project"}, p, &out)
		if err == nil || !strings.Contains(err.Error(), "another command made the profile acme.helper in the meantime\nThe new key is ended. The link is used now.") {
			t.Errorf("%v", err)
		}

		if !holdsKey(helper, helper) || profileTaken(helper) == false || len(d.ended) != 1 || chosenIn(t, "s-1", shop) != "sso" {
			t.Errorf("the profile of the other run: %v; ended %v", profile.List(), d.ended)
		}
	}
}

// saved is a person who presses Ctrl+C while the last step runs: the profile
// is written, and it is not in use yet.
type saved struct{ context.Context }

func (c saved) Err() error {
	if f, _, err := profile.Load(helper); err == nil && f.Tenant != "" {
		return context.Canceled
	}

	return c.Context.Err()
}

func TestAttachByLinkStoppedInTheLastStep(t *testing.T) {
	d, shop, link := linkWorld(t)
	plugin.SetProfileFlag("")
	err := runAgent(saved{context.Background()}, []string{"attach", link, "--project"}, answers("1\n"), &bytes.Buffer{})
	if !errors.Is(err, context.Canceled) || len(d.ended) != 1 || !strings.Contains(err.Error(), "The new key is ended. The new profile is put aside.") {
		t.Errorf("%v; ended %v", err, d.ended)
	}

	untouched(t, shop)
}

// Ctrl+C at a question is a no, and not a failure.
func TestAttachByLinkStopped(t *testing.T) {
	l := linkAttach{out: &bytes.Buffer{}}
	if err := l.stopped(context.Background(), errInterrupted); err != nil {
		t.Error(err)
	}

	if err := l.stopped(context.Background(), errNotThisLink); err == nil {
		t.Error("a failure is hidden")
	}

	d, shop, link := linkWorld(t)
	old := askPassphrase
	t.Cleanup(func() { askPassphrase = old })
	askPassphrase = func() (string, error) { return "", errInterrupted }
	said, err := byLink(t, "1\n", strings.Replace(link, "/enroll#", "/enroll?p=1#", 1), "--project")
	if err != nil || !strings.Contains(said, "Nothing changed, and the link was not used.") || d.enrolls.Enrolled != 0 {
		t.Errorf("%v\n%s", err, said)
	}

	untouched(t, shop)
}

var errNotThisLink = errors.New("something broke")

// A link for another directory than the one in use there.
func TestAttachByLinkOfAnotherDirectory(t *testing.T) {
	_, shop, link := linkWorld(t)
	if err := profile.Create(profile.File{Version: profile.Version, Name: "old", Directory: "https://old.example.com", Auth: profile.Auth{Kind: profile.AuthKeypair}}); err != nil {
		t.Fatal(err)
	}

	if err := profile.PinProject(shop, "old"); err != nil {
		t.Fatal(err)
	}

	dir, _, _ := strings.Cut(link, "/enroll")
	host := strings.TrimPrefix(dir, "http://")
	said, err := byLink(t, "2\n", link, "--project")
	if err != nil {
		t.Fatal(err)
	}

	has(t, said, "This project uses the directory https://old.example.com now. "+dir+" is another directory: the sessions there do not see their channels of today", "Go ahead?")

	// The whole machine: Enter, yes and the old name are not enough.
	if err := profile.UseDefault("old"); err != nil {
		t.Fatal(err)
	}

	said, err = byLink(t, "\n1\nold.example.com\n", link, "--default")
	if b, _ := os.ReadFile(profile.DefaultPinPath()); err != nil || strings.TrimSpace(string(b)) != "old" || strings.Contains(said, "Go ahead?") || !strings.Contains(said, "Nothing changed") {
		t.Errorf("%v, the default is %s\n%s", err, b, said)
	}

	has(t, said, "The agents on this machine use the directory https://old.example.com now.", "type the name of the new directory, "+host)
	if said, err = byLink(t, host+"\n", link, "--default"); err != nil {
		t.Errorf("%v\n%s", err, said)
	}

	if b, _ := os.ReadFile(profile.DefaultPinPath()); strings.TrimSpace(string(b)) != helper {
		t.Errorf("the default is %s", b)
	}

	if err := profile.UseDefault("sso"); err != nil { // for inProject's last check
		t.Fatal(err)
	}
}

// The layout from before profiles has a directory too.
func TestElsewhereFromTheOldLayout(t *testing.T) {
	linkWorld(t)
	t.Setenv("PARLEY_HOME", t.TempDir())
	t.Setenv("STATEFS_DIRECTORY", "")
	conf := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("STATEFS_AI_CONFIG", conf)
	plan := seatPlan{who: signInAttach, place: agentPlace{use: true}}
	if got := plan.elsewhere(plugin.Env{Directory: "https://new.example.com"}); got != "" {
		t.Errorf("a new machine: %s", got)
	}

	if err := os.WriteFile(conf, []byte(`{"directory":"https://old.example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := plan.elsewhere(plugin.Env{Directory: "https://new.example.com"}); !strings.Contains(got, "use the directory https://old.example.com now") {
		t.Errorf("the old layout: %q", got)
	}

	if got := plan.elsewhere(plugin.Env{Directory: "https://old.example.com"}); got != "" {
		t.Errorf("the same one: %s", got)
	}
	_ = os.WriteFile(profile.DefaultPinPath(), []byte("sso"), 0o600) // for inProject's last check
}

// The link comes from the environment, or from a question that does not show it.
func TestAttachByLinkThatIsNotAnArgument(t *testing.T) {
	d, shop, link := linkWorld(t)
	old := askSecret
	t.Cleanup(func() { askSecret = old })
	typed := []string{"nothing", "'" + link + "'"}
	askSecret = func(string) (string, error) { next := typed[0]; typed = typed[1:]; return next, nil }
	said, err := byLink(t, "1\n", "--link", "--project")
	if err != nil || chosenIn(t, "s-1", shop) != helper || !strings.Contains(said, "that is not an enrollment URL") {
		t.Fatalf("%v\n%s", err, said)
	}

	t.Setenv(enrollURLEnv, link)
	if said, err := byLink(t, "1\n", "--session", "s-9"); err != nil || !strings.Contains(said, "The link is not used") {
		t.Errorf("the environment: %v\n%s", err, said)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	if _, err := byLink(t, "1\n", "--project"); !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "en_") {
		t.Errorf("an agent session: %v", err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv(enrollURLEnv, "")
	for want, args := range map[string][]string{"not both": {"bot-1", "--link"}, "nobody to ask": {"--link"}} {
		if _, err := byLink(t, "-", args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v", args, err)
		}
	}

	askSecret = func(string) (string, error) { return "", errInterrupted }
	if said, err := byLink(t, "", "--link"); err != nil || !strings.Contains(said, "Nothing changed") || d.enrolls.Enrolled != 1 {
		t.Errorf("stopped: %v\n%s", err, said)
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
		"other words":         {[]string{strings.Replace(link, "&agent=", "&agent=a%20at%20https://statefs.io%20", 1), "--project"}, "cannot be the name of an agent"},
		"turned around":       {[]string{strings.Replace(link, "&agent=", "&agent=%e2%80%ae", 1), "--project"}, "cannot be the name of an agent"},
		"a flag with it":      {[]string{"--project=" + link}, "invalid boolean value"},
		"an unknown flag":     {[]string{"-x" + link}, "not defined"},
		"a false letter":      {[]string{"https://st\u0430tefs.io/enroll#" + token}, "can look like others"},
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
	const token = "en_AbCdEfGhIjKlMnOpQrStUvWx-_12AbCdEfGhIjKlMno"
	if got := readable(errors.New("https://d.example/enroll?p=1#" + token + "&agent=a: no")).Error(); got != "https://d.example/enroll?p=1#en_...&agent=a: no" {
		t.Error(got)
	}

	var out bytes.Buffer
	unknownCommand(&out, "https://d.example/enroll#"+token)
	if strings.Contains(out.String(), "AbCd") {
		t.Error(out.String())
	}

	for _, s := range []string{"the agent en_short stays", "no channel in_progress_reports_2026", "no channel in_progress_reports_of_the_platform_team_2026"} {
		if got := readable(errors.New(s)).Error(); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}

	// A link that is written in another way is still the link of the command.
	const odd = "https://d.example/enroll#%65n_AbCdEfGhIjKl"
	if got := withoutLinks(`unexpected "`+odd+`"`, []string{"agent", "attach", "--as=" + odd}); got != `unexpected "<link>"` {
		t.Error(got)
	}
}

// A profile that cannot be made leaves no empty folder, and the key ends.
func TestAttachByLinkLeavesNoFolder(t *testing.T) {
	d, shop, link := linkWorld(t)
	old := createProfile
	t.Cleanup(func() { createProfile = old })
	createProfile = func(profile.File) error { return errors.New("the disk is full") }
	if _, err := byLink(t, "1\n", link, "--project"); err == nil || len(d.ended) != 1 {
		t.Errorf("%v; ended %v", err, d.ended)
	}

	if _, err := os.Stat(profile.PathsFor(helper).Root); !os.IsNotExist(err) {
		t.Errorf("the folder: %v", err)
	}

	untouched(t, shop)
}

// parley help with a link says no link.
func TestHelpOfALinkShowsNoLink(t *testing.T) {
	const link = "https://d.example/enroll#en_AbCdEfGhIjKlMnOpQrStUvWx-_12AbCdEfGhIjKlMno"
	var out, errs bytes.Buffer
	if code := runHelp([]string{link}, &out, &errs); code != 2 || strings.Contains(out.String()+errs.String(), "AbCd") || !strings.Contains(errs.String(), "<link>") {
		t.Errorf("%d\nout: %q\nerrs: %q", code, out.String(), errs.String())
	}
}

// The link of the environment goes with --link to the person, and a name
// says that the link is not used.
func TestTheLinkOfTheEnvironmentIsNamed(t *testing.T) {
	_, _, link := linkWorld(t)
	t.Setenv(enrollURLEnv, link)
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	if _, err := byLink(t, "-", "--project"); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "agent attach --project --link") {
		t.Errorf("%v", err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	said, _ := byLink(t, "-", "bot-1", "--project")
	if !strings.Contains(said, "PARLEY_ENROLL_URL is set, and it is not used: this command names the agent bot-1") {
		t.Errorf("%s", said)
	}
}

// Another run that makes the profile at the last moment keeps it.
func TestAttachByLinkLosesTheLastMoment(t *testing.T) {
	d, _, link := linkWorld(t)
	dir, _, _ := strings.Cut(link, "/enroll")
	old := createProfile
	t.Cleanup(func() { createProfile = old })
	createProfile = func(f profile.File) error {
		if err := profile.Create(profile.File{Version: profile.Version, Name: f.Name, Directory: dir, Auth: profile.Auth{Kind: profile.AuthKeypair}, Tenant: "other"}); err != nil {
			t.Fatal(err)
		}

		return profile.Create(f)
	}

	_, err := byLink(t, "1\n", link, "--project")
	if err == nil || !strings.Contains(err.Error(), "another command made the profile acme.helper in the meantime") || len(d.ended) != 1 {
		t.Errorf("%v; ended %v", err, d.ended)
	}

	if f, _, err := profile.Load(helper); err != nil || f.Tenant != "other" {
		t.Errorf("the other profile: %+v, %v", f, err)
	}
}
