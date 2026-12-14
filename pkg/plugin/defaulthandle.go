package plugin

// defaulthandle.go — a readable name for an agent session that has none.
//
// Problem: an agent session that acts as a PERSON's account (a profile
// signed in at an identity provider) and has no handle posts as
// "acct-<name>-<hash>#<session>". In Slack and in `parley read` that looks
// like the person wrote it.
//
// Decision: such a session gets a default handle made from its folder name,
// and is told it may choose a better one with `parley participant <name>`.
//
//   - Only for an agent session whose acting identity is known to be a
//     person. The kind comes from a small cache that every token exchange
//     refreshes (identity-kind.json); a hook never makes a network call to
//     learn it. When the kind is unknown, nothing changes.
//   - Agent, service and application identities, terminals (viewers) and
//     sessions that have a handle are left as they are.
//   - The identity stays visible. A post shows "statefs (acct-...#b88576ad)":
//     the handle, then the identity and the session (speakerOf). A handle is
//     a label the writer chose; nothing checks that it is unique, so two
//     sessions can use the same one in one channel, and the part in
//     brackets is what tells them apart.
//   - The default is marked (participant.auto), so a carry to another
//     profile does not take it along as if it were a choice.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/quantumwake/parley/pkg/profile"
)

// maxDefaultHandle keeps the default short.
const maxDefaultHandle = 20

func autoHandlePath(env Env) string {
	if env.Session == "" {
		return ""
	}

	return filepath.Join(sessionsDir(env), env.Session, "participant.auto")
}

// kindRecord is the identity kind last seen in a token, and for whom.
type kindRecord struct {
	Identity  string `json:"identity"`
	Directory string `json:"directory"`
	Kind      string `json:"kind"`
}

func kindPath(env Env) string { return filepath.Join(env.DataDir, "identity-kind.json") }

// rememberKind keeps the kind a token named, for the hooks that must not
// ask the directory. Best effort.
func rememberKind(env Env, cl Claims) {
	who := authorOf(env)
	if env.DataDir == "" || who == "" || strings.TrimSpace(cl.Kind) == "" {
		return
	}

	_ = writeJSONFile(kindPath(env), kindRecord{Identity: who, Directory: env.Directory, Kind: strings.ToLower(strings.TrimSpace(cl.Kind))})
}

// cachedKind is the kind of the acting identity from the cache, or "" when
// it is unknown or was recorded for another identity or directory.
func cachedKind(env Env) string {
	b, err := os.ReadFile(kindPath(env))
	if err != nil {
		return ""
	}

	var r kindRecord
	if json.Unmarshal(b, &r) != nil {
		return ""
	}

	if who := authorOf(env); who == "" || r.Identity != who || r.Directory != env.Directory {
		return ""
	}

	return r.Kind
}

// handleFromFolder makes a handle from the project folder's name: lower
// case, letters, digits, '.', '_' and '-', short, starting with a letter
// or digit. A folder with nothing usable gives "agent".
func handleFromFolder(cwd string) string {
	if cwd == "" {
		return "agent"
	}

	base := filepath.Base(profile.ProjectRoot(cwd))
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		switch {
		case r < 128 && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9'), r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}

	h := strings.TrimLeft(b.String(), "-._")
	for strings.Contains(h, "--") {
		h = strings.ReplaceAll(h, "--", "-")
	}

	if len(h) > maxDefaultHandle {
		h = h[:maxDefaultHandle]
	}

	h = strings.TrimRight(h, "-._")
	if ValidHandle(h) != nil {
		return "agent"
	}

	return h
}

// ensureDefaultHandle gives an agent session that acts as a person, and
// has no handle, a default one. It answers the handle it set, or "".
func ensureDefaultHandle(env Env, cwd string) string {
	if env.Session == "" || isViewer(env) || Participant(env) != "" || cachedKind(env) != "person" {
		return ""
	}

	// A handle given to one channel with `join --as` is a choice too.
	for _, s := range Subscriptions(env) {
		if s.Participant != "" {
			return ""
		}
	}

	h := handleFromFolder(cwd)
	if _, err := SetParticipant(env, h); err != nil {
		logLine(env, "default-handle", err.Error())
		return ""
	}

	if err := os.WriteFile(autoHandlePath(env), nil, 0o600); err != nil {
		logLine(env, "default-handle", err.Error())
	}

	return h
}

// defaultHandleNotice tells the agent its default name, once, at the start
// that made it.
func defaultHandleNotice(h, cmd string) string {
	return fmt.Sprintf(" This identity is a person's account, so your posts would show that account as your name. Your name here is %q, made from the folder; everyone in the channel sees it, also in Slack. Choose a better one with `%s participant <name>`; your posts always show the account beside it.", h, cmd)
}

// hintedCWD is the working directory the host named to this hook, else
// this process's own.
func hintedCWD() string {
	if h := hints.Load(); h != nil && h.cwd != "" {
		return h.cwd
	}

	cwd, _ := os.Getwd()
	return cwd
}
