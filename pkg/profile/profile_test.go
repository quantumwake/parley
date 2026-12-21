package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// home points PARLEY_HOME at a temp directory for one test.
func home(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("PARLEY_HOME", h)
	return h
}

func create(t *testing.T, name, directory string) {
	t.Helper()
	if err := Create(File{Name: name, Directory: directory, Network: Network{Scope: "loopback"}}); err != nil {
		t.Fatal(err)
	}
}

func TestLadderOrder(t *testing.T) {
	home(t)
	cwd := t.TempDir()
	for _, n := range []string{"flag", "env", "sess", "proj", "dflt"} {
		create(t, n, "http://127.0.0.1:1")
	}

	if err := UseDefault("dflt"); err != nil {
		t.Fatal(err)
	}
	if err := PinProject(cwd, "proj"); err != nil {
		t.Fatal(err)
	}
	if err := PinSession("s1", "sess"); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		in   Inputs
		want string
		src  Source
	}{
		{Inputs{Flag: "flag", Env: "env", Session: "s1", CWD: cwd}, "flag", SourceFlag},
		{Inputs{Env: "env", Session: "s1", CWD: cwd}, "env", SourceEnv},
		{Inputs{Session: "s1", CWD: cwd}, "sess", SourceSession},
		{Inputs{Session: "other", CWD: cwd}, "proj", SourceProject},
		{Inputs{CWD: t.TempDir()}, "dflt", SourceDefault},
	}
	for _, s := range steps {
		got, err := Select(s.in)
		if err != nil || got.Name != s.want || got.Source != s.src {
			t.Fatalf("Select(%+v) = %+v, %v; want %s from %s", s.in, got, err, s.want, s.src)
		}
	}

	if err := UseDefault(Legacy); err != nil {
		t.Fatal(err)
	}
	got, err := Select(Inputs{CWD: t.TempDir()})
	if err != nil || !got.Legacy() || got.Source != SourceLegacy {
		t.Fatalf("no pin left: %+v, %v; want legacy", got, err)
	}
}

// TestNothingChosenIsLegacy: a machine that never heard of profiles (no
// ~/.parley at all) gets the legacy profile, whatever else is around.
func TestNothingChosenIsLegacy(t *testing.T) {
	h := home(t)
	if err := os.RemoveAll(h); err != nil {
		t.Fatal(err)
	}

	got, err := Select(Inputs{Session: "abc", CWD: t.TempDir()})
	if err != nil || !got.Legacy() {
		t.Fatalf("Select = %+v, %v; want legacy", got, err)
	}

	if _, err := os.Stat(h); !os.IsNotExist(err) {
		t.Fatalf("selecting created %s", h)
	}
}

// TestAPinToAMissingProfileIsNotSkipped: a rung that names a profile wins
// even when the profile is gone. Falling through to the default would act
// for an installation nobody chose.
func TestAPinToAMissingProfileIsNotSkipped(t *testing.T) {
	home(t)
	create(t, "dflt", "http://127.0.0.1:1")
	if err := UseDefault("dflt"); err != nil {
		t.Fatal(err)
	}

	got, err := Select(Inputs{Env: "gone"})
	if err != nil || got.Name != "gone" {
		t.Fatalf("Select = %+v, %v", got, err)
	}

	if _, _, err := Load("gone"); err == nil {
		t.Fatal("Load of a missing profile succeeded")
	}
}

func TestPinsRefuseAMissingProfile(t *testing.T) {
	home(t)
	if err := UseDefault("nope"); err == nil {
		t.Fatal("UseDefault pinned a profile that does not exist")
	}
	if err := PinSession("s", "nope"); err == nil {
		t.Fatal("PinSession pinned a profile that does not exist")
	}
	if err := PinProject(t.TempDir(), "nope"); err == nil {
		t.Fatal("PinProject pinned a profile that does not exist")
	}
}

func TestNames(t *testing.T) {
	for _, bad := range []string{"", "../x", "a/b", "Upper", ".hidden", "a..b", strings.Repeat("a", 64)} {
		if ValidName(bad) == nil {
			t.Errorf("ValidName(%q) accepted", bad)
		}
	}

	for _, good := range []string{"local-kind", "prod", "a.b_c-1"} {
		if err := ValidName(good); err != nil {
			t.Errorf("ValidName(%q): %v", good, err)
		}
	}

	home(t)
	if err := Create(File{Name: Legacy}); err == nil {
		t.Fatal("created a profile named legacy")
	}

	if _, err := Select(Inputs{Env: "../etc"}); err == nil {
		t.Fatal("PARLEY_PROFILE=../etc was accepted")
	}

	if SessionPinPath("../x") != "" || SessionPinPath("a/b") != "" {
		t.Fatal("a session id with a separator became a pin path")
	}
}

func TestCreateWritesTheLayoutPrivately(t *testing.T) {
	home(t)
	create(t, "local-kind", "http://127.0.0.1:30080/")
	p := PathsFor("local-kind")
	for _, d := range []string{p.Root, p.Data, p.Identities, filepath.Join(p.TokenRoot, "tokens")} {
		fi, err := os.Stat(d)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v; want a 0700 directory", d, fi, err)
		}
	}

	fi, err := os.Stat(p.Config)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("profile.json: %v %v; want 0600", fi, err)
	}

	f, _, err := Load("local-kind")
	if err != nil {
		t.Fatal(err)
	}

	if f.Version != Version || f.Auth.Kind != AuthKeypair || f.StatefsAI != nil {
		t.Fatalf("created %+v; want version %d, keypair auth, statefs.ai off", f, Version)
	}

	if p.IdentityPath(f) != p.DefaultIdentity {
		t.Fatalf("identity = %s, want %s", p.IdentityPath(f), p.DefaultIdentity)
	}

	if err := Create(File{Name: "local-kind"}); err == nil {
		t.Fatal("Create replaced an existing profile")
	}

	if got := List(); len(got) != 1 || got[0] != "local-kind" {
		t.Fatalf("List = %v", got)
	}
}

// TestValidateRefusesWhatItCannotHonour: a fence that parley does not
// understand must stop it, not be skipped.
func TestValidateRefusesWhatItCannotHonour(t *testing.T) {
	base := File{Version: Version, Name: "p", Network: Network{Scope: "loopback"}, Auth: Auth{Kind: AuthKeypair}}
	bad := map[string]func(*File){
		"future version":     func(f *File) { f.Version = 2 },
		"unknown scope":      func(f *File) { f.Network.Scope = "public" },
		"unknown auth kind":  func(f *File) { f.Auth.Kind = "saml" },
		"unknown edition":    func(f *File) { f.Edition = "enterprise" },
		"oss with statefsai": func(f *File) { f.Edition = EditionOSS; f.StatefsAI = &StatefsAI{API: "https://x"} },
		"statefsai no api":   func(f *File) { f.StatefsAI = &StatefsAI{} },
		"directory not url":  func(f *File) { f.Directory = "directory.example" },
	}
	for name, mutate := range bad {
		f := base
		mutate(&f)
		if f.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	if err := base.Validate(); err != nil {
		t.Fatalf("base: %v", err)
	}
}

func TestLoadRefusesAFileNamedForAnother(t *testing.T) {
	home(t)
	create(t, "a", "")
	p := PathsFor("a")
	b, _ := os.ReadFile(p.Config)
	var f map[string]any
	_ = json.Unmarshal(b, &f)
	f["name"] = "b"
	b, _ = json.Marshal(f)
	if err := os.WriteFile(p.Config, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := Load("a"); err == nil {
		t.Fatal("loaded a profile.json that names another profile")
	}
}

func TestStatefsAIPresenceDefaultsOnInsideTheBlock(t *testing.T) {
	var none *StatefsAI
	off := false
	if none.PresenceOn() {
		t.Fatal("no block, presence on")
	}

	if !(&StatefsAI{API: "https://app"}).PresenceOn() {
		t.Fatal("a block without presence: should default on")
	}

	if (&StatefsAI{API: "https://app", Presence: &off}).PresenceOn() {
		t.Fatal("presence: false was ignored")
	}
}

func TestInsideAndRelative(t *testing.T) {
	home(t)
	p := PathsFor("x")
	in := filepath.Join(p.Identities, "a", "identity")
	if !p.Inside(in) || p.Inside(filepath.Join(p.Root, "..", "y", "identity")) || p.Inside("/etc/passwd") {
		t.Fatal("Inside is wrong")
	}

	if got := p.Relative(in); got != filepath.Join("identities", "a", "identity") {
		t.Fatalf("Relative = %s", got)
	}

	if got := p.Relative("/elsewhere/identity"); got != "/elsewhere/identity" {
		t.Fatalf("Relative outside = %s", got)
	}
}

// TestABadPinIsARefusalNotAFallThrough: only a missing pin file is no pin.
// An empty or unreadable one must not fall through to legacy.
func TestABadPinIsARefusalNotAFallThrough(t *testing.T) {
	h := home(t)
	if err := os.MkdirAll(h, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(DefaultPinPath(), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Select(Inputs{CWD: t.TempDir()}); err == nil {
		t.Fatal("an empty ~/.parley/default fell through")
	}
	_ = os.Remove(DefaultPinPath())

	create(t, "p", "")
	if err := PinSession("s1", "p"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(SessionPinPath("s1"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(SessionPinPath("s1"), 0o600) })
	if os.Getuid() != 0 {
		if _, err := Select(Inputs{Session: "s1"}); err == nil {
			t.Fatal("an unreadable session pin fell through")
		}
	}
}

func TestProjectPinIsFoundInAParent(t *testing.T) {
	home(t)
	create(t, "proj", "")
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := PinProject(repo, "proj"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(repo, ProjectFile)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("project pin: %v %v", fi, err)
	}

	deep := filepath.Join(repo, "a", "b")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := Select(Inputs{CWD: deep})
	if err != nil || got.Name != "proj" || got.Source != SourceProject {
		t.Fatalf("from a subdirectory: %+v %v", got, err)
	}

	// Above the repository root the pin does not reach.
	outer := t.TempDir()
	if err := os.WriteFile(filepath.Join(outer, ProjectFile), []byte("proj\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(outer, "repo", "sub")
	if err := os.MkdirAll(filepath.Join(outer, "repo", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, _ := Select(Inputs{CWD: inner}); !got.Legacy() {
		t.Fatalf("a pin above the repository root was used: %+v", got)
	}
}

// realTemp is a temp dir with symlinks resolved (macOS /var -> /private/var).
func realTemp(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestOutsideARepositoryOnlyTheCwdCounts: a pin planted in a shared parent
// (or $HOME) chooses nothing for a directory that is not in a repository.
func TestOutsideARepositoryOnlyTheCwdCounts(t *testing.T) {
	home(t)
	h := realTemp(t)
	t.Setenv("HOME", h)
	deep := filepath.Join(h, "a", "b")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{h, filepath.Join(h, "a")} {
		if err := os.WriteFile(filepath.Join(d, ProjectFile), []byte("prod\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := Select(Inputs{CWD: deep}); err != nil || !got.Legacy() {
		t.Fatalf("a pin above a non-repository cwd was used: %+v %v", got, err)
	}
	if got := projectPins(deep); len(got) != 1 {
		t.Fatalf("outside a repository the walk read %v", got)
	}
}

// TestSymlinkedCwdAndWorktreesFindTheRepositoryPin: a cwd reached through
// a symlink is resolved first, and a linked worktree consults its main
// checkout's pin.
func TestSymlinkedCwdAndWorktreesFindTheRepositoryPin(t *testing.T) {
	home(t)
	create(t, "kind", "")
	base := realTemp(t)
	repo := filepath.Join(base, "repo")
	for _, d := range []string{filepath.Join(repo, ".git", "worktrees", "wt"), filepath.Join(repo, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, ProjectFile), []byte("kind\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(filepath.Join(repo, "sub"), link); err != nil {
		t.Fatal(err)
	}
	if got, err := Select(Inputs{CWD: link}); err != nil || got.Name != "kind" {
		t.Fatalf("symlinked cwd: %+v %v", got, err)
	}

	wt := filepath.Join(base, "wt", "deep")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "wt", ".git"), []byte("gitdir: "+filepath.Join(repo, ".git", "worktrees", "wt")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := Select(Inputs{CWD: wt}); err != nil || got.Name != "kind" || got.Pin != filepath.Join(repo, ProjectFile) {
		t.Fatalf("linked worktree: %+v %v; want the main checkout's pin", got, err)
	}
}

// TestSomeoneElsesWalkedPinIsSkipped: a pin above the cwd counts only when
// this user owns it; the cwd's own pin is always read.
func TestSomeoneElsesWalkedPinIsSkipped(t *testing.T) {
	home(t)
	create(t, "kind", "")
	repo := realTemp(t)
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ProjectFile), []byte("kind\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prev := ownedByMe
	ownedByMe = func(string) bool { return false }
	t.Cleanup(func() { ownedByMe = prev })
	if got, _ := Select(Inputs{CWD: sub}); !got.Legacy() {
		t.Fatalf("a pin owned by someone else was followed: %+v", got)
	}
	if got, err := Select(Inputs{CWD: repo}); err != nil || got.Name != "kind" {
		t.Fatalf("the cwd's own pin: %+v %v", got, err)
	}
}

func TestAPinThatIsADirectoryRefuses(t *testing.T) {
	home(t)
	cwd := realTemp(t)
	if err := os.Mkdir(filepath.Join(cwd, ProjectFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Select(Inputs{CWD: cwd}); err == nil {
		t.Fatal("a .parley-profile directory fell through")
	}
}

// A pin covers the whole repository and its worktrees, and an existing one is
// written again where it is.
func TestPinDir(t *testing.T) {
	dir := t.TempDir()
	main, tree, plain := filepath.Join(dir, "main"), filepath.Join(dir, "tree"), filepath.Join(dir, "plain", "sub")
	for _, d := range []string{filepath.Join(main, ".git", "worktrees", "tree"), filepath.Join(main, "a", "b"), filepath.Join(tree, "a"), plain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(tree, ".git"), []byte("gitdir: "+filepath.Join(main, ".git", "worktrees", "tree")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	same := func(from, want string) {
		t.Helper()
		got, _ := filepath.EvalSymlinks(PinDir(from))
		if want, _ = filepath.EvalSymlinks(want); got != want {
			t.Errorf("from %s: %s, want %s", from, got, want)
		}
	}
	same(filepath.Join(main, "a", "b"), main)
	same(filepath.Join(tree, "a"), main)
	same(plain, plain)
	if err := os.WriteFile(filepath.Join(main, "a", ProjectFile), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	same(filepath.Join(main, "a", "b"), filepath.Join(main, "a"))
	if err := os.WriteFile(filepath.Join(tree, ProjectFile), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	same(filepath.Join(tree, "a"), tree)
}

// The person who chose a profile for this terminal means it, also in a
// project that has another one.
func TestATerminalPinWinsOverTheProject(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	dir := t.TempDir()
	for name, pin := range map[string]func(string) error{
		"tab":     func(n string) error { return PinTerminal("tab-1", n) },
		"project": func(n string) error { return PinProject(dir, n) },
	} {
		if err := Create(File{Version: Version, Name: name, Directory: "http://127.0.0.1:1", Network: Network{Scope: "loopback"}, Auth: Auth{Kind: AuthKeypair}}); err != nil {
			t.Fatal(err)
		}

		if err := pin(name); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := Select(Inputs{Session: "s", Terminal: []string{"tab-1"}, CWD: dir}); got.Name != "tab" || err != nil {
		t.Errorf("%+v, %v", got, err)
	}
}

// parley 0.9.0 wrote the session pin of a tab for the person's own commands
// there. After the update an agent that runs in the tab is who it was, and a
// new choice for the terminal takes the place of the old pin.
func TestAnEarlierPinOfATabIsNotForItsAgents(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	dir := t.TempDir()
	for _, name := range []string{"b", "c", "d"} {
		if err := Create(File{Version: Version, Name: name, Directory: "http://127.0.0.1:1", Network: Network{Scope: "loopback"}, Auth: Auth{Kind: AuthKeypair}}); err != nil {
			t.Fatal(err)
		}
	}

	if err := errors.Join(PinProject(dir, "b"), PinSession("tab-1", "c")); err != nil {
		t.Fatal(err)
	}

	agent, person := Inputs{Session: "s-1", Terminal: []string{"tab-1"}, CWD: dir}, Inputs{Session: "tab-1", Terminal: []string{"tab-1"}, CWD: dir}
	check := func(when string, in Inputs, want string) {
		t.Helper()
		if got, err := Select(in); err != nil || got.Name != want {
			t.Errorf("%s: %+v, %v; want %s", when, got, err, want)
		}
	}
	check("the agent after the update", agent, "b")
	check("the person after the update", person, "c")
	if err := PinTerminal("tab-1", "d"); err != nil {
		t.Fatal(err)
	}

	check("the agent after a new choice", agent, "d")
	check("the person after a new choice", person, "d")
	if PinTerminal("../x", "d") == nil || PinTerminal("tab-1", "none") == nil {
		t.Error("it pinned an id or a profile that cannot be")
	}
}

// A terminal's choice that cannot be read is an error, not "no choice".
func TestABrokenTerminalPinDoesNotFallThrough(t *testing.T) {
	home(t)
	create(t, "p", "")
	if err := errors.Join(UseDefault("p"), PinTerminal("tab-1", "p"), os.WriteFile(terminalPinPath("tab-1"), nil, 0o600)); err != nil {
		t.Fatal(err)
	}

	if got, err := Select(Inputs{Terminal: []string{"tab-1"}}); err == nil {
		t.Errorf("an empty one fell through to %+v", got)
	}
}

// Runs that make one profile at the same instant: one makes it.
func TestCreateMakesOneProfileForManyRuns(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = Create(File{Version: Version, Name: "same", Directory: fmt.Sprintf("https://d%d.example.com", i), Auth: Auth{Kind: AuthKeypair}})
		}()
	}

	wg.Wait()
	made := 0
	for _, err := range errs {
		switch {
		case err == nil:
			made++
		case !errors.Is(err, ErrExists):
			t.Error(err)
		}
	}

	if f, _, err := Load("same"); made != 1 || err != nil || f.Name != "same" {
		t.Errorf("made %d: %+v, %v", made, f, err)
	}

	if left, _ := filepath.Glob(filepath.Join(PathsFor("same").Root, ".profile-*")); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}
