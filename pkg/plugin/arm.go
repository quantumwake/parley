package plugin

import (
	"embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed skills/arm/SKILL.md skills/disarm/SKILL.md skills/parley-disable/SKILL.md skills/parley-enable/SKILL.md skills/parley/SKILL.md
var skillFS embed.FS

// pluginSkills are the skills the Claude Code plugin carries itself, in
// its skills/ directory (skills/parley/SKILL.md at the repo root, kept
// byte for byte equal to the embedded copy by a test). They are not
// written to ~/.claude/skills: Claude would list the same skill twice.
// Every other host gets them from InstallSkills.
var pluginSkills = map[string]bool{"parley": true}

// claudeSkillsDir reports whether root is Claude Code's ~/.claude/skills.
func claudeSkillsDir(root string) bool {
	return filepath.Base(root) == "skills" && filepath.Base(filepath.Dir(root)) == ".claude"
}

// The armed file is the record that this session wants a listener. The wait
// exits on a post, a dead directory, or a replaced binary, and that exit
// does not clear the file, so the next session start asks for the wait
// again. disarm writes the other file and removes this one. A disarmed
// session stays quiet even when an old wait.json is still on disk.

func armedPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "armed")
}

func disarmedPath(env Env) string {
	return filepath.Join(sessionsDir(env), env.Session, "disarmed")
}

func markerSet(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func requireSession(env Env) error {
	// A terminal's or a script's derived session is a viewer: there is no
	// agent to arm a listener for.
	if env.Session == "" || isViewer(env) {
		return errors.New("no agent session (set PARLEY_SESSION, CLAUDE_CODE_SESSION_ID, GROK_SESSION_ID, CODEX_THREAD_ID, CURSOR_CONVERSATION_ID, or KAS_SESSION_ID)")
	}

	return nil
}

func writeMarker(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	return os.WriteFile(path, nil, 0o600)
}

func removeMarker(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	return err
}

// Arm records that this session wants a listener. It does not start the
// wait: the session has to run that in the background, or the posts land
// where nobody is reading.
func Arm(env Env) error {
	if err := requireSession(env); err != nil {
		return err
	}

	if err := removeMarker(disarmedPath(env)); err != nil {
		return err
	}

	return writeMarker(armedPath(env))
}

// Disarm records that this session stays quiet, and stops its wait.
func Disarm(env Env) error {
	if err := requireSession(env); err != nil {
		return err
	}

	if err := removeMarker(armedPath(env)); err != nil {
		return err
	}

	if err := writeMarker(disarmedPath(env)); err != nil {
		return err
	}

	return stopSessionWait(env)
}

// ArmStatus reports armed, disarmed, or unset, and whether a wait holds
// this session's lock. elsewhere is the other live agent process that wait
// serves, when it is not the caller's: the session is attached twice, and
// a post wakes that process, not this one.
func ArmStatus(env Env) (state string, waiting bool, elsewhere *HostProc, err error) {
	if err := requireSession(env); err != nil {
		return "", false, nil, err
	}

	state = "unset"
	switch {
	case markerSet(disarmedPath(env)):
		state = "disarmed"
	case markerSet(armedPath(env)):
		state = "armed"
	}

	waiting = waitHeld(waitDir(env))
	if waiting {
		if w, ok := readWaitState(waitFile(env)); ok {
			elsewhere = servesElsewhere(w, waitHost())
		}
	}

	return state, waiting, elsewhere, nil
}

// InstallSkills writes parley's skills under root. A file is
// replaced only when its bytes differ, and only if it is missing or was
// written by parley (the first line of our skill). A person's own skill
// of the same name is left in place.
func InstallSkills(root string) error {
	return fs.WalkDir(skillFS, "skills", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		b, err := skillFS.ReadFile(path)
		if err != nil {
			return err
		}

		name := filepath.Base(filepath.Dir(path))
		if pluginSkills[name] && claudeSkillsDir(root) {
			return nil
		}

		dest := filepath.Join(root, name, "SKILL.md")
		if old, err := os.ReadFile(dest); err == nil {
			if string(old) == string(b) {
				return nil
			}

			if !parleySkill(old) {
				return nil
			}
		}

		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}

		return os.WriteFile(dest, b, 0o644)
	})
}

func parleySkill(b []byte) bool {
	return strings.Contains(string(b), "author: parley")
}

// RemoveSkills deletes the arm, disarm and parley skills under root when
// parley wrote them. A person's own skill of the same name is left in place.
func RemoveSkills(root string) error {
	for _, name := range removableSkills {
		dest := filepath.Join(root, name, "SKILL.md")
		b, err := os.ReadFile(dest)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if !parleySkill(b) {
			continue
		}
		if err := os.Remove(dest); err != nil {
			return err
		}
		_ = os.Remove(filepath.Dir(dest))
	}
	return nil
}

// removableSkills are the skills uninstall takes back out of each host.
var removableSkills = []string{"arm", "disarm", "parley"}

// RemoveSkillsUnder removes the skills parley wrote for each host.
func RemoveSkillsUnder(home string) error {
	var first error
	for _, rel := range hostSkillDirs {
		if err := RemoveSkills(filepath.Join(home, rel)); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// hostSkillDirs are where Claude, Grok, Codex, Antigravity, and Cursor look.
// Antigravity's global customization root is ~/.gemini/config, and a skill
// there is config/skills/<name>/SKILL.md. ~/.gemini/skills is not read.
// Cursor reads ~/.cursor/skills, not ~/.cursor/skills-cursor.
var hostSkillDirs = []string{
	".grok/skills",
	".claude/skills",
	".codex/skills",
	".gemini/config/skills",
	".cursor/skills",
}

// InstallSkillsUnder writes the skills under each host directory in home.
func InstallSkillsUnder(home string) error {
	var first error
	for _, rel := range hostSkillDirs {
		if err := InstallSkills(filepath.Join(home, rel)); err != nil && first == nil {
			first = err
		}
	}

	return first
}

// InstallHostSkills writes the skills into this machine's home.
func InstallHostSkills() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	return InstallSkillsUnder(home)
}
