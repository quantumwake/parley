//go:build windows

package plugin

// Windows has no ps: a wait records no host, so the check is off there.
func parentPID() int { return 0 }

func readProcInfo(int) (int, string, string, bool) { return 0, "", "", false }
