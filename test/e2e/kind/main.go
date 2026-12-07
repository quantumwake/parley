package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// step is one line of the report.
type step struct {
	name  string
	run   func(context.Context) error
	fatal bool // a failure here stops the run: later steps depend on it
}

// expectedSkips are the steps allowed to skip in each mode, and why. With
// -strict (the default) any other skip fails the run: a skip is a gap in
// coverage, and it must be one somebody chose.
var expectedSkips = map[string]map[string]string{
	"env": {
		// parley on main cannot send an enrollment passphrase (survey C5);
		// core/profiles adds it. Protected enrollment is uncovered here.
		"enroll-protected": "parley enroll has no passphrase on main",
		"fence":            "the loopback fence is a profile setting",
	},
	"profile": {},
}

// knownDefects are scenarios that fail today because of a parley defect,
// with where it is. They print XFAIL and do not fail the run; one that
// starts passing prints XPASS and fails the run, so its entry is removed
// with the fix rather than forgotten.
var knownDefects = map[string]defect{}

// defect is one known parley defect: where it is, and what the failure it
// causes must say (any other failure of that scenario is a real FAIL).
type defect struct{ at, says string }

func main() {
	// The harness re-runs itself inside the sandbox for the probe and, on
	// Linux, as the namespace bridge.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "__probe":
			os.Exit(probeMain(os.Args[2:]))
		case "__netns":
			os.Exit(netnsMain(os.Args[2:]))
		}
	}

	os.Exit(run())
}

func run() int {
	oss := flag.String("statefs", envOr("STATEFS_SRC", "../statefs"), "statefs checkout (github.com/quantumwake/statefs) that brings up the kind demo (STATEFS_SRC)")
	name := flag.String("name", "parley-e2e", "kind demo name (make up NAME=)")
	port := flag.String("port", "8494", "kind demo ingress port (make up PORT=)")
	tenant := flag.String("tenant", "demo", "tenant the demo creates")
	mode := flag.String("mode", envOr("PARLEY_E2E_MODE", "env"), "env (STATEFS_* recipe) or profile (parley profile create ... --network loopback)")
	auth := flag.String("auth", envOr("PARLEY_E2E_AUTH", "enroll"), "enroll (keys from enrollment URLs) or oidc (parley login against the demo's mock IdP; needs -mode profile)")
	box := flag.String("sandbox", envOr("PARLEY_E2E_SANDBOX", "auto"), "auto (sandbox-exec on macOS, a network namespace on Linux) or off")
	repo := flag.String("repo", ".", "the parley checkout to build")
	n := flag.Int("n", 12, "concurrent posts in the ordering scenario")
	rounds := flag.Int("kills", 10, "kills at random offsets in each kill-midflight scenario")
	strict := flag.Bool("strict", true, "fail on a skip that is not expected for this mode")
	keep := flag.Bool("keep", false, "keep the throwaway root (it is kept anyway when a scenario fails)")
	verbose := flag.Bool("v", false, "print every parley command and its output as it runs")
	flag.Parse()

	switch {
	case *mode != "env" && *mode != "profile":
		fmt.Fprintln(os.Stderr, "-mode must be env or profile")
		return 2
	case *auth != "enroll" && *auth != "oidc":
		fmt.Fprintln(os.Stderr, "-auth must be enroll or oidc")
		return 2
	case *auth == "oidc" && *mode != "profile":
		fmt.Fprintln(os.Stderr, "-auth oidc needs -mode profile (the oidc auth kind is a profile setting)")
		return 2
	case *box != "auto" && *box != "off":
		fmt.Fprintln(os.Stderr, "-sandbox must be auto or off")
		return 2
	}

	allowed := map[string]string{}
	for k, v := range expectedSkips[*mode] {
		allowed[k] = v
	}

	if *box == "off" {
		allowed["sandbox"], allowed["unproxied"] = "-sandbox off", "-sandbox off"
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	realHome, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "no home directory:", err)
		return 2
	}

	// Listed before anything runs: the isolation proof compares against it.
	before, err := listReal(realHome)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	root, err := os.MkdirTemp("", "parley-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	for _, d := range []string{"home", "tmp", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}

	logFile, _ := os.OpenFile(filepath.Join(root, "transcript.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	tr := &transcript{verbose: *verbose, file: logFile}
	w := &world{root: root, tenant: *tenant, mode: *mode, auth: *auth, waits: map[*waiter]bool{}, log: tr}
	s := &suite{w: w, tag: strconv.FormatInt(time.Now().Unix()%1_000_000_000, 36), n: *n}
	actors := map[string]*actor{}
	for _, who := range []string{"alice", "bob", "carol"} {
		if actors[who], err = w.newActor(who); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}

	s.alice, s.bob, s.carol = actors["alice"], actors["bob"], actors["carol"]
	say := func(msg string) { fmt.Printf("....  %s\n", msg) }
	fmt.Printf("parley e2e on kind: mode=%s auth=%s sandbox=%s run=%s root=%s\n", *mode, *auth, *box, s.tag, root)

	defer w.stopOwn()
	steps := []step{
		{name: "cluster", fatal: true, run: func(ctx context.Context) error {
			d, err := ensureDemo(ctx, *oss, *name, *port, say)
			if err != nil {
				return err
			}

			s.d, w.directory, w.issuer = d, d.directory(), d.issuer()
			return nil
		}},
		{name: "trap", fatal: true, run: func(context.Context) error {
			t, err := startTrap(s.d.port)
			if err != nil {
				return err
			}

			w.trap = t
			return nil
		}},
		{name: "sandbox-setup", fatal: true, run: func(context.Context) error {
			b, err := newSandbox(*box, root, realHome, w.trap)
			if err != nil {
				return err
			}

			w.box = b
			say("sandbox: " + b.kind)
			return nil
		}},
		{name: "build", fatal: true, run: func(ctx context.Context) error {
			bin, err := buildParley(ctx, *repo, filepath.Join(root, "bin"))
			w.bin = bin
			return err
		}},
		{name: "sandbox", fatal: true, run: s.sandboxed(realHome)},
	}

	if *mode == "profile" {
		steps = append(steps, step{name: "profiles", fatal: true, run: s.profileReady})
	}

	switch *auth {
	case "oidc":
		// No seats are made: the directory seats each sign-in on first sight.
		steps = append(steps,
			step{name: "login-alice", fatal: true, run: s.login(s.alice)},
			step{name: "login-bob", fatal: true, run: s.login(s.bob)},
			step{name: "login-carol", fatal: true, run: s.login(s.carol)},
			step{name: "enroll-refused", run: s.enrollRefused},
		)
	default:
		steps = append(steps,
			step{name: "seats", fatal: true, run: s.seats},
			step{name: "enroll-alice", fatal: true, run: s.enroll(s.alice)},
			step{name: "enroll-bob", fatal: true, run: s.enroll(s.bob)},
			step{name: "enroll-carol", fatal: true, run: s.enroll(s.carol)},
			step{name: "enroll-protected", run: s.enrollProtected},
		)
	}

	steps = append(steps,
		step{name: "channel-create", fatal: true, run: s.channelCreate},
		step{name: "post-read", fatal: true, run: s.postRead},
		step{name: "wait-wakes", run: s.waitWakes},
		step{name: "doorbell", run: s.doorbell},
		step{name: "addressed-session", run: s.addressedSession},
		step{name: "addressed-terminal", run: s.addressedTerminal},
		step{name: "session-wakes", run: s.sessionWakes},
		step{name: "leave", run: s.leave},
		step{name: "grants", run: s.grants},
		step{name: "resume-idle-kill", run: s.resume},
		step{name: "kill-midflight-term", run: s.killMidflight(false, *rounds)},
		step{name: "kill-midflight-sess", run: s.killMidflight(true, *rounds)},
		step{name: "kill-blocked-term", run: s.killBlockedPrint(false)},
		step{name: "kill-blocked-sess", run: s.killBlockedPrint(true)},
		step{name: "kill-blocked-term-served", run: s.killBlockedServed},
		step{name: "ordering", run: s.ordering},
	)
	if *auth == "oidc" {
		steps = append(steps,
			step{name: "oidc-refresh", run: s.oidcRefresh},
			step{name: "oidc-logout", run: s.oidcLogout},
			step{name: "oidc-switch", run: s.oidcSwitch},
		)
	}

	steps = append(steps,
		step{name: "rewake-hook", run: s.rewakeHook},
		step{name: "rewake-kill-taken", run: s.rewakeKillTaken},
		step{name: "rewake-clear-window", run: s.rewakeClearWindow},
		step{name: "egress", run: s.egress},
		step{name: "trap-control", run: s.trapControl},
		step{name: "unproxied", run: s.unproxied},
		step{name: "fence", run: s.fence},
		step{name: "real-home", run: s.realHome(before, realHome)},
		step{name: "throwaway-home", run: s.throwawayHome},
	)

	passed, failed, skipped, xfailed := 0, 0, 0, 0
	notRun := "" // a fatal step this parley cannot run yet
	for _, st := range steps {
		if ctx.Err() != nil {
			fmt.Println("FAIL  interrupted")
			failed++
			break
		}

		mark := tr.mark()
		start := time.Now()
		err := st.run(ctx)
		took := time.Since(start).Round(100 * time.Millisecond)
		var sk errSkip
		isSkip := errors.As(err, &sk)
		kd, known := knownDefects[st.name]
		known = known && (err == nil || strings.Contains(err.Error(), kd.says))
		switch {
		case err == nil && known:
			failed++
			fmt.Printf("XPASS %-20s passes now: remove it from knownDefects (%s)\n", st.name, kd.at)
		case err == nil:
			passed++
			fmt.Printf("PASS  %-20s %s\n", st.name, took)
		case isSkip && st.fatal && allowed[st.name] == "":
			notRun = redact(sk.why)
		case isSkip && *strict && allowed[st.name] == "":
			failed++
			fmt.Printf("FAIL  %-20s unexpected skip: %s\n", st.name, redact(sk.why))
		case isSkip:
			skipped++
			fmt.Printf("SKIP  %-20s %s\n", st.name, redact(sk.why))
		case known:
			xfailed++
			fmt.Printf("XFAIL %-20s %s\n      known defect: %s\n", st.name, redact(err.Error()), kd.at)
		default:
			failed++
			fmt.Printf("FAIL  %-20s %s\n", st.name, redact(err.Error()))
			for _, l := range tr.since(mark) {
				fmt.Println(l)
			}
		}

		if notRun != "" || (err != nil && !isSkip && !known && st.fatal) {
			if notRun == "" {
				fmt.Println("....  stopping: later scenarios depend on this one")
			}
			break
		}
	}

	w.stopOwn()
	if w.trap != nil {
		w.trap.stop()
	}

	if notRun != "" {
		_ = os.RemoveAll(root)
		fmt.Printf("NOT RUN  %s\n", notRun)
		return 3
	}

	if s.d != nil {
		fmt.Printf("....  demo left up: %s (make down NAME=%s in %s)\n", s.d.directory(), s.d.name, s.d.oss)
	}

	if failed > 0 {
		removeKeys(root)
		fmt.Printf("....  transcript and state kept in %s (identity keys and token caches removed)\n", root)
		fmt.Printf("FAIL  %d failed, %d passed, %d skipped, %d known defects\n", failed, passed, skipped, xfailed)
		return 1
	}

	if *keep {
		fmt.Printf("....  state kept in %s\n", root)
	} else {
		_ = os.RemoveAll(root)
	}

	fmt.Printf("PASS  %d passed, %d skipped, %d known defects\n", passed, skipped, xfailed)
	return 0
}

// removeKeys deletes the demo identities' private keys and bearer caches
// from a root kept for debugging; the transcript and the rest stay.
func removeKeys(root string) {
	_ = filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}

		if de.IsDir() && (de.Name() == "tokens" || de.Name() == "cache") {
			_ = os.RemoveAll(p)
			return fs.SkipDir
		}

		if !de.IsDir() && de.Name() == "identity" {
			_ = os.Remove(p)
		}

		return nil
	})
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}

	return def
}
