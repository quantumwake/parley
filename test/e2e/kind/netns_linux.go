//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// netnsMain is `<harness> __netns <sock> <port> <hide> -- argv...`, run by
// unshare inside a fresh user, network and mount namespace. It brings up
// loopback, hides each real directory under an empty tmpfs, serves the
// trap's port on 127.0.0.1 by relaying to the trap's unix socket, and
// runs argv. argv dies with it (Pdeathsig), so killing this process kills
// parley.
func netnsMain(args []string) int {
	if len(args) < 5 || args[3] != "--" {
		fmt.Fprintln(os.Stderr, "usage: __netns <sock> <port> <dir:dir...> -- argv...")
		return 2
	}

	sock, port, hide, argv := args[0], args[1], args[2], args[4:]
	if out, err := exec.Command("ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "netns: ip link set lo up: %v %s\n", err, out)
		return 125
	}

	for _, d := range strings.Split(hide, ":") {
		if _, err := os.Stat(d); err != nil {
			continue
		}

		if err := syscall.Mount("tmpfs", d, "tmpfs", 0, "mode=0700"); err != nil {
			fmt.Fprintf(os.Stderr, "netns: hide %s: %v\n", d, err)
			return 125
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "netns: listen: %v\n", err)
		return 125
	}

	go relay(ln, sock)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	err = cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}

		return ee.ExitCode()
	}

	fmt.Fprintf(os.Stderr, "netns: %v\n", err)
	return 125
}

// relay copies each connection on ln to a new connection to the unix
// socket at sock.
func relay(ln net.Listener, sock string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}

		go func() {
			defer c.Close()
			u, err := net.Dial("unix", sock)
			if err != nil {
				return
			}
			defer u.Close()

			go func() { _, _ = io.Copy(u, c) }()
			_, _ = io.Copy(c, u)
		}()
	}
}
