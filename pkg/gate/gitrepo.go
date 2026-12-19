package gate

// gitrepo.go reads the branch and the remotes of a git checkout from its
// files. The gate does not run git: in a hook, git on PATH can be anything,
// and the files answer in a few microseconds.

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// GitFiles is Repos that reads .git in the directory or a parent.
type GitFiles struct{}

// gitDirs finds the git directory of dir, and the common directory that
// holds the config (they differ in a linked worktree).
func gitDirs(dir string) (gitDir, common string, ok bool) {
	if dir == "" {
		return "", "", false
	}

	for d := dir; ; {
		dotgit := filepath.Join(d, ".git")
		info, err := os.Stat(dotgit)
		if err == nil {
			return linkedDirs(d, dotgit, info.IsDir())
		}

		parent := filepath.Dir(d)
		if parent == d {
			return "", "", false
		}

		d = parent
	}
}

// linkedDirs follows a .git file ("gitdir: <path>") and a commondir file.
func linkedDirs(work, dotgit string, isDir bool) (string, string, bool) {
	gitDir := dotgit
	if !isDir {
		b, err := os.ReadFile(dotgit)
		target, found := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
		if err != nil || !found {
			return "", "", false
		}

		gitDir = abs(work, target)
	}

	common := gitDir
	if b, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common = abs(gitDir, strings.TrimSpace(string(b)))
	}

	return gitDir, common, true
}

func abs(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}

	return filepath.Join(base, p)
}

// Branch is the branch checked out in dir. A detached HEAD has none.
func (GitFiles) Branch(dir string) (string, bool) {
	gitDir, _, ok := gitDirs(dir)
	if !ok {
		return "", false
	}

	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	ref, found := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
	if err != nil || !found {
		return "", false
	}

	return ref, true
}

// remoteURLRe reads owner/name from a GitHub-style remote URL.
var remoteURLRe = regexp.MustCompile(`^(?:[a-z+]+://)?(?:[^@/]+@)?[^:/]+(?::[0-9]+)?[:/]([^/]+/[^/]+?)(?:\.git)?/?$`)

// RemoteRepo is owner/name of a remote: a URL, or a name whose url is in the
// config. "" means origin, the remote that a bare `git push` uses.
func (GitFiles) RemoteRepo(dir, remote string) (string, bool) {
	if remote == "" {
		remote = "origin"
	}

	if strings.Contains(remote, "/") || strings.Contains(remote, ":") {
		return repoOfURL(remote)
	}

	_, common, ok := gitDirs(dir)
	if !ok {
		return "", false
	}

	f, err := os.Open(filepath.Join(common, "config"))
	if err != nil {
		return "", false
	}
	defer f.Close()

	section := `[remote "` + remote + `"]`
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "[") {
			in = line == section
			continue
		}

		key, value, found := strings.Cut(line, "=")
		if in && found && strings.TrimSpace(key) == "url" {
			return repoOfURL(strings.TrimSpace(value))
		}
	}

	return "", false
}

func repoOfURL(url string) (string, bool) {
	m := remoteURLRe.FindStringSubmatch(url)
	if m == nil || !repoRe.MatchString(m[1]) {
		return "", false
	}

	return m[1], true
}
