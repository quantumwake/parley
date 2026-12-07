package main

// delegate.go is the explicit allow for an agent session that writes as
// an identity that is not its own (pkg/plugin/actas.go, design 11):
//
//   - --as-person and --cross-tenant: global switches, taken out of the
//     arguments like --profile, for this one command;
//   - `parley delegate allow|list|revoke`: a person's recorded allow for
//     one session, made in their own terminal.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/quantumwake/parley/pkg/plugin"
)

// takeSwitch removes --name and -name from args, wherever they sit before
// a "--", and answers whether one was there. A "--name" that is another
// flag's value (`post c --text --as-person`) is left alone.
func takeSwitch(args []string, name string) (rest []string, found bool) {
	for i, a := range args {
		if a == "--" {
			return append(rest, args[i:]...), found
		}

		isFlag := a == "--"+name || a == "-"+name
		if !isFlag || (i > 0 && takesValue(args[i-1]) && len(rest) > 0 && rest[len(rest)-1] == args[i-1]) {
			rest = append(rest, a)
			continue
		}

		found = true
	}

	return rest, found
}

// takeActAs takes the two allow switches out of args and records them.
func takeActAs(args []string) []string {
	rest, asPerson := takeSwitch(args, "as-person")
	rest, crossTenant := takeSwitch(rest, "cross-tenant")
	plugin.SetActAs(plugin.ActAs{AsPerson: asPerson, CrossTenant: crossTenant})
	return rest
}

func cmdDelegate(args []string, profileName string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New("delegate needs a subcommand: allow | list | revoke")
	}

	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("delegate "+sub, flag.ContinueOnError)
	session := fs.String("session", "", "the agent session's id (the refusal names it)")
	identity := fs.String("identity", "", "allow: only this identity of the profile")
	channels := fs.String("channels", "", "allow: only these channels, comma-separated")
	kinds := fs.String("kinds", "", "allow: only these post kinds (status,comment), or join, leave, create, grant, delete, describe")
	dur := fs.Duration("for", plugin.DelegationDefault, "allow: how long it holds (at most 168h)")
	all := fs.Bool("all", false, "revoke: every delegation")
	var positional []string
	for len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		positional, rest = append(positional, rest[0]), rest[1:]
	}

	if err := fs.Parse(rest); err != nil {
		return err
	}

	positional = append(positional, fs.Args()...)
	switch sub {
	case "allow":
		d, err := plugin.AllowDelegation(plugin.DelegationRequest{
			Session: *session, Profile: profileName, Identity: *identity,
			Channels: splitList(*channels), Kinds: splitList(*kinds), For: *dur,
		})
		if err != nil {
			return err
		}

		fmt.Fprintf(w, "allowed: %s\nrevoke it with: parley delegate revoke %s\n", d, d.ID)
		return nil
	case "list":
		list := plugin.Delegations(*session)
		if len(list) == 0 {
			fmt.Fprintln(w, "no active delegations")
			return nil
		}

		for _, d := range list {
			fmt.Fprintln(w, d)
		}

		return nil
	case "revoke":
		id := ""
		if len(positional) > 0 {
			id = positional[0]
		}

		n, err := plugin.RevokeDelegations(id, *session, *all)
		if err != nil {
			return err
		}

		fmt.Fprintf(w, "revoked %d delegation(s)\n", n)
		return nil
	}

	return fmt.Errorf("unknown delegate subcommand %q: allow | list | revoke", sub)
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}

	return strings.Split(s, ",")
}

// writeSessionDelegations is whoami's line for the session's active delegations.
func writeSessionDelegations(w io.Writer, session string) {
	list := plugin.Delegations(session)
	if len(list) == 0 {
		fmt.Fprintln(w, "delegations: none for this session")
		return
	}

	for _, d := range list {
		fmt.Fprintf(w, "delegation: %s\n", d)
	}
}
