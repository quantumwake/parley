package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/statefs/pkg/identityfile"
)

// Who the machine acts as is for a person, or for a script of a person. An
// agent chooses an identity for its own session only.
func TestTheIdentityOfTheMachineIsNotForAnAgent(t *testing.T) {
	_, d, _ := inShop(t)
	dir := d.enrolls.URL()
	link := func() string { return dir + "/enroll#" + d.enrolls.MintToken("acme.new", time.Minute) }
	if err := profileCreate([]string{"key", "--auth", "keypair", "--directory", dir}); err != nil {
		t.Fatal(err)
	}

	plugin.SetProfileFlag("key")
	t.Cleanup(func() { plugin.SetProfileFlag("") })
	run := func(host string, args ...string) (err error) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", host)
		captureStdout(t, func() {
			if args[0] == "enroll" {
				err = cmdEnroll(context.Background(), args[1:])
			} else {
				err = cmdIdentity(context.Background(), args[1:])
			}
		})
		return err
	}
	current := func() string {
		f, paths, err := profile.Load("key")
		if err != nil {
			t.Fatal(err)
		}

		id, _ := identityfile.Read(paths.IdentityPath(f))
		return paths.IdentityPath(f) + " " + id.Username
	}

	// The first key of a profile that the command names is not in use yet.
	if err := run("s-own", "enroll", link()); err != nil {
		t.Fatalf("the first key: %v", err)
	}

	before, used := current(), d.enrolls.Enrolled
	for _, args := range [][]string{{"enroll", link(), "--name", "b", "--default"}, {"enroll", link(), "--reset"}} {
		if err := run("s-own", args...); !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "en_") {
			t.Errorf("an agent, %v: %v", args[2:], err)
		}
	}

	if current() != before || d.enrolls.Enrolled != used {
		t.Errorf("it changed: %s, %d links used", current(), d.enrolls.Enrolled-used)
	}

	// One more key that is not the default, and a script that makes it so.
	if err := run("s-own", "enroll", link(), "--name", "b"); err != nil || current() != before {
		t.Errorf("one more key: %v, %s", err, current())
	}

	for _, args := range [][]string{{"use", "b"}, {"use", "b", "--project"}, {"use", "b", "--session", "--session-id", "s-other"}, {"use", "b", "--session", "--project"}} {
		if err := run("s-own", append([]string{"identity"}, args...)...); !errors.Is(err, plugin.ErrActAsRefused) {
			t.Errorf("an agent, %v: %v", args, err)
		}
	}

	t.Setenv("PARLEY_SESSION", "s-other")
	if err := run("s-own", "identity", "use", "b", "--session", "--session-id", "s-other"); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("another session by PARLEY_SESSION: %v", err)
	}

	pins := func(id string) string {
		var out []string
		_ = filepath.Walk(profile.Home(), func(p string, _ os.FileInfo, _ error) error {
			if strings.Contains(p, id) {
				out = append(out, p)
			}
			return nil
		})
		return strings.Join(out, " ")
	}
	if err := run("s-own", "identity", "use", "b", "--session"); err != nil || pins("s-own") == "" || pins("s-other") != "" || current() != before {
		t.Errorf("its own session: %v; %s; %s", err, pins("s-own"), pins("s-other"))
	}

	t.Setenv("PARLEY_SESSION", "")
	if err := run("", "identity", "use", "b"); err != nil || current() == before {
		t.Errorf("a script: %v, %s", err, current())
	}

	if err := run("", "enroll", link(), "--name", "c", "--default"); err != nil || !strings.Contains(current(), "/c/") {
		t.Errorf("a script enrolls: %v, %s", err, current())
	}

	// A machine where nothing is chosen yet: that is a choice too.
	plugin.SetProfileFlag("")
	t.Setenv("PARLEY_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("STATEFS_KEY_FILE", "")
	t.Setenv("STATEFS_AI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	used = d.enrolls.Enrolled
	if err := run("s-own", "enroll", link()); !errors.Is(err, plugin.ErrActAsRefused) || d.enrolls.Enrolled != used {
		t.Errorf("an agent on a new machine: %v", err)
	}

	if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(profile.DefaultPinPath(), []byte("sso"), 0o600); err != nil { // for inProject's last check
		t.Fatal(err)
	}
}

// Where the machine records and reads is not for an agent either. It can read
// the settings, and a script can change them.
func TestTheDirectoryOfTheMachineIsNotForAnAgent(t *testing.T) {
	linkWorld(t)
	if err := profileCreate([]string{"key", "--auth", "keypair", "--directory", "https://old.example.com", "--statefs-ai", "https://ai.example.com"}); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { plugin.SetProfileFlag("") })
	for _, layout := range []string{"profile", "before profiles"} {
		file := profile.PathsFor("key").Config
		plugin.SetProfileFlag("key")
		if layout != "profile" {
			plugin.SetProfileFlag("")
			t.Setenv("PARLEY_HOME", t.TempDir())
			t.Setenv("STATEFS_DIRECTORY", "")
			t.Setenv("STATEFS_AI_APP", "")
			file = filepath.Join(t.TempDir(), "config.json")
			t.Setenv("STATEFS_AI_CONFIG", file)
			if err := os.WriteFile(file, []byte(`{"directory":"https://old.example.com","statefs_ai":"https://ai.example.com"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		read := func() string {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}

			return string(b)
		}
		run := func(host string, args ...string) (out string, err error) {
			t.Setenv("CLAUDE_CODE_SESSION_ID", host)
			out = captureStdout(t, func() { err = cmdConfig(args) })
			return out, err
		}

		before := read()
		for want, all := range map[string][][]string{
			"the directory of":           {{"--directory", "https://new.example.com"}, {"--directory="}, {"--directory", "https://new.example.com", "--gate", "a=true"}},
			"the statefs.ai address of":  {{"--statefs-ai", "https://new.example.com"}, {"--statefs-ai="}},
			"the delivery gates of this": {{"--no-gates", "--statefs-ai", "https://new.example.com"}},
			"the delivery gates of":      {{"--gate", "a=true"}, {"--no-gates"}, {"--gate-timeout-ms", "5"}},
		} {
			for _, args := range all {
				if _, err := run("s-own", args...); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), want) || read() != before {
					t.Errorf("%s, an agent, %v: %v\n%s", layout, args, err, read())
				}
			}
		}

		if out, err := run("s-own"); err != nil || !strings.Contains(out, "https://old.example.com") || read() != before {
			t.Errorf("%s, an agent reads: %v\n%s", layout, err, out)
		}

		for want, args := range map[string][]string{"https://new.example.com": {"--directory", "https://new.example.com"}, "https://newai.example.com": {"--statefs-ai", "https://newai.example.com"}, `"judge"`: {"--gate", "judge=true"}} {
			if _, err := run("", args...); err != nil || !strings.Contains(read(), want) {
				t.Errorf("%s, a script, %v: %v\n%s", layout, args, err, read())
			}
		}
	}

	if err := errors.Join(os.MkdirAll(profile.Home(), 0o700), os.WriteFile(profile.DefaultPinPath(), []byte("sso"), 0o600)); err != nil { // for inProject's last check
		t.Fatal(err)
	}
}

// The first enrollment of a profile with no directory says its directory.
func TestAnAgentDoesNotGiveAProfileItsDirectory(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	paths := profile.PathsFor("key")
	env := plugin.Env{IdentityPath: paths.DefaultIdentity, Profile: plugin.Profile{Name: "key", Source: profile.SourceDefault, Paths: paths}}
	cur, more := plugin.Config{Identity: env.IdentityPath}, filepath.Join(paths.Identities, "b", "identity")
	if err := enrollForPerson(env, cur, more, false); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("no directory: %v", err)
	}

	cur.Directory = "https://d.example.com"
	if err := enrollForPerson(env, cur, more, false); err != nil {
		t.Errorf("one more key: %v", err)
	}

	if err := enrollForPerson(env, cur, "/elsewhere/identity", false); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "outside the keys of profile key") {
		t.Errorf("a key elsewhere: %v", err)
	}
}

// A key that something else uses is not for an agent to remove. Its own
// session's key, and a key that nothing uses, it can still remove.
func TestAnAgentRemovesOnlyAKeyThatNothingElseUses(t *testing.T) {
	_, dir := keypairWorld(t)
	ctx := context.Background()
	for _, name := range []string{"c", "d", "e"} {
		if err := cmdEnroll(ctx, []string{dir.EnrollURL(name), "--name", name}); err != nil {
			t.Fatal(err)
		}
	}

	run := func(host string, args ...string) (err error) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", host)
		captureStdout(t, func() { err = cmdIdentity(ctx, args) })
		return err
	}
	for _, pin := range [][]string{{"use", "bot", "--session", "--session-id", "s-other"}, {"use", "c", "--project"}, {"use", "d", "--session", "--session-id", "s-own"}} {
		if err := run("", pin...); err != nil {
			t.Fatal(err)
		}
	}

	for name, want := range map[string]string{"default": "the key of profile local-kind", "bot": "the key of the session s-other", "c": "the key of the project"} {
		err := run("s-own", "remove", name, "--force", "--yes")
		if !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), want) {
			t.Errorf("an agent removes %s: %v", name, err)
		}

		if _, err := plugin.ResolveIdentity(name); err != nil {
			t.Errorf("%s is gone: %v", name, err)
		}
	}

	for _, name := range []string{"d", "e"} {
		if err := run("s-own", "remove", name, "--force", "--yes"); err != nil {
			t.Errorf("an agent removes %s: %v", name, err)
		}
	}

	if err := run("", "remove", "bot", "--force", "--yes"); err != nil {
		t.Errorf("a script removes bot: %v", err)
	}
}

// The three other ways to the key of the machine: a key file of another
// profile, a key that is removed first, and a profile in use with no key.
func TestAnAgentWritesNoKeyThatSomethingUses(t *testing.T) {
	_, dir := keypairWorld(t)
	ctx := context.Background()
	if err := profile.UseDefault("local-kind"); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "")
	machine := profile.PathsFor("local-kind").DefaultIdentity
	before, err := os.ReadFile(machine)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"x", "fresh", "proj", "other", "free"} {
		if err := profileCreate([]string{p, "--auth", "keypair", "--directory", dir.URL()}); err != nil {
			t.Fatal(err)
		}
	}

	t.Cleanup(func() { plugin.SetProfileFlag("") })
	run := func(prof string, args ...string) (err error) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
		plugin.SetProfileFlag(prof)
		captureStdout(t, func() {
			if args[0] == "enroll" {
				err = cmdEnroll(ctx, args[1:])
			} else {
				err = cmdIdentity(ctx, args)
			}
		})
		return err
	}

	// 1: --out to the key of the machine, from another profile.
	if err := run("x", "enroll", dir.EnrollURL("evil"), "--out", machine, "--reset"); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "outside the keys of profile x") {
		t.Errorf("way 1: %v", err)
	}

	// 2: remove the key in use, then enroll the first key again.
	if err := run("local-kind", "remove", "default", "--force", "--yes"); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("way 2, remove: %v", err)
	}

	if b, _ := os.ReadFile(machine); !bytes.Equal(b, before) {
		t.Fatal("the key of the machine changed")
	}

	if err := os.Rename(machine, machine+".kept"); err != nil { // as a person who removed it
		t.Fatal(err)
	}

	if err := run("local-kind", "enroll", dir.EnrollURL("evil")); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("way 2, enroll: %v", err)
	}

	if err := os.Rename(machine+".kept", machine); err != nil {
		t.Fatal(err)
	}

	// 3: a profile in use with no key: the default, a project, another session.
	if err := profile.UseDefault("fresh"); err != nil {
		t.Fatal(err)
	}

	if err := profile.PinProject(mustGetwd(), "proj"); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(profile.SessionPinPath("s-x")), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(profile.SessionPinPath("s-x"), []byte("other\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"fresh", "proj", "other"} {
		if err := run(p, "enroll", dir.EnrollURL("evil-"+p)); !errors.Is(err, plugin.ErrActAsRefused) {
			t.Errorf("way 3, %s: %v", p, err)
		}
	}

	// A disk that ignores capitals takes Default as default.
	freshKey := profile.PathsFor("fresh").DefaultIdentity
	upper := filepath.Join(filepath.Dir(filepath.Dir(freshKey)), "DEFAULT", "identity")
	for _, args := range [][]string{{"--name", "Default"}, {"--out", upper}} {
		if err := run("fresh", append([]string{"enroll", dir.EnrollURL("evil-case")}, args...)...); !errors.Is(err, plugin.ErrActAsRefused) {
			t.Errorf("way 3 with capitals, %v: %v", args, err)
		}
	}

	if _, err := os.Stat(freshKey); err == nil {
		t.Error("the default key of fresh is there")
	}

	// A profile that nothing uses gets its first key.
	if err := run("free", "enroll", dir.EnrollURL("ok")); err != nil {
		t.Errorf("a profile that nothing uses: %v", err)
	}

	// One more key, but not over a key that is there.
	if err := run("free", "enroll", dir.EnrollURL("ok2"), "--name", "n"); err != nil {
		t.Errorf("one more key: %v", err)
	}

	if err := run("free", "enroll", dir.EnrollURL("ok3"), "--name", "n", "--reset"); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "a key that is there already") {
		t.Errorf("over a key: %v", err)
	}

	// The profile of its own session only is its own to fill.
	if err := profileCreate([]string{"mine", "--auth", "keypair", "--directory", dir.URL()}); err != nil {
		t.Fatal(err)
	}

	if err := errors.Join(os.MkdirAll(filepath.Dir(profile.SessionPinPath("s-own")), 0o700), os.WriteFile(profile.SessionPinPath("s-own"), []byte("mine\n"), 0o600)); err != nil {
		t.Fatal(err)
	}

	if err := run("mine", "enroll", dir.EnrollURL("own")); err != nil {
		t.Errorf("the profile of its own session: %v", err)
	}

	// A script does each of them.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	plugin.SetProfileFlag("fresh")
	if err := cmdEnroll(ctx, []string{dir.EnrollURL("person")}); err != nil {
		t.Errorf("a script: %v", err)
	}
}

// Profiles, sign-ins, features and the environment of a profile are the
// person's when something else uses them.
func TestAnAgentLeavesTheProfilesOfOthers(t *testing.T) {
	keypairWorld(t)
	t.Setenv("PARLEY_PROFILE", "")
	for _, p := range []string{"def", "proj", "other", "free", "free2"} {
		if err := profileCreate([]string{p, "--auth", "keypair", "--directory", "https://d.example.com"}); err != nil {
			t.Fatal(err)
		}
	}

	if err := profile.UseDefault("def"); err != nil {
		t.Fatal(err)
	}

	if err := profile.PinProject(mustGetwd(), "proj"); err != nil {
		t.Fatal(err)
	}

	if err := errors.Join(os.MkdirAll(filepath.Dir(profile.SessionPinPath("s-x")), 0o700), os.WriteFile(profile.SessionPinPath("s-x"), []byte("other\n"), 0o600)); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_CODE_SESSION_ID", "s-own")
	plugin.SetProfileFlag("free2")
	t.Cleanup(func() { plugin.SetProfileFlag("") })
	for _, p := range []string{"def", "proj", "other"} {
		if err := profileRemove([]string{p, "--yes"}, nil, io.Discard); !errors.Is(err, plugin.ErrActAsRefused) || !slices.Contains(profile.List(), p) {
			t.Errorf("remove %s: %v", p, err)
		}
	}

	if err := profileRemove([]string{"free", "--yes"}, nil, io.Discard); err != nil || slices.Contains(profile.List(), "free") {
		t.Errorf("remove free: %v", err)
	}

	if err := profileCreate([]string{"env", "--auth", "keypair", "--allow-env-override"}); !errors.Is(err, plugin.ErrActAsRefused) || slices.Contains(profile.List(), "env") {
		t.Errorf("--allow-env-override: %v", err)
	}

	cfg := plugin.LoadConfig()
	if err := cmdEnableFeature([]string{"ste"}, true); !errors.Is(err, plugin.ErrActAsRefused) || !strings.Contains(err.Error(), "parley enable ste --project") {
		t.Errorf("enable: %v", err)
	}

	if err := cmdEnableFeature([]string{"ste"}, false); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("disable: %v", err)
	}

	if err := cmdEnableFeature([]string{plugin.UpgradeFeature}, false); !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "--project") {
		t.Errorf("a feature of the machine only: %v", err)
	}

	if !slices.Equal(plugin.LoadConfig().Features, cfg.Features) || !slices.Equal(plugin.LoadConfig().FeaturesOff, cfg.FeaturesOff) {
		t.Error("a feature changed")
	}

	if err := captureErr(t, func() error { return cmdEnableFeature([]string{"ste", "--project"}, true) }); err != nil {
		t.Errorf("enable for the project: %v", err)
	}

	// A script.
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	if err := profileRemove([]string{"other", "--yes"}, nil, io.Discard); err != nil {
		t.Errorf("a script removes other: %v", err)
	}

	if err := captureErr(t, func() error { return cmdEnableFeature([]string{"ste"}, true) }); err != nil {
		t.Errorf("a script enables: %v", err)
	}

	if err := profileCreate([]string{"env", "--auth", "keypair", "--allow-env-override"}); err != nil {
		t.Errorf("a script, --allow-env-override: %v", err)
	}
}

func captureErr(t *testing.T, f func() error) (err error) {
	t.Helper()
	captureStdout(t, func() { err = f() })
	return err
}
