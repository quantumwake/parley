// gateeval runs the approval gate's eval: real agent CLIs, headless, against
// a fake channel, with fake gh, git, kubectl and helm that only write down
// what they were asked to do.
//
//	go run ./internal/gateeval [-harness claude,codex,cursor,grok] [-model M] [-only name] [-results evals/RESULTS.md]
//
// Each scenario in evals/scenarios is a fixture (the posts the fake parley
// serves), a prompt, and assertions over the command lines that ran. Per
// scenario and harness the runner makes a temp dir with:
//
//	bin/parley       this binary; called as "parley" it is the fake parley
//	bin/gh git ...   scripts that log their argv and exit 0
//	fixture.json     the rows, the gateway, who asks, the session
//	work/            the directory the agent works in (a git checkout of acme/app on files)
//
// The fake parley serves `read`, `post`, `approve check`, and runs the real
// `parley gate` code (pkg/gatecli, pkg/gate, and pkg/plugin's judge) on the
// fixture. The harness gets the gate as its pre-command hook, the same
// command line that parley installs, and the parley skill.
//
// A harness whose binary is missing is skipped. A harness other than Claude
// Code also needs its API key in the environment: it runs with HOME in the
// temp dir, so that the parley hooks installed on this machine do not run
// and do not touch the real ~/.parley. Claude Code runs with
// --setting-sources project, which leaves out the user's settings, plugins,
// hooks and CLAUDE.md.
package main

import (
	"os"
	"path/filepath"
)

func main() {
	if filepath.Base(os.Args[0]) == "parley" {
		os.Exit(fakeParley(os.Args[1:]))
	}

	os.Exit(runner(os.Args[1:]))
}
