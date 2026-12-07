//go:build !windows

package plugin

import (
	"os"
	"testing"
)

// ps reads a real process: this test's, whose parent is go test.
func TestReadProcInfoReadsThisProcess(t *testing.T) {
	ppid, start, comm, ok := readProcInfo(os.Getpid())
	if !ok || ppid != os.Getppid() || len(start) < 10 || comm == "" {
		t.Fatalf("ppid %d (want %d), start %q, comm %q, ok %v", ppid, os.Getppid(), start, comm, ok)
	}

	_, again, _, _ := readProcInfo(os.Getpid())
	if again != start {
		t.Fatalf("a process's start reads the same twice: %q, %q", start, again)
	}

	if _, _, _, ok := readProcInfo(1 << 30); ok {
		t.Fatal("a pid that does not exist reads as gone")
	}
}
