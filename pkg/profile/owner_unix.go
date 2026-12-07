//go:build unix

package profile

import (
	"os"
	"syscall"
)

// ownedByMe reports whether path is missing or owned by this user (a
// variable so a test can stand in another owner). A
// missing file is "mine" so the caller's ENOENT handling decides.
var ownedByMe = ownedByMeStat

func ownedByMeStat(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil {
		return true
	}

	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
