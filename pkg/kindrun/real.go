package kindrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// Real are the ports of this process.
func Real() Ports {
	return Ports{Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ(), Kubeconfig: askKind, Run: runChild}
}

func askKind(ctx context.Context, cluster string) (string, error) {
	cmd := exec.CommandContext(ctx, "kind", "get", "kubeconfig", "--name", cluster)
	cmd.WaitDelay = time.Second
	var said strings.Builder
	cmd.Stderr = &said
	out, err := cmd.Output()
	switch {
	case ctx.Err() != nil:
		return "", errors.New("no answer; is docker running?")
	case err != nil && said.Len() > 0:
		return "", errors.New(strings.Join(strings.Fields(said.String()), " "))
	}

	return string(out), err
}

// runChild runs argv on this terminal. parley stays until the child ends, also
// after Ctrl+C, because it has the kubeconfig to take away.
func runChild(argv, env []string) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = env, os.Stdin, os.Stdout, os.Stderr
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "parley kind:", err)
		return 127
	}

	done := make(chan struct{})
	go func() {
		for {
			select {
			case s := <-sigs:
				// The terminal sends Ctrl+C and Ctrl+\ to the child itself.
				if s != os.Interrupt && s != syscall.SIGQUIT {
					_ = cmd.Process.Signal(s)
				}
			case <-done:
				return
			}
		}
	}()

	err := cmd.Wait()
	close(done)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code >= 0 {
			return code
		}

		return 1 // a signal ended it
	}

	if err != nil {
		return ExitError
	}

	return 0
}
