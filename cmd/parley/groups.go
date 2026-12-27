package main

// groups.go — the command groups of 0.10.0, and the old names.
//
// Problem: parley had about forty top-level commands. The same word did two
// jobs (`setup` signs you in, `setup auto` adds parley to the agent CLIs),
// the same question had six answers (whoami, status, auth status, profile
// show, identity list, agent list), and on and off switches were in five
// places (scope, record, enable, features, config --gate).
//
// Decision: a person meets a few groups:
//
//	parley login       a guide: sign in, and choose who the agents act as
//	parley accounts    the tree of this machine; and use, agent, identity,
//	                   org, roster, name, logout under it
//	parley install     add parley to the agent CLIs (was setup auto)
//	parley settings    parley on or off, recording, features, gates
//
// The words under a group are turned into the old commands here, before
// dispatch, so their help, flags and tests stay one. Every old command keeps
// working under its old name.

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// accountsWords are the words under `parley accounts`, and the commands
// they are.
var accountsAlias = map[string][]string{
	"login":    {"login"},
	"logout":   {"logout"},
	"use":      {"profile", "use"},
	"profiles": {"profile", "list"},
	"profile":  {"profile"},
	"identity": {"identity"},
	"agent":    {"agent"},
	"org":      {"org"},
	"roster":   {"roster"},
	"name":     {"participant"},
	"enroll":   {"enroll"},
	"whoami":   {"whoami"},
}

func accountsWords() []string {
	return []string{"list", "guide", "login", "logout", "use", "profiles", "profile", "identity", "agent", "org", "roster", "name", "enroll", "whoami"}
}

// settingsAlias are the words under `parley settings`.
var settingsAlias = map[string][]string{
	"parley":    {"scope"},
	"record":    {"record"},
	"features":  {"features"},
	"feature":   {"features"},
	"enable":    {"enable"},
	"disable":   {"disable"},
	"gates":     {"gates"},
	"directory": {"config"},
	"config":    {"config"},
}

func settingsWords() []string {
	return []string{"parley on|off|clear", "record on|off|status", "features", "enable <feature>", "disable <feature>", "gates", "directory"}
}

// groupArgs turns the words of a group into the old command. args are the
// words after "parley".
func groupArgs(args []string) []string {
	if len(args) == 0 {
		return args
	}

	switch args[0] {
	case "install":
		// parley install [host] is parley setup auto|host.
		if len(args) > 1 && !isFlag(args[1]) {
			return append([]string{"setup"}, args[1:]...)
		}

		return append([]string{"setup", "auto"}, args[1:]...)
	case "accounts", "account":
		if len(args) > 1 {
			if words, ok := accountsAlias[args[1]]; ok {
				return append(slices.Clone(words), args[2:]...)
			}
		}

		return append([]string{"accounts"}, args[1:]...)
	case "settings", "setting":
		if len(args) > 1 {
			// The gates of a directory service had this word first.
			if args[1] == "gates" && len(args) > 2 && isFlag(args[2]) {
				return append([]string{"config"}, args[2:]...)
			}

			if words, ok := settingsAlias[args[1]]; ok {
				return append(slices.Clone(words), args[2:]...)
			}
		}

		return append([]string{"settings"}, args[1:]...)
	}

	return args
}

func isFlag(s string) bool { return len(s) > 0 && s[0] == '-' }

// cmdSettings shows every switch in one place: where parley is on, whether
// this session or project is recorded, the features, and the gates. The
// words under it change them (settingsAlias).
func cmdSettings(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("parley settings: no command %q (%s)", args[0], strings.Join(settingsWords(), ", "))
	}

	p := newPrinter(os.Stdout)
	steps := []struct {
		title, change string
		run           func() error
	}{
		{"Where parley is on", "parley settings parley on|off [--project|--session]", func() error { return cmdScope(nil, os.Stdout) }},
		{"Recording", "parley settings record on|off [--project]", func() error { return cmdRecord([]string{"status"}, os.Stdout) }},
		{"Features", "parley settings enable|disable <feature> [--project]", func() error { return cmdFeatures(nil) }},
		{"Gates", "parley gates on|off <gate>", func() error { return cmdGates(nil, os.Stdout) }},
		{"Directory", "parley settings directory --gate ...", func() error { return cmdConfig(nil) }},
	}

	for i, s := range steps {
		if i > 0 {
			fmt.Println()
		}

		p.Heading(s.title + "  " + p.Faint(s.change))
		if err := s.run(); err != nil {
			fmt.Println("  " + p.Bad(err.Error()))
		}
	}

	return nil
}
