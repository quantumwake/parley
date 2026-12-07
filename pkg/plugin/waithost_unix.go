//go:build !windows

package plugin

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func parentPID() int { return os.Getppid() }

// readProcInfo asks ps; lstart is five words ("Mon Oct 13 06:33:26 2026").
func readProcInfo(pid int) (ppid int, start, comm string, ok bool) {
	out, err := exec.Command("ps", "-o", "ppid=", "-o", "lstart=", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, "", "", false
	}

	f := strings.Fields(string(out))
	if len(f) < 7 {
		return 0, "", "", false
	}

	ppid, err = strconv.Atoi(f[0])
	if err != nil {
		return 0, "", "", false
	}

	return ppid, strings.Join(f[1:6], " "), strings.Join(f[6:], " "), true
}
