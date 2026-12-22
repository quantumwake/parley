package main

// participant.go — `parley participant [name]`.
//
// The identity says which machine; the handle says which seat on it is
// talking. Without one, every session on a laptop shows the same name on
// the board.

import (
	"fmt"

	"github.com/quantumwake/parley/pkg/plugin"
)

func cmdParticipant(args []string) error {
	env := actingEnv()
	if len(args) == 0 {
		current := plugin.Participant(env)
		if current == "" {
			fmt.Println("no name in this session, so it cannot post from an agent session.")
			fmt.Println("  parley participant <name>    choose one (e.g. reviewer, builder)")
			return nil
		}

		fmt.Printf("%s\n", current)
		return nil
	}

	switch args[0] {
	case "-h", "-help", "--help", "help":
		fmt.Println("parley participant           the handle this session speaks under")
		fmt.Println("parley participant <name>    choose one: 1-32 letters, digits, '.', '_' or '-', starting with a letter or digit")
		return nil
	}

	if len(args) > 1 {
		return fmt.Errorf("parley participant <name>: one handle")
	}

	chosen, err := plugin.ChooseParticipant(env, args[0])
	if err != nil {
		return err
	}

	if chosen.Now != "" {
		fmt.Printf("this session now acts as %s, as the roster gives for %s.\n", chosen.Now, args[0])
	}

	updated := chosen.Updated
	fmt.Printf("speaking as %s; %d conversation(s) already followed updated, later joins inherit it.\n", args[0], updated)
	if updated > 0 {
		fmt.Println("the chip updates on the next presence ping (a hook, or the next `parley wait`).")
	}

	return nil
}
