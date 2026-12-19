// Package scope decides whether parley is on in a directory.
//
// Problem: parley records every agent session on the machine once it is
// installed. Some people want the reverse: parley off for every session,
// and on only in one or a few project directories.
//
// Decision: three switches, each a small file that says "on" or "off".
//
//   - A session rule lives in ~/.parley/sessions/<session id>/scope
//     (session.go). It is for one agent session, wherever it runs.
//   - The machine default lives in ~/.parley/scope (PARLEY_HOME/scope). No
//     file means on, which is how parley behaved before this switch.
//   - A project rule lives in .parley-scope in a project directory. It is
//     found by the same walk as a project's profile pin (.parley-profile,
//     pkg/profile): the directory itself, then, inside a git repository,
//     each parent up to the repository root, then the main checkout of a
//     linked worktree. So one rule at the repository root covers every
//     subdirectory and every worktree. Outside a repository only the
//     directory itself is read.
//
// The session rule wins over the project rule, and the nearest project rule
// wins over the machine default. A rule file that
// exists but does not say "on" or "off" counts as off: parley records what
// people type, so a rule it cannot read must not switch recording on.
//
// The hooks read this before they do anything else (pkg/plugin, Handle and
// RewakeHook). When parley is off for the hook's directory the hook
// answers an empty result: no enrollment, no recording, no presence, no
// network call, no text in the agent's context.
package scope

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

// ProjectFile is the project rule's file name.
const ProjectFile = ".parley-scope"

// MachineFile is the machine default's file name under the parley home.
const MachineFile = "scope"

// The words a rule file holds.
const (
	On  = "on"
	Off = "off"
)

// Source says which switch decided.
type Source string

// The switches, most specific first.
const (
	SourceSession Source = "session rule"
	SourceProject Source = "project rule"
	SourceMachine Source = "machine default"
	SourceBuiltIn Source = "built-in default"
)

// Answer is whether parley is on in one directory, and why.
type Answer struct {
	On     bool
	Source Source
	Path   string // the rule file that decided; "" for the built-in default
	Note   string // set when the file could not be read as on or off
}

// Word is "on" or "off".
func (a Answer) Word() string {
	if a.On {
		return On
	}

	return Off
}

// Why is the reason in one line, for `parley scope` and `parley status`.
func (a Answer) Why() string {
	why := string(a.Source)
	if a.Path != "" {
		why += " " + a.Path
	}

	if a.Source == SourceBuiltIn {
		why += " (no rule: parley is on unless told otherwise)"
	}

	if a.Note != "" {
		why += " (" + a.Note + ")"
	}

	return why
}

// MachinePath is ~/.parley/scope, or PARLEY_HOME/scope.
func MachinePath() string { return filepath.Join(profile.Home(), MachineFile) }

// At is the answer for dir, for a session with no rule of its own (see
// For). An empty dir is the process's working directory; with neither,
// only the machine default is read.
func At(dir string) Answer {
	if dir == "" {
		dir, _ = os.Getwd()
	}

	if dir != "" {
		if path, ok := profile.ProjectFileFor(dir, ProjectFile); ok {
			return fromFile(path, SourceProject)
		}
	}

	return Machine()
}

// Machine is the machine default alone.
func Machine() Answer {
	path := MachinePath()
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return Answer{On: true, Source: SourceBuiltIn}
	}

	return fromFile(path, SourceMachine)
}

// fromFile reads one rule file. Anything but "on" is off.
func fromFile(path string, src Source) Answer {
	a := Answer{Source: src, Path: path}
	word, err := readWord(path)
	switch {
	case err != nil:
		a.Note = "unreadable, so off: " + err.Error()
	case word == On:
		a.On = true
	case word != Off:
		a.Note = fmt.Sprintf("says %q, not on or off, so off", word)
	}

	return a
}

func readWord(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	return strings.ToLower(strings.TrimSpace(string(b))), nil
}

// SetMachine sets the machine default. On removes the file, so the machine
// is back to the built-in default; off writes it. changed is false when the
// machine already said so.
func SetMachine(on bool) (changed bool, err error) {
	before := Machine()
	path := MachinePath()
	if on {
		err := os.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		if err != nil {
			return false, err
		}

		return !before.On, nil
	}

	if before.Source == SourceMachine && !before.On && before.Note == "" {
		return false, nil
	}

	return true, writeWord(path, Off, 0o600)
}

// SetProject writes the project rule for dir at its project root
// (profile.ProjectRoot). It answers the file written and whether it
// changed.
func SetProject(dir string, on bool) (path string, changed bool, err error) {
	return setRule(filepath.Join(profile.ProjectRoot(dir), ProjectFile), on, 0o644)
}

// setRule writes on or off to a rule file, unless it already says so.
func setRule(file string, on bool, mode os.FileMode) (path string, changed bool, err error) {
	word := Off
	if on {
		word = On
	}

	if got, err := readWord(file); err == nil && got == word {
		return file, false, nil
	}

	return file, true, writeWord(file, word, mode)
}

// ClearProject removes the project rule that applies to dir, so the
// machine default decides there again. It answers the file removed, or ""
// when no rule applied.
func ClearProject(dir string) (string, error) {
	path, ok := profile.ProjectFileFor(dir, ProjectFile)
	if !ok {
		return "", nil
	}

	return path, os.Remove(path)
}

// writeWord writes word to path through a temp file and a rename, so a
// hook never reads half a file.
func writeWord(path, word string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	f, err := os.CreateTemp(filepath.Dir(path), ".scope-*")
	if err != nil {
		return err
	}

	tmp := f.Name()
	defer os.Remove(tmp) // a no-op once the rename has moved it

	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}

	if _, err := f.WriteString(word + "\n"); err != nil {
		f.Close()
		return err
	}

	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}
