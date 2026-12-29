package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

func TestTakeProfileFlag(t *testing.T) {
	cases := []struct {
		in   []string
		rest []string
		name string
	}{
		{[]string{"--profile", "kind", "status"}, []string{"status"}, "kind"},
		{[]string{"status", "--profile=kind"}, []string{"status"}, "kind"},
		{[]string{"post", "c", "--text", "--profile"}, []string{"post", "c", "--text", "--profile"}, ""},
		{[]string{"read", "c", "--", "--profile", "x"}, []string{"read", "c", "--", "--profile", "x"}, ""},
		{[]string{"whoami"}, []string{"whoami"}, ""},
		{[]string{"conversation", "post", "c", "--text", "--profile"}, []string{"conversation", "post", "c", "--text", "--profile"}, ""},
		{[]string{"--profile", "x", "post", "c", "--text", "--profile"}, []string{"post", "c", "--text", "--profile"}, "x"},
		{[]string{"work", "--label", "--profile", "--profile", "k"}, []string{"work", "--label", "--profile"}, "k"},
		{[]string{"identity", "use", "a", "--session", "--profile", "k"}, []string{"identity", "use", "a", "--session"}, "k"},
		{[]string{"post", "c", "--text", "hi", "--profile", "k"}, []string{"post", "c", "--text", "hi"}, "k"},
	}
	for _, c := range cases {
		rest, name, err := takeProfileFlag(c.in)
		if err != nil || name != c.name || !slices.Equal(rest, c.rest) {
			t.Errorf("takeProfileFlag(%q) = %q, %q, %v; want %q, %q", c.in, rest, name, err, c.rest, c.name)
		}
	}

	for _, bad := range [][]string{
		{"status", "--profile"},
		{"status", "--profile="},
		{"status", "--profile", ""},
		{"status", "--profile", "  "},
		{"status", "--profile", "--"},
		{"--profile", "--text", "status"},
		{"status", "-profile="},
	} {
		if _, _, err := takeProfileFlag(bad); err == nil {
			t.Errorf("takeProfileFlag(%q) accepted an empty or missing name", bad)
		}
	}
}

func TestChooseScope(t *testing.T) {
	for dir, want := range map[string]netfence.Scope{
		"http://127.0.0.1:30080":                  netfence.Loopback,
		"http://directory.statefs.localhost:8494": netfence.Loopback,
		"http://localhost:1":                      netfence.Loopback,
		"http://10.1.2.3:8090":                    netfence.Private,
		"https://directory.statefs.io":            netfence.Any,
		"":                                        netfence.Any,
	} {
		if got, _ := chooseScope("", dir); got != want {
			t.Errorf("chooseScope(%q) = %s, want %s", dir, got, want)
		}
	}

	if got, _ := chooseScope("loopback", "https://directory.statefs.io"); got != netfence.Loopback {
		t.Errorf("--network did not win: %s", got)
	}
}

// TestProfileCreateThenProtectedEnroll is the harness's path, offline:
// create a loopback profile in one line, enroll a passphrase-protected link
// into it with --passphrase-file, and find the identity inside the profile
// with its directory recorded, nothing under the legacy paths.
func TestProfileCreateThenProtectedEnroll(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "PARLEY_PROFILE"} {
		t.Setenv(k, "")
	}
	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })

	dir := enroll.NewFakeDirectory()
	defer dir.Close()

	if err := cmdProfile([]string{"create", "local-kind", "--directory", dir.URL(), "--tenant", "demo", "--network", "loopback"}); err != nil {
		t.Fatal(err)
	}

	f, paths, err := profile.Load("local-kind")
	if err != nil || f.Network.Scope != "loopback" || f.Tenant != "demo" || f.StatefsAI != nil {
		t.Fatalf("created %+v, %v", f, err)
	}

	phrase := filepath.Join(home, "pass.txt")
	if err := os.WriteFile(phrase, []byte("correct horse\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "local-kind")
	if err := cmdEnroll(context.Background(), []string{dir.ProtectedEnrollURL("alice", "correct horse"), "--passphrase-file", phrase}); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	id, err := identityfile.Read(paths.DefaultIdentity)
	if err != nil || id.Username != "alice" || id.Directory != dir.URL() {
		t.Fatalf("profile identity %+v, %v", id, err)
	}

	for _, legacy := range []string{filepath.Join(home, ".statefs"), filepath.Join(home, ".statefs-ai")} {
		if _, err := os.Stat(legacy); !os.IsNotExist(err) {
			t.Fatalf("enrolling into a profile touched %s", legacy)
		}
	}

	env := plugin.EnvFromProcess()
	if env.IdentityPath != paths.DefaultIdentity || env.Directory != dir.URL() || plugin.IdentityFits(env) != nil {
		t.Fatalf("env after enroll: %+v (%v)", env, plugin.IdentityFits(env))
	}

	// A link from another installation is refused before anything is sent.
	other := enroll.NewFakeDirectory()
	defer other.Close()
	if err := cmdEnroll(context.Background(), []string{other.EnrollURL("mallory"), "--name", "x"}); err == nil {
		t.Fatal("a profile enrolled with another directory")
	}
	if other.Enrolled != 0 {
		t.Fatal("the other directory was contacted")
	}
}

func TestPassphraseFromStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := phraseFromStdin(r, 50*time.Millisecond); err == nil {
		t.Fatal("a stdin that never sends a line did not time out")
	}

	if got, err := phraseFromStdin(strings.NewReader("correct horse\r\nignored\n"), time.Second); err != nil || got != "correct horse" {
		t.Fatalf("got %q, %v", got, err)
	}

	if _, err := phraseFromStdin(strings.NewReader(""), time.Second); err == nil {
		t.Fatal("an empty stdin gave a passphrase")
	}

	f := filepath.Join(t.TempDir(), "p")
	_ = os.WriteFile(f, []byte(" spaced phrase \n"), 0o600)
	if got, err := readPassphrase(f); err != nil || got != " spaced phrase " {
		t.Fatalf("file: %q, %v; a file and stdin trim the same way", got, err)
	}
}

// TestEnrollNameIntoAProfileWithoutDirectory: the first enrollment of a
// profile created without --directory saves the directory, even when it
// is a named identity.
func TestEnrollNameIntoAProfileWithoutDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PARLEY_HOME", filepath.Join(home, "parley-home"))
	for _, k := range []string{"STATEFS_DIRECTORY", "STATEFS_KEY_FILE", "STATEFS_TENANT", "STATEFS_AI_CONFIG", "STATEFS_AI_DATA", "STATEFS_AI_APP", "PARLEY_PROFILE"} {
		t.Setenv(k, "")
	}
	prev := netfence.Current()
	t.Cleanup(func() { netfence.Set(prev) })

	dir := enroll.NewFakeDirectory()
	defer dir.Close()
	if err := cmdProfile([]string{"create", "empty", "--auth", "keypair", "--network", "loopback"}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PARLEY_PROFILE", "empty")
	if err := cmdEnroll(context.Background(), []string{dir.EnrollURL("bot"), "--name", "bot"}); err != nil {
		t.Fatal(err)
	}

	f, _, err := profile.Load("empty")
	if err != nil || f.Directory != dir.URL() {
		t.Fatalf("profile directory = %q, %v; want %s", f.Directory, err, dir.URL())
	}
}

// TestValueFlagsAreComplete reads every flag parley's commands define and
// checks that each one taking a value is in valueFlags, so a new flag
// cannot silently make "--profile" after it the global flag.
func TestValueFlagsAreComplete(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	switches := map[string]bool{"session": true, "project": true} // switches somewhere, values elsewhere
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			nameArg := 0
			switch sel.Sel.Name {
			case "String", "Int", "Int64", "Duration", "Float64", "Uint", "Func":
			case "Var", "StringVar", "IntVar", "DurationVar":
				nameArg = 1
			default:
				return true
			}
			if len(call.Args) <= nameArg {
				return true
			}
			lit, ok := call.Args[nameArg].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			name := strings.Trim(lit.Value, `"`)
			if !valueFlags[name] && !switches[name] {
				t.Errorf("%s: flag --%s takes a value but is not in valueFlags", fset.Position(call.Pos()), name)
			}
			return true
		})
	}
}
