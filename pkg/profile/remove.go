package profile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// RemovedDir is where Remove puts the files of a profile.
func RemovedDir() string { return filepath.Join(Home(), "removed") }

// Remove puts a profile aside: its whole directory moves to RemovedDir, so a
// mistake can be undone. It answers the new place. The keys and the sign-in
// in it still work until somebody deletes them or revokes them at the
// directory.
//
// The machine's default cannot be removed: every hook and session with no
// pin would then refuse to act.
func Remove(name string, now time.Time) (string, error) {
	if name == Legacy {
		return "", fmt.Errorf("%s is the layout from before profiles; it cannot be removed here", Legacy)
	}

	if err := ValidName(name); err != nil {
		return "", err
	}

	dir := filepath.Dir(PathsFor(name).Config)
	if _, err := os.Stat(PathsFor(name).Config); err != nil {
		return "", fmt.Errorf("no such profile %q (parley profile list)", name)
	}

	b, err := os.ReadFile(DefaultPinPath())
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}

	if strings.TrimSpace(string(b)) == name {
		return "", fmt.Errorf("%s is this machine's default profile. Choose another one first: parley profile use <name>", name)
	}

	if err := os.MkdirAll(RemovedDir(), 0o700); err != nil {
		return "", err
	}

	to := filepath.Join(RemovedDir(), name+"-"+now.UTC().Format("20060102T150405.000000000"))
	return to, os.Rename(dir, to)
}
