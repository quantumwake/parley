package gate

// marker.go keeps the approvals that were used. An approval works once: the
// gate creates <dir>/<question id> with O_EXCL when it allows, and only the
// first create of a name can succeed, also across processes.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

// qidRe is what a question id may look like as a file name.
var qidRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// FileMarker is Marker on a directory, <datadir>/approvals-used.
type FileMarker struct {
	Dir string
	Now func() time.Time
}

// Use creates the file of qid. A file that is there already means used.
func (m FileMarker) Use(qid string) (bool, error) {
	if !qidRe.MatchString(qid) {
		return false, fmt.Errorf("%q is not a question id", qid)
	}

	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return false, err
	}

	f, err := os.OpenFile(filepath.Join(m.Dir, qid), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	_, err = fmt.Fprintln(f, m.Now().UTC().Format(time.RFC3339Nano))
	if cerr := f.Close(); err == nil {
		err = cerr
	}

	return true, err
}

// FakeMarker is Marker in memory, for tests.
type FakeMarker struct {
	mu   sync.Mutex
	used map[string]bool
	Err  error // when set, Use fails with it
}

// Use marks qid used once.
func (m *FakeMarker) Use(qid string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return false, m.Err
	}

	if m.used == nil {
		m.used = map[string]bool{}
	}

	if m.used[qid] {
		return false, nil
	}

	m.used[qid] = true
	return true, nil
}

// FakeApprovals is Approvals from a map of question id to Evidence, for tests.
type FakeApprovals struct {
	mu   sync.Mutex
	Rows map[string]Evidence
	Err  error
	// Asked records each call: channel, question id, needs.
	Asked []string
}

// Evidence answers the evidence of qid, or "no answer" when there is none.
func (f *FakeApprovals) Evidence(_ context.Context, channel, qid string, needs Kind) (Evidence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Asked = append(f.Asked, channel+" "+qid+" "+string(needs))
	if f.Err != nil {
		return Evidence{}, f.Err
	}

	ev, ok := f.Rows[qid]
	if !ok {
		return Evidence{Line: "no proof, do not act: no row with this id in the channel"}, nil
	}

	return ev, nil
}

// FakeRepos is Repos from fixed values, for tests.
type FakeRepos struct {
	Remotes map[string]string // remote name or URL to owner/name
	Heads   map[string]string // directory to branch
}

// Branch answers from Heads.
func (r FakeRepos) Branch(dir string) string { return r.Heads[dir] }

// RemoteRepo answers from Remotes; "" is origin.
func (r FakeRepos) RemoteRepo(_ string, remote string) (string, bool) {
	if remote == "" {
		remote = "origin"
	}

	repo, ok := r.Remotes[remote]
	return repo, ok
}

// FakeRecorder is Recorder in memory, for tests.
type FakeRecorder struct {
	mu   sync.Mutex
	Used []string // channel and question id of each use
	Err  error
}

// RecordUse notes the use, or fails with Err.
func (f *FakeRecorder) RecordUse(_ context.Context, channel, qid string, _ Action) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Err != nil {
		return f.Err
	}

	f.Used = append(f.Used, channel+" "+qid)
	return nil
}

// FakeGitHub is GitHub from fixed values, for tests.
type FakeGitHub struct {
	Pulls   map[string]Pull // "owner/name#1"
	Commits map[string]bool // "owner/name@<id>"
	Main    map[string]string
	Refs    map[string]string // "owner/name:heads/x" and "owner/name:tags/v1"
	Issues  map[string]Issue  // "owner/name#1"
	Runs    map[int]Run
	Err     error
}

// Pull answers from Pulls.
func (f FakeGitHub) Pull(_ context.Context, repo string, n int) (Pull, error) {
	return f.Pulls[fmt.Sprintf("%s#%d", repo, n)], f.Err
}

// HasCommit answers from Commits.
func (f FakeGitHub) HasCommit(_ context.Context, repo, sha string) (bool, error) {
	return f.Commits[repo+"@"+sha], f.Err
}

// Ref answers from Refs.
func (f FakeGitHub) Ref(_ context.Context, repo, ref string) (string, error) {
	return f.Refs[repo+":"+ref], f.Err
}

// Issue answers from Issues.
func (f FakeGitHub) Issue(_ context.Context, repo string, n int) (Issue, error) {
	return f.Issues[fmt.Sprintf("%s#%d", repo, n)], f.Err
}

// Run answers from Runs.
func (f FakeGitHub) Run(_ context.Context, _ string, n int) (Run, error) {
	return f.Runs[n], f.Err
}

// DefaultBranch answers from Main.
func (f FakeGitHub) DefaultBranch(_ context.Context, repo string) (string, error) {
	return f.Main[repo], f.Err
}
