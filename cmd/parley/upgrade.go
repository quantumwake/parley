package main

// upgrade.go — `parley upgrade`, and what a command prints when parley is
// too old for its directory.
//
// Problem: a statefs directory can refuse a parley older than its floor
// (pkg/clientver). The way out was two commands a person had to know: the
// install script, and `claude plugin update` for the Claude Code plugin.
// The old advice named only the second, which does not move a binary that
// install.sh put in ~/.statefs-ai/bin.
//
// Decision: one command does both. It downloads the official install.sh
// and runs it with sh: that puts the newest binary in place and runs
// `parley setup auto`. Then, when the claude CLI is here and has the
// parley plugin, it runs `claude plugin update parley@parley`. It changes
// this machine, so an agent session may not run it (notForAgent): it
// prints the command for the person instead. --check only reports, so it
// runs anywhere.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
)

// exitTooOld is the exit code of a command that stopped because this
// parley is too old for its directory (3 is a sign-in or enrollment to
// fix, 4 any other error).
const exitTooOld = 5

// upgradeDeps is what `parley upgrade` touches outside itself. Tests
// replace it, so no test downloads or runs the real installer or claude.
type upgradeDeps struct {
	scriptURL string
	client    func() *http.Client
	run       func(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error
	lookPath  func(string) (string, error)
	plugin    func() bool // the Claude Code plugin parley@parley is installed
	goos      string
}

var upgradeWith = upgradeDeps{
	scriptURL: clientver.InstallScriptURL,
	client:    func() *http.Client { return netfence.Client(60 * time.Second) },
	run:       runAttached,
	lookPath:  exec.LookPath,
	plugin:    plugin.ClaudePluginInstalled,
	goos:      runtime.GOOS,
}

// runAttached runs a program with this terminal as its stdin.
func runAttached(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, stdout, stderr
	return cmd.Run()
}

// installerUserAgent names the download and nothing else, as the release
// check does (pkg/plugin/update.go).
const installerUserAgent = "parley-upgrade"

const upgradeUsage = "usage: parley upgrade [--check] [--verbose]"

func cmdUpgrade(ctx context.Context, args []string) error {
	return runUpgrade(ctx, args, upgradeWith, os.Stdout, os.Stderr)
}

func runUpgrade(ctx context.Context, args []string, d upgradeDeps, stdout, stderr io.Writer) error {
	args, verbose := takeVerbose(args)
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	check := fs.Bool("check", false, "only compare this version with the newest release")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return errors.New(upgradeUsage)
	}

	if *check {
		return upgradeCheck(ctx, stdout)
	}

	errs := newPrinter(stderr)
	if d.goos == "windows" {
		errs.Line("%s parley upgrade runs the install script for macOS and Linux. On Windows, run in PowerShell:", errs.Bad("✗"))
		errs.Line("  irm https://raw.githubusercontent.com/%s/main/install.ps1 | iex", plugin.ReleaseRepo)
		return errors.New("parley upgrade: not on Windows")
	}

	// It replaces the binary every session on this machine runs: the
	// person decides, in their own terminal.
	if err := notForAgent("an upgrade of parley on this machine"); err != nil {
		errs.Line("Ask the user to run this in their own terminal:")
		errs.Line("  %s", clientver.UpgradeCommand)
		return err
	}

	out := newPrinter(stdout)
	out.Heading("Upgrading parley " + strings.TrimSpace(version))
	dir, err := os.MkdirTemp("", "parley-upgrade-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	script := filepath.Join(dir, "install.sh")
	if err := downloadInstaller(ctx, d, script); err != nil {
		errs.Line("%s could not download the installer: %v", errs.Bad("✗"), err)
		byHand(errs)
		return fmt.Errorf("parley upgrade: %w", err)
	}

	out.Success("downloaded the installer")
	if verbose {
		out.Line("    %s", out.Faint(d.scriptURL))
	}

	shArgs := []string{script}
	if verbose {
		shArgs = append(shArgs, "--verbose")
	}

	if err := d.run(ctx, "sh", shArgs, stdout, stderr); err != nil {
		errs.Line("%s the installer failed: %v", errs.Bad("✗"), err)
		byHand(errs)
		return fmt.Errorf("parley upgrade: the installer failed: %w", err)
	}

	out.Success("installed the newest parley")
	if err := upgradePlugin(ctx, d, out, errs, stdout, stderr); err != nil {
		return err
	}

	out.Blank()
	out.Line("Next: restart the agent sessions, so they use the new parley.")
	return nil
}

// upgradePlugin updates the Claude Code plugin when the claude CLI is here
// and has it. A machine without either has nothing to update.
func upgradePlugin(ctx context.Context, d upgradeDeps, out, errs *termui.Printer, stdout, stderr io.Writer) error {
	claude, err := d.lookPath("claude")
	switch {
	case err != nil:
		out.Line("%s %s", out.Faint("-"), out.Faint("Claude Code not found: no plugin to update"))
		return nil
	case !d.plugin():
		out.Line("%s %s", out.Faint("-"), out.Faint("the Claude Code plugin parley@parley is not installed: nothing to update"))
		return nil
	}

	if err := d.run(ctx, claude, []string{"plugin", "update", "parley@parley"}, stdout, stderr); err != nil {
		errs.Line("%s the Claude Code plugin was not updated: %v", errs.Bad("✗"), err)
		errs.Line("  run it by hand: %s", clientver.PluginUpdate)
		return fmt.Errorf("parley upgrade: claude plugin update failed: %w", err)
	}

	out.Success("updated the Claude Code plugin")
	return nil
}

// downloadInstaller saves the install script to path.
func downloadInstaller(ctx context.Context, d upgradeDeps, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.scriptURL, nil)
	if err != nil {
		return err
	}

	req.Header.Set("User-Agent", installerUserAgent)
	res, err := d.client().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", d.scriptURL, res.Status)
	}

	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}

	if len(b) == 0 {
		return fmt.Errorf("%s answered an empty file", d.scriptURL)
	}

	return os.WriteFile(path, b, 0o700)
}

// upgradeCheck is `parley upgrade --check`: this version, the newest
// release, and whether this directory refuses this version. It changes
// nothing.
func upgradeCheck(ctx context.Context, stdout io.Writer) error {
	env := plugin.EnvFromProcess()
	cur := strings.TrimSpace(version)
	p := newPrinter(stdout)
	p.Line("parley %s on this machine", cur)
	latest, err := plugin.CheckLatest(ctx, env, true)
	if err != nil {
		return err
	}

	switch {
	case latest == "":
		p.Warn("could not reach the release list (offline, rate-limited, a network fence, or the repository is private and `gh` is not signed in)")
	case plugin.UpgradeAvailable(cur, latest):
		p.Line("latest release: %s", latest)
		p.Warn("parley %s is released: run `%s`", latest, clientver.UpgradeCommand)
	default:
		p.Line("latest release: %s", latest)
		p.Success("up to date")
	}

	if stop := plugin.FloorStop(env); stop != nil {
		p.Warn("%s: run `%s`", stop.Error(), clientver.UpgradeCommand)
	}

	return nil
}

// byHand is the update by hand, after `parley upgrade` failed.
func byHand(p *termui.Printer) {
	p.Line("  by hand: %s", clientver.InstallCommand)
	p.Line("           %s   (then restart the agent sessions)", clientver.PluginUpdate)
}

// printTooOld is what a command prints when parley is too old for its
// directory: the reason, and how to update.
//
//	✗ parley 0.9.2 is too old for this directory; it needs 0.10.0 or newer.
//	  Update parley:   parley upgrade
//	  or by hand:      curl -fsSL …/install.sh | sh
//	                   claude plugin update parley@parley   (then restart the agent sessions)
func printTooOld(w io.Writer, e *clientver.ErrClientTooOld) {
	p := newPrinter(w)
	p.Line("%s %s.", p.Bad("✗"), e.Error())
	if e.Message != "" && !strings.Contains(e.Message, e.Error()) {
		p.Line("  %s", p.Faint("the directory says: "+e.Message))
	}

	const width = len("Update parley:")
	p.Line("  %s   %s", p.Strong(padRight("Update parley:", width)), p.Accent(clientver.UpgradeCommand))
	for i, step := range e.Steps() {
		label := padRight("", width)
		if i == 0 {
			label = padRight("or by hand:", width)
		}

		note := ""
		if strings.Contains(step, "claude plugin update") {
			note = "   " + p.Faint("(then restart the agent sessions)")
		}

		p.Line("  %s   %s%s", label, step, note)
	}
}
