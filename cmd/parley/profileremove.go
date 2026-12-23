package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
)

// profileRemove is `parley profile remove <name>`: it puts the profile aside
// (profile.Remove) after the person types its name. With --yes, or from the
// TUI, which has asked already, it does not ask. With no terminal and no
// --yes it refuses.
func profileRemove(args []string, p *prompt, out io.Writer) error {
	name, rest := leadingArg(args)
	fs := flag.NewFlagSet("profile remove", flag.ContinueOnError)
	yes := fs.Bool("yes", false, "do not ask")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	if name == "" || fs.NArg() > 0 {
		return errors.New("profile remove needs one name (parley profile list)")
	}

	if name == plugin.CurrentProfile().Name {
		return fmt.Errorf("parley uses %s here (chosen by %s). Choose another profile first: parley profile use <name>", name, plugin.CurrentProfile().ChosenBy())
	}

	if used := profile.UsedBy(name, ownSession(), mustGetwd()); used != "" {
		if err := notForAgent("profile " + name + ", which " + used + " uses,"); err != nil {
			return err
		}
	}

	if !*yes {
		if p == nil {
			return errors.New("profile remove asks first, so it needs a terminal. To go ahead without one, add --yes")
		}

		if _, err := p.ask("Type "+name+" to put this profile aside: ", func(s string) error {
			if s != name {
				return errors.New("that is not the name")
			}

			return nil
		}); err != nil {
			return errors.New("nothing changed")
		}
	}

	to, err := profile.Remove(name, time.Now())
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "profile %s is put aside: %s\n", name, to)
	fmt.Fprintln(out, strings.TrimSpace(`
A project or a session that was set to use it now refuses to act, until you choose another profile there.
Its keys and its sign-in are still in that folder. Delete the folder when you are sure.
To end its access as well, remove its credential in the statefs console.`))
	return nil
}
