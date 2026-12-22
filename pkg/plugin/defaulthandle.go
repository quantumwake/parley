package plugin

// defaulthandle.go — what is left of the default name made from the folder.
//
// An older parley gave an agent session that acts as a person, and had no
// name, a default one made from its folder name, marked by participant.auto.
// The owner's rule of 2026-12-21 ("no name, no post") removed it: a folder
// name is the same for every session in that folder, so it tells nobody
// apart. A marked name is taken away (dropFolderName, actingchange.go), and
// the session chooses one.
//
// The kind cache stays: every token exchange records whether the identity
// is a person.

import (
	"os"
	"path/filepath"
	"strings"
)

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

// hintedCWD is the working directory the host named to this hook, else
// this process's own.
func hintedCWD() string {
	if h := hints.Load(); h != nil && h.cwd != "" {
		return h.cwd
	}

	cwd, _ := os.Getwd()
	return cwd
}
