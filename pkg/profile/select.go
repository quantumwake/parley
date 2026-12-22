package profile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Source says which rung of the ladder chose a profile.
type Source string

// The ladder, first match wins. It mirrors the identity ladder: the most
// specific choice beats the broadest, and nothing chosen means legacy.
const (
	SourceFlag     Source = "--profile"
	SourceEnv      Source = "PARLEY_PROFILE"
	SourceSession  Source = "session pin"
	SourceTerminal Source = "terminal pin"
	SourceProject  Source = "project pin (" + ProjectFile + ")"
	SourceDefault  Source = "machine default (~/.parley/default)"
	SourceLegacy   Source = "legacy (no profile chosen)"
)

// ProjectFile pins a working directory to a profile.
const ProjectFile = ".parley-profile"

// Selection is the ladder's answer.
type Selection struct {
	Name   string
	Source Source
	Pin    string // the file that held the pin, when one did
}

// Legacy reports whether the selection is the pre-profile layout.
func (s Selection) Legacy() bool { return s.Name == "" || s.Name == Legacy }

// Inputs are what the ladder reads besides the files under Home.
type Inputs struct {
	Flag     string   // --profile
	Env      string   // PARLEY_PROFILE
	Session  string   // this process's session id
	Terminal []string // the sessions this process may have been started in, the nearest first
	CWD      string   // the working directory a project pin is read from
}

// Select walks the ladder:
//
//  1. --profile
//  2. PARLEY_PROFILE
//  3. the session pin, ~/.parley/sessions/<sid>/profile
//  4. the pin of the terminal session that this process was started in,
//     ~/.parley/sessions/<sid>/terminal-profile
//  5. .parley-profile in cwd, or inside a git repository in a parent up to its root
//  6. ~/.parley/default
//  7. legacy
//
// A rung that names a profile wins even if that profile does not exist:
// the caller then refuses to act rather than falling through to another
// installation. For the same reason a pin file that exists but is empty or
// unreadable is an error, not a missing pin.
func Select(in Inputs) (Selection, error) {
	if v := strings.TrimSpace(in.Flag); v != "" {
		return named(v, SourceFlag, "")
	}

	if v := strings.TrimSpace(in.Env); v != "" {
		return named(v, SourceEnv, "")
	}

	if path := SessionPinPath(in.Session); path != "" {
		if v, ok, err := readPin(path); err != nil || ok {
			return pinned(v, SourceSession, path, err)
		}
	}

	for _, id := range in.Terminal {
		path := terminalPinPath(id)
		if path == "" {
			continue
		}

		if v, ok, err := readPin(path); err != nil || ok {
			return pinned(v, SourceTerminal, path, err)
		}
	}

	if in.CWD != "" {
		for _, c := range projectPins(in.CWD) {
			if c.walked && !ownedByMe(c.path) {
				continue // someone else's pin above us is not ours to follow
			}

			if v, ok, err := readPin(c.path); err != nil || ok {
				return pinned(v, SourceProject, c.path, err)
			}
		}
	}

	if v, ok, err := readPin(DefaultPinPath()); err != nil || ok {
		return pinned(v, SourceDefault, DefaultPinPath(), err)
	}

	return Selection{Name: Legacy, Source: SourceLegacy}, nil
}

func pinned(name string, src Source, path string, err error) (Selection, error) {
	if err != nil {
		return Selection{Source: src, Pin: path}, fmt.Errorf("%s %s: %w", src, path, err)
	}

	return named(name, src, path)
}

// pinCandidate is one project file (.parley-profile, .parley-scope) a
// working directory may be ruled by. walked marks one found above the working directory, which is
// honoured only when this user owns it.
type pinCandidate struct {
	path   string
	walked bool
}

// projectPins are the project pins for cwd, nearest first.
func projectPins(cwd string) []pinCandidate { return projectFiles(cwd, ProjectFile) }

// ProjectFileFor is the nearest file called name that applies to cwd, found
// by the walk a project pin uses (projectFiles): cwd itself, then, inside a
// git repository, each parent up to the repository root, then the main
// checkout of a linked worktree. A file above cwd counts only when this
// user owns it. ok is false when no file applies.
func ProjectFileFor(cwd, name string) (path string, ok bool) {
	for _, c := range projectFiles(cwd, name) {
		if c.walked && !ownedByMe(c.path) {
			continue
		}

		if _, err := os.Stat(c.path); err == nil {
			return c.path, true
		}
	}

	return "", false
}

// ProjectRoot is the directory a project rule for cwd is written in: the
// git repository root that holds cwd (a linked worktree's own root), or
// cwd itself outside a repository. Symlinks are resolved.
func ProjectRoot(cwd string) string {
	dir := filepath.Clean(cwd)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}

	if root, _ := repoRoot(dir); root != "" {
		return root
	}

	return dir
}

// PinDir is the directory a project pin for cwd goes in: where the pin that
// applies now is, else the root of the git repository, else cwd. For a linked
// worktree it is the root of the main checkout, whose pin covers them all.
func PinDir(cwd string) string {
	if path, ok := ProjectFileFor(cwd, ProjectFile); ok {
		return filepath.Dir(path)
	}

	root := ProjectRoot(cwd)
	if main := mainWorktree(filepath.Join(root, ".git")); main != "" {
		return main
	}

	return root
}

// IsMainCheckout says that dir is the root of a repository with linked
// worktrees. A project pin there is for all of them.
func IsMainCheckout(dir string) bool {
	trees, err := os.ReadDir(filepath.Join(dir, ".git", "worktrees"))
	return err == nil && len(trees) > 0
}

// skipCheckout is a repository root whose project files are not read.
var skipCheckout string

// SkipThisCheckout is for TestMain: the repository that holds the current
// directory has no project files. The checkout of a person who works on
// parley can name a profile of their machine, and a test must not see it.
func SkipThisCheckout() {
	if cwd, err := os.Getwd(); err == nil {
		skipCheckout = ProjectRoot(cwd)
	}
}

// projectFiles are the files called name a project rule for cwd may be
// read from, nearest first.
//
// Outside a git repository only cwd itself is read: walking up would let a
// pin in a shared parent (/tmp, a home directory) choose the installation
// for everything beneath it. Inside a repository the walk goes from cwd to
// the repository root, so an agent started in a subdirectory of a pinned
// repository is in that repository. For a linked worktree (.git is a
// "gitdir:" file) the main worktree's root is consulted last, so a pin in
// the main checkout covers its worktrees. Paths are compared after
// resolving symlinks.
func projectFiles(cwd, name string) []pinCandidate {
	if skipCheckout != "" && ProjectRoot(cwd) == skipCheckout {
		return nil
	}

	dir := filepath.Clean(cwd)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}

	out := []pinCandidate{{path: filepath.Join(dir, name)}}
	root, gitPath := repoRoot(dir)
	if root == "" {
		return out
	}

	for d := dir; d != root; {
		d = filepath.Dir(d)
		out = append(out, pinCandidate{path: filepath.Join(d, name), walked: true})
	}

	if main := mainWorktree(gitPath); main != "" && main != root {
		out = append(out, pinCandidate{path: filepath.Join(main, name), walked: true})
	}

	return out
}

// repoRoot is the nearest directory at or above dir that holds .git (a
// directory, or a worktree's gitdir file), and that .git's path.
func repoRoot(dir string) (root, gitPath string) {
	for d := dir; ; {
		p := filepath.Join(d, ".git")
		if _, err := os.Lstat(p); err == nil {
			return d, p
		}

		parent := filepath.Dir(d)
		if parent == d {
			return "", ""
		}

		d = parent
	}
}

// mainWorktree is the main checkout's root for a linked worktree, whose
// .git file reads "gitdir: <main>/.git/worktrees/<name>". "" otherwise.
func mainWorktree(gitPath string) string {
	fi, err := os.Lstat(gitPath)
	if err != nil || fi.IsDir() {
		return ""
	}

	b, err := os.ReadFile(gitPath)
	if err != nil {
		return ""
	}

	target, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return ""
	}

	target = strings.TrimSpace(target)
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(gitPath), target)
	}

	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	}

	sep := string(filepath.Separator)
	i := strings.LastIndex(target, sep+".git"+sep+"worktrees"+sep)
	if i < 0 {
		return ""
	}

	return target[:i]
}

func named(name string, src Source, pin string) (Selection, error) {
	s := Selection{Name: name, Source: src, Pin: pin}
	if name == Legacy {
		return s, nil
	}

	if err := ValidName(name); err != nil {
		return s, fmt.Errorf("%s: %w", src, err)
	}

	return s, nil
}

// readPin reads one pin file. Only a file that does not exist is no pin.
// One that exists and cannot be read, or is empty, is an error: skipping it
// would fall through to a broader rung, ultimately the legacy (production)
// files, which is the wrong way to fail.
func readPin(path string) (string, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}

	if err != nil {
		return "", false, err
	}

	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", false, errors.New("the pin file is empty (remove it, or name a profile in it)")
	}

	return v, true, nil
}

// DefaultPinPath is ~/.parley/default.
func DefaultPinPath() string { return filepath.Join(Home(), "default") }

// UsedBy says what uses the profile name, other than the session own: the
// machine default, a project pin from cwd up, or the pin of another session
// or of a terminal session. "" when nothing that parley can see uses it.
func UsedBy(name, own, cwd string) string {
	if v, ok, _ := readPin(DefaultPinPath()); ok && v == name {
		return "the machine default"
	}

	if cwd != "" {
		for _, c := range projectPins(cwd) {
			if v, ok, _ := readPin(c.path); ok && v == name {
				return "the project " + filepath.Dir(c.path)
			}
		}
	}

	sessions, _ := os.ReadDir(filepath.Join(Home(), "sessions"))
	for _, s := range sessions {
		for _, file := range []string{"profile", "terminal-profile"} {
			if s.Name() == own && file == "profile" {
				continue
			}

			if v, ok, _ := readPin(SessionFile(s.Name(), file)); ok && v == name {
				return "the session " + s.Name()
			}
		}
	}

	return ""
}

// SessionPinPath is ~/.parley/sessions/<sid>/profile, or "" for a session
// id that could not be a directory name.
func SessionPinPath(session string) string { return SessionFile(session, "profile") }

// terminalPinPath is the choice for the agents of a terminal session. It is a
// file of its own: the session pin of a tab, which parley 0.9.0 wrote too, is
// for the person's own commands there, and an agent that runs in the tab must
// not change who it is when parley is updated.
func terminalPinPath(session string) string { return SessionFile(session, "terminal-profile") }

// SessionFile is ~/.parley/sessions/<sid>/<name>, or "" for a session id
// that could not be a directory name.
func SessionFile(session, name string) string {
	session = strings.TrimSpace(session)
	if session == "" || strings.ContainsAny(session, `/\`) || session == "." || session == ".." {
		return ""
	}

	return filepath.Join(Home(), "sessions", session, name)
}

// checkUsable refuses to pin a profile that is not there: a pin to nothing
// would leave every later command refusing to act.
func checkUsable(name string) error {
	if name == Legacy {
		return nil
	}

	_, _, err := Load(name)
	return err
}

// UseDefault makes name the machine default. Legacy removes the default,
// so the ladder falls through to the pre-profile layout.
func UseDefault(name string) error {
	if err := checkUsable(name); err != nil {
		return err
	}

	if name == Legacy {
		err := os.Remove(DefaultPinPath())
		if os.IsNotExist(err) {
			return nil
		}

		return err
	}

	return writeAtomic(DefaultPinPath(), []byte(name+"\n"), 0o600)
}

// PinSession makes session use name until the pin is removed.
func PinSession(session, name string) error {
	path := SessionPinPath(session)
	if path == "" {
		return errors.New("profile use --session: no usable session id")
	}

	if err := checkUsable(name); err != nil {
		return err
	}

	return writeAtomic(path, []byte(name+"\n"), 0o600)
}

// PinTerminal makes a terminal session use name: the agents that are started in
// it, and the person's own commands, whose earlier pin there ends.
func PinTerminal(session, name string) error {
	path := terminalPinPath(session)
	if path == "" {
		return errors.New("profile use --session: no usable session id")
	}

	if err := checkUsable(name); err != nil {
		return err
	}

	if err := writeAtomic(path, []byte(name+"\n"), 0o600); err != nil {
		return err
	}

	if err := os.Remove(SessionPinPath(session)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(err, os.Remove(path))
	}

	return nil
}

// PinProject makes cwd use name (all harnesses that run there).
func PinProject(cwd, name string) error {
	if err := checkUsable(name); err != nil {
		return err
	}

	return writeAtomic(filepath.Join(cwd, ProjectFile), []byte(name+"\n"), 0o644)
}
