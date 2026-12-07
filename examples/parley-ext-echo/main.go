// Command parley-ext-echo is the sample extension (package echo) served
// over stdio with the sdk. It is what the conformance suite starts, and
// the smallest complete example of an out-of-process extension.
//
// Two variables exist for tests only:
//
//	PARLEY_EXT_ECHO_PROTOCOL=<n>  claim protocol n in the manifest (0: none)
//	PARLEY_EXT_ECHO_MUTE=1        read stdin, never answer (a hung hello)
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/quantumwake/parley/examples/parley-ext-echo/echo"
	"github.com/quantumwake/parley/pkg/ext/sdk"
)

func main() {
	if os.Getenv("PARLEY_EXT_ECHO_MUTE") != "" {
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}

	e := echo.New()
	if v, ok := os.LookupEnv("PARLEY_EXT_ECHO_PROTOCOL"); ok {
		n, _ := strconv.Atoi(v)
		e.Protocol = &n
	}
	e.Crash = func() { os.Exit(3) }
	e.Garbage = func() { _, _ = os.Stdout.WriteString("this is not json\n") }
	e.Stderr = func(s string) { fmt.Fprintln(os.Stderr, s) }
	e.OnClose = func(n int) { fmt.Fprintf(os.Stderr, "echo: closing after %d presence events\n", n) }
	e.Orphan = orphan

	if err := sdk.Serve(e); err != nil {
		fmt.Fprintln(os.Stderr, "parley-ext-echo:", err)
		os.Exit(1)
	}
}

// orphan starts a grandchild that holds this process's stdout open, the
// way a careless extension's helper would, and exits when asked: the host
// must still see the exit, and stop the grandchild with the group.
func orphan(exit bool) (int, error) {
	cmd := exec.Command("/bin/sleep", "30")
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	if exit {
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(4)
		}()
	}

	return pid, nil
}
