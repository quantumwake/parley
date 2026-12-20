package main

// record.go is `parley record off|on|status [--project]`: is this session
// recorded, or any session of this project. The channels, the listener and
// presence are not touched; `parley scope` is the switch for all of parley.

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/scope"
)

func cmdRecord(args []string, w io.Writer) error {
	words, project := projectFlag(args)
	if len(words) != 1 {
		return errors.New("usage: parley record off|on|status [--project]")
	}

	dir, err := os.Getwd()
	if err != nil {
		return err
	}

	env := plugin.EnvFromProcess()
	switch word := words[0]; {
	case word == "status" && project:
		printProjectRecord(w, dir)
		return nil
	case word == "status":
		return printRecording(w, env, dir)
	case word != scope.On && word != scope.Off:
		return fmt.Errorf("parley record: %q is not off, on or status", word)
	case project:
		return recordProject(w, env, dir, word == scope.On)
	default:
		return recordSession(w, env, dir, word == scope.On)
	}
}

// printRecording is the answer for this session, and what decided it.
func printRecording(w io.Writer, env plugin.Env, dir string) error {
	r, err := plugin.RecordingIn(env, dir)
	if err != nil {
		return err
	}

	rule := scope.RecordRule(dir)
	switch {
	case r.Recording() && rule != "":
		fmt.Fprintf(w, "recording on: `parley record on` in this session. The project's rule %s says off\n", rule)
	case r.Recording():
		fmt.Fprintln(w, "recording on")
	case r.OffSinceMs <= 1:
		fmt.Fprintf(w, "recording off from the start of this session: %s\n", r.WhyOff())
	default:
		fmt.Fprintf(w, "recording off since %s: %s\n", time.UnixMilli(r.OffSinceMs).Format(time.RFC3339), r.WhyOff())
	}

	return nil
}

func printProjectRecord(w io.Writer, dir string) {
	if rule := scope.RecordRule(dir); rule != "" {
		fmt.Fprintf(w, "recording off for this project: %s\n", rule)
		return
	}

	fmt.Fprintln(w, "recording on for this project: no rule says off")
}

func recordSession(w io.Writer, env plugin.Env, dir string, on bool) error {
	before, err := plugin.RecordingIn(env, dir)
	if err != nil {
		return err
	}

	if _, err := plugin.SetRecording(env, on, time.Now()); err != nil {
		return err
	}

	switch {
	case before.Recording() == on:
		fmt.Fprintf(w, "recording was already %s for this session\n", map[bool]string{true: scope.On, false: scope.Off}[on])
	case on:
		fmt.Fprintln(w, "recording on for this session. What happened while it was off stays unrecorded.")
	default:
		fmt.Fprintln(w, "recording off for this session: nothing it does is recorded until `parley record on`. What was recorded before stays. The listener is unchanged (`parley disarm` stops it).")
	}

	return nil
}

// recordProject sets the project's rule, and puts it into this session at
// once. Another open session follows at its next hook.
func recordProject(w io.Writer, env plugin.Env, dir string, on bool) error {
	path, changed, err := scope.SetProjectRecord(dir, on)
	if err != nil {
		return err
	}

	if env.Session != "" {
		if err := plugin.FollowProjectRecording(env, dir); err != nil {
			return err
		}
	}

	root, still := filepath.Dir(path), scope.RecordRule(dir)
	switch {
	case on && still != "":
		return fmt.Errorf("%s still says off. Remove it, or change it", still)
	case !changed:
		fmt.Fprintf(w, "no change: recording was already %s for %s\n", map[bool]string{true: scope.On, false: scope.Off}[on], root)
	case on:
		fmt.Fprintf(w, "recording on for the sessions in %s. What happened while it was off stays unrecorded.\n", root)
	default:
		fmt.Fprintf(w, "recording off for every session in %s (%s). Channels, posts and the listener work as always. An open session follows at its next prompt or tool call. What was recorded before stays. One session can still say `parley record on`.\n", root, path)
	}

	return nil
}
