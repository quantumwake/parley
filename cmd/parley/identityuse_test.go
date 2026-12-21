package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
		if err := run("s-own", args...); !errors.Is(err, plugin.ErrActAsRefused) || strings.Contains(err.Error(), "en_") || !strings.Contains(err.Error(), "parley profile create") {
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
	env := plugin.Env{IdentityPath: filepath.Join(t.TempDir(), "none"), Profile: plugin.Profile{Name: "key", Source: profile.SourceDefault}}
	cur := plugin.Config{Identity: env.IdentityPath}
	if err := enrollForPerson(env, cur, "/elsewhere/identity", false); !errors.Is(err, plugin.ErrActAsRefused) {
		t.Errorf("no directory: %v", err)
	}

	cur.Directory = "https://d.example.com"
	if err := enrollForPerson(env, cur, "/elsewhere/identity", false); err != nil {
		t.Errorf("one more key: %v", err)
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
