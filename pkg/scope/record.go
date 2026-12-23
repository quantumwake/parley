package scope

// record.go is the projects that this user does not record: parley stays on
// there, and no session is recorded (`parley record off --project`).
//
// Decision: the list is the user's own file under ~/.parley, not a file in the
// project. A file in the project goes away with `git clean` or a change of
// branch, and recording would start again without a word; and a project that
// somebody else wrote could say "on". The list can only turn recording off.
//
// A list that cannot be read counts as off everywhere: nobody can say which
// project may be recorded.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
)

// RecordList is the file that holds the list.
func RecordList() string { return filepath.Join(profile.Home(), "unrecorded.json") }

// NotRecorded is the entry that keeps a directory's sessions from being
// recorded. The zero value is none.
type NotRecorded struct {
	Project string // its folder, or the list's own path when that cannot be read
	SinceMs int64
}

// unrecorded is the list on disk: each project's folder, and since when.
type unrecorded struct {
	Projects map[string]int64 `json:"projects"`
}

func readUnrecorded() (unrecorded, error) {
	u := unrecorded{}
	b, err := os.ReadFile(RecordList())
	if err == nil {
		err = json.Unmarshal(b, &u)
	}

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return unrecorded{Projects: map[string]int64{}}, nil
	case err == nil && u.Projects == nil:
		err = errors.New(`it has no "projects"`)
	}

	if err != nil {
		return u, fmt.Errorf("%s: %w", RecordList(), err)
	}

	return u, nil
}

func (u unrecorded) write() error {
	b, err := json.MarshalIndent(u, "", "  ")
	if err != nil {
		return err
	}

	if err := os.MkdirAll(profile.Home(), 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(profile.Home(), ".unrecorded-*")
	if err != nil {
		return err
	}

	_, err = tmp.Write(append(b, '\n'))
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), RecordList())
	}

	if err != nil {
		os.Remove(tmp.Name())
	}

	return err
}

// RecordRule is what keeps a session in dir from being recorded: an entry for
// dir, for a folder above it, or for the repository whose worktree it is in. Of
// several it is the one that was made last.
func RecordRule(dir string) NotRecorded {
	u, err := readUnrecorded()
	if err != nil {
		return NotRecorded{Project: RecordList()}
	}

	if len(u.Projects) == 0 {
		return NotRecorded{}
	}

	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return NotRecorded{Project: RecordList()}
		}
	}

	var last NotRecorded
	for _, p := range u.covering(dir) {
		if since := u.Projects[p]; last.Project == "" || since > last.SinceMs {
			last = NotRecorded{Project: p, SinceMs: since}
		}
	}

	return last
}

// RecordSince is when an entry was made, 0 when there is none.
func RecordSince(project string) int64 {
	u, _ := readUnrecorded()
	return u.Projects[project]
}

// StillNotRecorded says whether the list still holds an entry.
func StillNotRecorded(project string) bool {
	u, err := readUnrecorded()
	if err != nil {
		return true
	}

	_, ok := u.Projects[project]
	return ok
}

// SetProjectRecord puts dir's project on the list, or takes off it every entry
// that covers dir. It answers the entries that it changed, and for "off" the
// project also when it was there already. Call it under a lock.
func SetProjectRecord(dir string, on bool, now time.Time) (projects []string, changed bool, err error) {
	u, err := readUnrecorded()
	if err != nil {
		return nil, false, err
	}

	if on {
		projects = u.covering(dir)
		for _, p := range projects {
			delete(u.Projects, p)
		}

		if len(projects) == 0 {
			return nil, false, nil
		}

		return projects, true, u.write()
	}

	// A linked worktree goes on the list by its own folder too: without its .git
	// file, nothing says which repository it is of.
	projects = []string{recordProject(dir)}
	if root := profile.ProjectRoot(dir); root != projects[0] {
		projects = append(projects, root)
	}

	for _, p := range projects {
		if tooWide(p) {
			return nil, false, fmt.Errorf("%s holds more than one project, so it cannot go on the list. `parley scope off` turns parley off everywhere", p)
		}

		if _, ok := u.Projects[p]; !ok {
			u.Projects[p], changed = now.UnixMilli(), true
		}
	}

	if !changed {
		return projects, false, nil
	}

	return projects, true, u.write()
}

// tooWide is the home folder and each folder above it. A repository's .git file
// can name any folder, and an entry for one of these would cover every project.
func tooWide(project string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		home = string(filepath.Separator)
	}

	return slices.ContainsFunc(append(upwards(home), upwards(realPath(home))...), func(p string) bool { return samePath(p, project) })
}

// recordProject is the folder that stands for dir's project: the main checkout
// for a linked worktree, which outlives the worktree, or the shared git folder
// when there is no main checkout.
func recordProject(dir string) string {
	root := profile.ProjectRoot(dir)
	common, linked := commonDir(root)
	switch {
	case !linked:
		return root
	case filepath.Base(common) == ".git":
		return filepath.Dir(common)
	}

	return common
}

// covering is the entries that cover dir, sorted.
func (u unrecorded) covering(dir string) []string {
	places, repos := placesOf(dir)
	var out []string
	for project := range u.Projects {
		common, _ := commonDir(project)
		if slices.ContainsFunc(places, func(p string) bool { return samePath(p, project) }) ||
			(common != "" && slices.ContainsFunc(repos, func(r string) bool { return samePath(r, common) })) {
			out = append(out, project)
		}
	}

	slices.Sort(out)
	return out
}

// placesOf is dir and each folder above it, by the name it was given and by its
// real one, and the same for the git folder of each repository on the way.
func placesOf(dir string) (places, repos []string) {
	for _, d := range []string{dir, realPath(dir)} {
		for _, p := range upwards(d) {
			places = append(places, p)
			if common, _ := commonDir(p); common != "" {
				repos = append(repos, common)
				places = append(places, upwards(common)...)
			}
		}
	}

	slices.Sort(places)
	slices.Sort(repos)
	return slices.Compact(places), slices.Compact(repos)
}

func upwards(dir string) []string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}

	out := []string{dir}
	for parent := filepath.Dir(dir); parent != dir; parent = filepath.Dir(dir) {
		dir = parent
		out = append(out, dir)
	}

	return out
}

// commonDir is the git folder that all worktrees of the checkout at root
// share, "" when root is no checkout. linked says that root is a linked
// worktree.
func commonDir(root string) (dir string, linked bool) {
	dotGit := filepath.Join(root, ".git")
	fi, err := os.Stat(dotGit)
	if err != nil {
		return "", false
	}

	if fi.IsDir() {
		return realPath(dotGit), false
	}

	b, err := os.ReadFile(dotGit)
	target, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if err != nil || !ok {
		return "", false
	}

	git := from(root, strings.TrimSpace(target))
	// A linked worktree's folder is <shared>/worktrees/<name>. A submodule has
	// a git folder of its own.
	if up := filepath.Dir(git); filepath.Base(up) == "worktrees" {
		return realPath(filepath.Dir(up)), true
	}

	return realPath(git), false
}

// InGit is true when root is the root of a checkout.
func InGit(root string) bool {
	git, _ := commonDir(root)
	return git != ""
}

// ExcludeFromGit keeps a file of the checkout at root out of commits: it adds
// the name to info/exclude in the git folder, which is this machine's own and
// not part of the repository. It does nothing outside a checkout.
func ExcludeFromGit(root, name string) error {
	git, _ := commonDir(root)
	if git == "" {
		return nil
	}

	path := filepath.Join(git, "info", "exclude")
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	for line := range strings.Lines(string(b)) {
		if strings.TrimSpace(line) == name {
			return nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}

	line := name + "\n"
	if len(b) > 0 && b[len(b)-1] != '\n' {
		line = "\n" + line
	}

	_, err = f.WriteString(line)
	return errors.Join(err, f.Close())
}

func from(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}

	return filepath.Join(base, path)
}

func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}

	return filepath.Clean(path)
}

// samePath is true for two names of one folder too, such as another case or
// another way to write an accent on a Mac.
func samePath(a, b string) bool {
	if a == b {
		return true
	}

	x0, y0 := filepath.Base(a), filepath.Base(b)
	if isASCII(x0) && isASCII(y0) && !strings.EqualFold(x0, y0) {
		return false // the usual case, with no look at the disk
	}

	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(x, y)
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > 127 })
}
