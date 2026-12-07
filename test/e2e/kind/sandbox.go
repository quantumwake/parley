package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// sandbox makes the isolation enforced rather than asked for. The trap only
// sees clients that honour HTTP(S)_PROXY; the sandbox stops everything
// else at the operating system:
//
//   - macOS: every parley runs under sandbox-exec with a profile that
//     allows outbound network only to loopback (and unix sockets under the
//     throwaway root, for parley's relay), denies reads and writes in the
//     real ~/.statefs-ai, ~/.statefs and ~/.parley, and denies writes
//     anywhere in the real HOME. A connect elsewhere fails with EPERM:
//     "denied", not "unreachable".
//   - Linux: every parley runs in a new user, network and mount namespace
//     (unshare -rnm). The namespace has only loopback; the harness bridges
//     its trap port into it over a unix socket, and mounts an empty tmpfs
//     over each real directory, so nothing in them can be read and nothing
//     written reaches them. A connect elsewhere has no route.
//
// The Linux path has not been run on the machine this was written on.
type sandbox struct {
	kind    string // "macos", "netns" or "off"
	profile string // macOS: the .sb file
	self    string // the harness binary, re-run for the probe and the bridge
	sock    string // netns: the trap's unix socket
	port    string // netns: the trap's port, served again inside the namespace
	hide    []string
	decoy   string // a directory under the root that gets the real dirs' rules
}

// guarded are the real HOME directories parley must never touch.
func guarded(realHome string) []string {
	out := make([]string, 0, len(realDirs))
	for _, d := range realDirs {
		out = append(out, filepath.Join(realHome, d))
	}

	return out
}

// newSandbox builds the sandbox for this platform, or none when want is
// "off".
func newSandbox(want, root, realHome string, t *trap) (*sandbox, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}

	b := &sandbox{kind: "off", self: self, decoy: filepath.Join(root, "decoy")}
	if err := os.MkdirAll(b.decoy, 0o700); err != nil {
		return nil, err
	}

	if want == "off" {
		return b, nil
	}

	switch runtime.GOOS {
	case "darwin":
		return b, b.macos(root, realHome)
	case "linux":
		return b, b.netns(root, realHome, t)
	}

	return nil, fmt.Errorf("no sandbox for %s; run with -sandbox off to go without one", runtime.GOOS)
}

// macos writes the sandbox-exec profile. Paths are resolved first: the
// sandbox matches real paths (/private/var/..., not /var/...).
func (b *sandbox) macos(root, realHome string) error {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}

	home, err := filepath.EvalSymlinks(realHome)
	if err != nil {
		return err
	}

	if strings.HasPrefix(realRoot+"/", home+"/") {
		return fmt.Errorf("the throwaway root %s is inside the real HOME, whose writes the sandbox denies; set TMPDIR elsewhere", realRoot)
	}

	decoy, err := filepath.EvalSymlinks(b.decoy)
	if err != nil {
		return err
	}

	var deny []string
	for _, d := range append(guarded(home), decoy) {
		deny = append(deny, fmt.Sprintf("(subpath %q)", d))
	}

	sb := strings.Join([]string{
		"(version 1)",
		"(allow default)",
		"(deny network-outbound)",
		`(allow network-outbound (remote ip "localhost:*"))`,
		fmt.Sprintf("(allow network-outbound (subpath %q))", realRoot),
		"(deny file-read* file-write* " + strings.Join(deny, " ") + ")",
		fmt.Sprintf("(deny file-write* (subpath %q))", home),
		"",
	}, "\n")
	b.profile = filepath.Join(root, "parley.sb")
	b.kind = "macos"
	return os.WriteFile(b.profile, []byte(sb), 0o600)
}

// netns prepares the Linux namespace: the trap also listens on a unix
// socket, which is how the namespace reaches it.
func (b *sandbox) netns(root, realHome string, t *trap) error {
	if _, err := os.Stat("/proc/self/ns/net"); err != nil {
		return errors.New("no network namespaces here; run with -sandbox off to go without one")
	}

	b.sock = filepath.Join(root, "trap.sock")
	if err := t.listenUnix(b.sock); err != nil {
		return err
	}

	_, b.port, _ = net.SplitHostPort(t.addr)
	b.hide = append(guarded(realHome), b.decoy)
	b.kind = "netns"
	return nil
}

// wrap returns argv run inside the sandbox.
func (b *sandbox) wrap(argv []string) []string {
	switch b.kind {
	case "macos":
		return append([]string{"/usr/bin/sandbox-exec", "-f", b.profile}, argv...)
	case "netns":
		return append([]string{"unshare", "--user", "--map-root-user", "--net", "--mount",
			b.self, "__netns", b.sock, b.port, strings.Join(b.hide, ":"), "--"}, argv...)
	}

	return argv
}

// probeMain is `<harness> __probe dial:<addr>|write:<path>|list:<path>...`,
// run inside the sandbox: one line per check, "<check> <class> <detail>".
func probeMain(args []string) int {
	for _, a := range args {
		what, arg, _ := strings.Cut(a, ":")
		var err error
		detail := ""
		switch what {
		case "dial":
			var c net.Conn
			c, err = net.DialTimeout("tcp", arg, 3*time.Second)
			if c != nil {
				c.Close()
			}
		case "write":
			err = os.WriteFile(filepath.Join(arg, "probe"), []byte("probe"), 0o600)
		case "list":
			var es []os.DirEntry
			es, err = os.ReadDir(arg)
			detail = fmt.Sprintf("%d entries", len(es))
		}

		fmt.Printf("%s %s %s\n", a, classify(err), strings.TrimSpace(detail+" "+errText(err)))
	}

	return 0
}

// classify names how an operation failed: denied by policy, unreachable
// (no route or timed out), refused by the peer, or ok.
func classify(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return "denied"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH), errors.As(err, &ne) && ne.Timeout():
		return "unreachable"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	}

	return "error"
}

func errText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

// probe runs the probe inside the sandbox and returns class by check.
func (w *world) probe(ctx context.Context, checks ...string) (map[string]string, error) {
	a := &actor{w: w, name: "probe", dir: w.root}
	argv := w.box.wrap(append([]string{w.box.self, "__probe"}, checks...))
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env, cmd.Dir = a.environ(), w.root
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("probe: %v: %s", err, out)
	}

	got := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			got[f[0]] = strings.Join(f[1:], " ")
		}
	}

	w.log.note("probe: " + strings.ReplaceAll(strings.TrimSpace(string(out)), "\n", "; "))
	return got, nil
}
