//go:build linux

package procsession

import (
	"os"
	"strconv"
	"strings"
)

// startTime is the process's start: /proc/<pid>/stat field 22 (clock
// ticks since boot), qualified by this boot's id. The boot id rather
// than /proc/stat's btime: btime is computed from the wall clock and can
// read a second apart from one call to the next, and the same process
// must give the same id every time.
func startTime(pid int) (string, bool) {
	fields := stat(pid)
	if fields == nil {
		return "", false
	}

	ticks := fields[22-3]
	boot, _ := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(boot)) + ":" + ticks, true
}

// stat is /proc/<pid>/stat from field 3 on, nil when it cannot be read. The
// command name (field 2) may hold spaces and parentheses, so the rest starts
// after its last ')'.
func stat(pid int) []string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil
	}

	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return nil
	}

	fields := strings.Fields(s[i+1:])
	if len(fields) < 20 {
		return nil
	}

	return fields
}

// parentOf is the parent of a process, 0 when it cannot be read.
func parentOf(pid int) int {
	fields := stat(pid)
	if fields == nil {
		return 0
	}

	ppid, _ := strconv.Atoi(fields[4-3])
	return ppid
}

// ttyName is the terminal the process's stdin is, as /dev names it
// (pts/4), when it is one.
func ttyName(pid int) string {
	target, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/0")
	if err != nil || !strings.HasPrefix(target, "/dev/") {
		return ""
	}

	name := strings.TrimPrefix(target, "/dev/")
	if !strings.HasPrefix(name, "pts/") && !strings.HasPrefix(name, "tty") {
		return ""
	}

	return name
}

// platformMachineID is systemd's machine id, or D-Bus's where that is
// the only one.
func platformMachineID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return strings.TrimSpace(string(b))
		}
	}

	return ""
}

// pid1Name is pid 1's command name, /proc/1/comm.
func pid1Name() string {
	b, err := os.ReadFile("/proc/1/comm")
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(b))
}
