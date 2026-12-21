package plugin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/store"
)

// Sessions lists the agent sessions this identity recorded, newest first,
// and for each says how to resume it from this machine: `claude --resume`
// when its Claude Code transcript is under claudeDir, `codex resume` when its
// Codex rollout is under the Codex home, `cursor-agent --resume` when its
// chat meta.json is under the Cursor chats directory. A resume line is
// printed only when that file exists, so it is never offered when it cannot work.
func Sessions(ctx context.Context, env Env, claudeDir string, limit int, w io.Writer) error {
	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	author := authorOf(env)
	if author == "" {
		return fmt.Errorf("sessions: no identity to list sessions for; run `parley enroll`")
	}

	metas, err := st.Find(ctx, store.Scope{"kind": "conversation", "mode": "agent", "agent": author}, sessionScan)
	if err != nil {
		return err
	}

	// The agent label is set by whoever creates a conversation, so it alone
	// does not say a session is this identity's; the owner is set by the
	// directory from the creating token and does.
	scanned := len(metas)
	cl, cerr := claimsOf(ctx, env)
	membership, err := ownerToCheck(usesDirectory(), cl, cerr)
	if err != nil {
		return err
	}

	metas = keepOwned(metas, membership)
	if len(metas) == 0 {
		fmt.Fprintf(w, "no recorded sessions for %s\n", author)
		return nil
	}

	rows := groupSessions(metas, ActivityByID(env))
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}

	// The row count is a member read per recording, so only the sessions shown pay it.
	var shown []int
	for _, r := range rows {
		shown = append(shown, r.members...)
	}

	heads := make(map[int]store.Position, len(shown))
	var mu sync.Mutex
	Parallel(len(shown), 8, func(i int) {
		if h, err := st.Head(ctx, metas[shown[i]].ID); err == nil {
			mu.Lock()
			heads[shown[i]] = h
			mu.Unlock()
		}
	})

	for _, r := range rows {
		when := "unknown time"
		if !r.last.IsZero() {
			when = r.last.Local().Format("2006-01-02 15:04")
		}

		total, known := store.Position(0), false
		for _, m := range r.members {
			if h, ok := heads[m]; ok {
				total += h
				known = true
			}
		}

		count := "? rows"
		if known {
			count = fmt.Sprintf("%d rows", total)
		}

		extra := ""
		if len(r.members) > 1 {
			extra += fmt.Sprintf("  (%d recordings)", len(r.members))
		}

		if r.id != "" && r.id == env.Session {
			extra += "  (this session)"
		}

		fmt.Fprintf(w, "%s  %-9s %s%s\n", when, count, r.title, extra)
		fmt.Fprintf(w, "    %s\n", resumeLine(claudeDir, r.id))
	}

	if scanned >= sessionScan {
		fmt.Fprintf(w, "(looked at the first %d recordings; older sessions may not be listed)\n", sessionScan)
	}

	return nil
}

// usesDirectory is false only for the file-backed store used by tests and
// offline runs, where no membership exists to check ownership against.
func usesDirectory() bool {
	return !strings.HasPrefix(os.Getenv("STATEFS_AI_STORE"), "file:")
}

// ownerToCheck decides whose ownership the listing is held to. With a
// directory, the membership must be known: if it cannot be resolved the
// listing refuses, because falling back to the client-set label would
// silently undo the ownership check exactly when something is wrong. Only a
// file-backed store, which has no memberships, passes every label match.
func ownerToCheck(directory bool, cl Claims, err error) (string, error) {
	if !directory {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("sessions: cannot tell which sessions this identity owns (%w); not listing by label alone", err)
	}

	if cl.Membership == "" {
		return "", fmt.Errorf("sessions: this identity's membership is unknown, so it cannot tell which sessions it owns; not listing by label alone")
	}

	return cl.Membership, nil
}

// keepOwned drops conversations another member created and labelled with this
// identity's name. With no known membership (no directory, a fake store) every
// label match stays: there is nothing to check ownership against.
func keepOwned(metas []store.Namespace, membership string) []store.Namespace {
	if membership == "" {
		return metas
	}

	out := make([]store.Namespace, 0, len(metas))
	for _, m := range metas {
		if m.Owner == membership {
			out = append(out, m)
		}
	}

	return out
}

// sessionScan bounds the directory query. The directory does not sort by
// time, so the newest sessions are picked from this many recordings, not
// from a page of the limit's size.
const sessionScan = 500

// sessionRow is one Claude Code session. A resumed session is recorded as
// a new conversation each time, so several namespaces can share one id.
type sessionRow struct {
	id      string
	title   string
	last    time.Time
	members []int // indexes into the metas the row was grouped from
}

func groupSessions(metas []store.Namespace, active map[string]time.Time) []sessionRow {
	byID := map[string]*sessionRow{}
	var order []*sessionRow
	for i, m := range metas {
		id := str(m.Scope["session"])
		key := id
		if key == "" {
			key = m.ID
		}

		r := byID[key]
		if r == nil {
			r = &sessionRow{id: id}
			byID[key] = r
			order = append(order, r)
		}

		r.members = append(r.members, i)
		at := startedAt(m)
		if a := active[m.ID]; a.After(at) {
			at = a
		}

		if at.After(r.last) {
			r.last = at
			if t := titleOf(m); t != "" {
				r.title = t
			}
		} else if r.title == "" {
			r.title = titleOf(m)
		}
	}

	out := make([]sessionRow, 0, len(order))
	for _, r := range order {
		out = append(out, *r)
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].last.After(out[j].last) })
	return out
}

func resumeLine(claudeDir, id string) string {
	if !validSessionID(id) {
		return "no usable session id recorded; cannot resume"
	}

	if path := transcriptPath(claudeDir, id); path != "" {
		return resumeIn(transcriptCWD(path), "claude --resume "+id, id)
	}

	// Not a Claude Code session here: a Codex one names its rollout after
	// the same id, the session_id its hooks record.
	if path := codexRollout(codexDir(), id); path != "" {
		return resumeIn(codexCWD(path, id), "codex resume "+id, id)
	}

	if path := cursorChat(cursorChats(), id); path != "" {
		return resumeIn(cursorCWD(path), "cursor-agent --resume "+id, id)
	}

	return fmt.Sprintf("no Claude Code, Codex, or Cursor transcript for %s on this machine; cannot resume it here", id)
}

// resumeIn is the line that resumes a session with command, from the
// directory it ran in when that is known and still there.
func resumeIn(cwd, command, id string) string {
	if cwd == "" {
		return command
	}

	if _, err := os.Stat(cwd); err != nil {
		return fmt.Sprintf("cannot resume: its directory %s no longer exists (session %s)", cwd, id)
	}

	return fmt.Sprintf("cd %s && %s", ShellQuote(cwd), command)
}

// validSessionID accepts what a Claude Code session id looks like. The id is
// a label any client can set, and it goes into a file glob and a line the
// user may paste into a shell, so anything else is refused.
func validSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}

	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}

	return true
}

// transcriptPath finds a session's Claude Code transcript under claudeDir
// (~/.claude by default): projects/<encoded cwd>/<session>.jsonl.
func transcriptPath(claudeDir, session string) string {
	if claudeDir == "" {
		return ""
	}

	hits, _ := filepath.Glob(filepath.Join(claudeDir, "projects", "*", session+".jsonl"))
	if len(hits) == 0 {
		return ""
	}

	return hits[0]
}

// transcriptCWD reads the working directory from the first lines of a
// transcript; the encoded project directory name is lossy, the field is not.
func transcriptCWD(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}

	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 0; n < 50 && sc.Scan(); n++ {
		var row struct {
			CWD string `json:"cwd"`
		}

		if json.Unmarshal(sc.Bytes(), &row) == nil && row.CWD != "" {
			return row.CWD
		}
	}

	return ""
}

// codexDir is where resumeLine looks for Codex rollouts; tests point it at
// a directory of their own.
var codexDir = CodexDir

// cursorChats is where resumeLine looks for Cursor Agent chats; tests point
// it at a directory of their own.
var cursorChats = CursorChatsDir

// CursorChatsDir is where Cursor Agent keeps chats: ~/.cursor/chats.
// A session is chats/<project hash>/<conversation id>/meta.json.
func CursorChatsDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".cursor", "chats")
}

// cursorChat finds a session's meta.json under root. The id was checked by
// validSessionID, so it carries nothing a glob would read as a pattern.
// When more than one project hash holds the id, the newest meta.json
// (updatedAtMs, then path) is where it was last run.
func cursorChat(root, session string) string {
	if root == "" {
		return ""
	}

	hits, _ := filepath.Glob(filepath.Join(root, "*", session, "meta.json"))
	if len(hits) == 0 {
		return ""
	}

	sort.Slice(hits, func(i, j int) bool {
		ai, aj := cursorUpdated(hits[i]), cursorUpdated(hits[j])
		if ai != aj {
			return ai < aj
		}

		return hits[i] < hits[j]
	})

	return hits[len(hits)-1]
}

func cursorUpdated(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}

	var meta struct {
		Updated int64 `json:"updatedAtMs"`
	}

	if json.Unmarshal(b, &meta) != nil {
		return 0
	}

	return meta.Updated
}

// cursorCWD reads cwd from a Cursor chat's meta.json. A missing or empty
// cwd still leaves the resume command, with no directory to cd into.
func cursorCWD(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}

	var meta struct {
		CWD string `json:"cwd"`
	}

	if json.Unmarshal(b, &meta) != nil {
		return ""
	}

	return meta.CWD
}

// CodexDir is where Codex keeps its data: CODEX_HOME, else ~/.codex.
func CodexDir() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".codex")
}

// codexRollout finds a session's Codex rollout under home, the Codex home:
// sessions/YYYY/MM/DD/rollout-<time>-<session>.jsonl. The id was checked by
// validSessionID, so it carries nothing a glob would read as a pattern.
func codexRollout(home, session string) string {
	if home == "" {
		return ""
	}

	hits, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+session+".jsonl"))
	if len(hits) == 0 {
		return ""
	}

	// When more than one rollout carries the id, the latest (by the date
	// path and the time in its name) is where it was last run.
	sort.Strings(hits)
	return hits[len(hits)-1]
}

// codexCWD reads the working directory from a rollout's session_meta line,
// the first of the file, and only when that line is this session's.
func codexCWD(path, session string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}

	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for n := 0; n < 5 && sc.Scan(); n++ {
		var row struct {
			Type    string `json:"type"`
			Payload struct {
				ID  string `json:"id"`
				CWD string `json:"cwd"`
			} `json:"payload"`
		}

		if json.Unmarshal(sc.Bytes(), &row) == nil && row.Type == "session_meta" {
			if row.Payload.ID != session {
				return ""
			}

			return row.Payload.CWD
		}
	}

	return ""
}

// ClaudeDir is where Claude Code keeps its data: CLAUDE_CONFIG_DIR, else ~/.claude.
func ClaudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".claude")
}

// startedAt is the start time from the scope label, else from the display
// name, which older conversations carry only there.
func startedAt(m store.Namespace) time.Time {
	var ms int64
	switch v := m.Scope["started_ms"].(type) {
	case int64:
		ms = v
	case int:
		ms = int64(v)
	case float64:
		ms = int64(v)
	case json.Number:
		ms, _ = v.Int64()
	}

	if ms > 0 {
		return time.UnixMilli(ms)
	}

	if t, ok := naming.StartedFromName(m.DisplayName); ok {
		return t
	}

	return time.Time{}
}

// ShellQuote is s as one word of a shell command.
func ShellQuote(s string) string {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '/' || r == '.' || r == '_' || r == '-') {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}

	return s
}
