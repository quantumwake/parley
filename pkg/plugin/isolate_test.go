package plugin

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// No test may write outside its own temporary folders. A hook that starts a
// session calls EnsurePath, which links parley into a directory of the PATH;
// run on a machine where `parley` is a link there, a test once wrote its own
// launcher over the real one of the person who ran the tests, and the real
// `parley` then ended with 0 without running anything.
//
// closeTheMachine gives the whole package a HOME of its own and a PATH that
// holds no parley, and answers a guard: after the tests it compares what the
// real home and the real PATH held before. The guard names a file that a
// test changed, so the run fails.
func closeTheMachine() (guard func() error) {
	realHome, _ := os.UserHomeDir()
	dirs := launcherDirs(realHome)
	before := machineFiles(dirs)
	time.Sleep(100 * time.Millisecond)
	for p, sum := range machineFiles(dirs) {
		before[p] = sum // a link that was away for a moment at the first look
	}

	// Go's own caches stay where they are, so a test that builds a binary does
	// not build the world again in the new home.
	if os.Getenv("GOCACHE") == "" {
		if c, err := os.UserCacheDir(); err == nil {
			_ = os.Setenv("GOCACHE", filepath.Join(c, "go-build"))
		}
	}

	if os.Getenv("GOPATH") == "" && realHome != "" {
		_ = os.Setenv("GOPATH", filepath.Join(realHome, "go"))
	}

	home, _ := os.MkdirTemp("", "parley-test-home-")
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("USERPROFILE", home)
	var keep []string
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" {
			continue
		}

		if _, err := os.Lstat(filepath.Join(d, "parley")); err == nil {
			continue // a directory that holds a real parley
		}

		keep = append(keep, d)
	}

	empty, _ := os.MkdirTemp("", "parley-test-bin-")
	_ = os.Setenv("PATH", strings.Join(append([]string{empty}, keep...), string(os.PathListSeparator)))

	return func() error {
		defer os.RemoveAll(home)
		defer os.RemoveAll(empty)
		// The agent sessions of the person who runs the tests start parley all
		// the time, and a launcher up to 0.7.0 makes its link again on each
		// start: for a moment there is none. A real change stays.
		var err error
		for try := 0; try < 20; try++ {
			if err = sameFiles(before, machineFiles(dirs)); err == nil {
				return nil
			}

			time.Sleep(100 * time.Millisecond)
		}

		return err
	}
}

// sameFiles names a file that is in one of the two and not the same in the
// other.
func sameFiles(before, after map[string]string) error {
	for p, sum := range before {
		if after[p] != sum {
			return fmt.Errorf("a test changed %s on the real machine", p)
		}
	}

	for p := range after {
		if _, ok := before[p]; !ok {
			return fmt.Errorf("a test wrote %s on the real machine", p)
		}
	}

	return nil
}

// launcherDirs are the directories that a launcher could be written into: the
// usual ones of the real home, and each PATH directory (as the PATH is now).
//
// machineFiles is a checksum of each `parley` file in them.
func launcherDirs(home string) []string {
	dirs := []string{"/usr/local/bin", "/opt/homebrew/bin"}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), filepath.Join(home, ".statefs-ai", "bin"))
	}

	return append(dirs, filepath.SplitList(os.Getenv("PATH"))...)
}

func machineFiles(dirs []string) map[string]string {
	out := map[string]string{}
	for _, d := range dirs {
		for _, name := range []string{"parley", "parley.cmd", "parley.exe"} {
			p := filepath.Join(d, name)
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}

			out[p] = fmt.Sprintf("%x", sha256.Sum256(b))
			if t, err := os.Readlink(p); err == nil {
				out[p] += " -> " + t
			}
		}
	}

	return out
}

// probeTheRealWay is parleyProbe, except that it never runs the test binary
// itself: that would start the whole suite again.
func probeTheRealWay() {
	self, _ := os.Executable()
	real := parleyProbe
	parleyProbe = func(p string) bool {
		if abs, err := exec.LookPath(p); err == nil && abs == self {
			return false
		}

		return p != self && real(p)
	}
}
