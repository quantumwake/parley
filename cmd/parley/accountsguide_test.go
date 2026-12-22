package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/parley/pkg/tui"
)

// action runs one action of the accounts guide with typed answers, as
// numbered lines, and answers all it said. Its envs print the token with
// world's fake (Self), never with the test binary.
func action(t *testing.T, world plugin.Env, id, typed string) (said string, err error) {
	t.Helper()
	old := envFor
	envFor = func(name string) plugin.Env {
		plugin.SetProfileFlag(name)
		env := plugin.EnvFromProcess()
		env.Self = world.Self
		return env
	}
	t.Cleanup(func() { envFor = old })

	var out bytes.Buffer
	p := &prompt{in: answers(typed).in, out: &out, path: []string{"This machine"}}
	said = captureStdout(t, func() { err = accountAction(context.Background(), id, p, &out) })
	return out.String() + said, err
}

// With the arrow keys, a question gets the header of where the person is, the
// label "A. B" as A with B under it, and the default chosen first. esc is a
// stop, and a picker that cannot draw gives the numbered lines.
func TestTheArrowKeysAskTheSameQuestion(t *testing.T) {
	var asked tui.Question
	var out bytes.Buffer
	p := &prompt{in: answers("2\n").in, out: &out, path: []string{"This machine", "sso"}}
	p.pick = func(q tui.Question) (int, error) { asked = q; return 2, nil }
	i, err := p.choose("Where is this agent used?\nA note.", []choice{
		{Label: "This project: /work/shop. It is used again next time"},
		{Label: "This terminal session only. The choice ends with the session", Default: true},
		{Label: "Elsewhere", Hint: "a hint of its own"},
		{Label: "statefs.ai", Closed: notYet},
	})
	if err != nil || i != 2 || out.Len() != 0 {
		t.Fatalf("%d %v, and it printed %q", i, err, out.String())
	}

	want := tui.Question{Header: "This machine › sso › where", Title: "Where is this agent used?", Note: "A note.", Default: 1, Choices: []tui.Choice{
		{Label: "This project: /work/shop", Hint: "It is used again next time"},
		{Label: "This terminal session only", Hint: "The choice ends with the session"},
		{Label: "Elsewhere", Hint: "a hint of its own"},
		{Label: "statefs.ai", Closed: notYet},
	}}
	if asked.Header != want.Header || asked.Title != want.Title || asked.Note != want.Note || asked.Default != want.Default || len(asked.Choices) != 4 {
		t.Fatalf("asked %+v", asked)
	}

	for j := range want.Choices {
		if asked.Choices[j] != want.Choices[j] {
			t.Errorf("choice %d is %+v, want %+v", j, asked.Choices[j], want.Choices[j])
		}
	}

	p.pick = func(tui.Question) (int, error) { return 0, tui.ErrBack }
	if _, err := p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No"}}); !errors.Is(err, errInterrupted) {
		t.Errorf("esc is %v", err)
	}

	p.pick = func(tui.Question) (int, error) { return 0, errors.New("no terminal") }
	if i, err := p.choose("Go ahead?", []choice{{Label: "Yes"}, {Label: "No"}}); err != nil || i != 1 || p.pick != nil ||
		!strings.Contains(out.String(), "1) Yes") {
		t.Errorf("without a picker: %d %v\n%s", i, err, out.String())
	}

	// Without a picker, the numbered lines are as they were: no hint, no header.
	out.Reset()
	if _, err := (&prompt{in: answers("\n").in, out: &out}).choose("Which statefs does parley use?", []choice{{Label: "statefs.io", Hint: "the public directory"}}); err != nil ||
		out.String() != "\nWhich statefs does parley use?\n  1) statefs.io (default)\nChoose 1-1: " {
		t.Errorf("the numbered lines: %v %q", err, out.String())
	}
}

// Make an agent asks only its name and where: not who acts.
func TestTheGuideMakesAnAgent(t *testing.T) {
	world, d, shop := inShop(t)
	d.keys = nil
	said, err := action(t, world, tui.ActAgentNew, "\n1\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "Enter for shop-agent", "Where is this agent used?", "make the agent shop-agent in acme")
	if strings.Contains(said, "Who acts in your agent sessions?") {
		t.Errorf("it asked who acts:\n%s", said)
	}

	if chosenIn(t, "any", shop) != "shop-agent" {
		t.Errorf("the project acts as %s", chosenIn(t, "any", shop))
	}
}

// Use a profile: every profile is listed; the profile itself acts, where the
// person says.
func TestTheGuideUsesAProfile(t *testing.T) {
	world, _, shop := inShop(t)
	said, err := action(t, world, tui.ActUse, "1\n1\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "Which profile?", "1) sso", "Where is your account used?", "use the profile sso in "+shop)
	if b, err := os.ReadFile(filepath.Join(shop, profile.ProjectFile)); err != nil || strings.TrimSpace(string(b)) != "sso" {
		t.Errorf("the project file: %q %v", b, err)
	}
}

// Who your agents act as: one question with the four ways, then the step of
// the way chosen, which does not ask who again.
func TestTheGuideAsksWhoOnce(t *testing.T) {
	world, d, shop := inShop(t)
	d.keys = nil
	said, err := action(t, world, tui.ActWho, "1\n\n1\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "Who acts in your agent sessions?", "1) A new agent", "2) An agent that you have", "3) Your own account", "4) An agent from an enrollment link",
		"Enter for shop-agent", "Where is this agent used?", "make the agent shop-agent in acme")
	if strings.Count(said, "Who acts in your agent sessions?") != 1 {
		t.Errorf("it asked who acts twice:\n%s", said)
	}

	if chosenIn(t, "any", shop) != "shop-agent" {
		t.Errorf("the project acts as %s", chosenIn(t, "any", shop))
	}

	world, _, shop = inShop(t)
	said, err = action(t, world, tui.ActWho, "3\n1\n1\n\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "Which profile?", "use the profile sso in "+shop)
}

// With no profile, who acts sends the person to the first step.
func TestWhoActsNeedsAProfile(t *testing.T) {
	isolatedProfiles(t)
	said, err := action(t, plugin.Env{Self: "/usr/bin/false"}, tui.ActWho, "")
	if err != nil || !strings.Contains(said, "Choose Set up parley here first") {
		t.Errorf("%v\n%s", err, said)
	}
}

// The roster: a name is added for a key of this machine, then taken away.
func TestTheGuideChangesTheRoster(t *testing.T) {
	world, _, _ := inShop(t)
	said, err := action(t, world, tui.ActRoster, "1\nreviewer\n1\n")
	if err != nil {
		t.Fatalf("%v\n%s", err, said)
	}

	has(t, said, "What changes in the roster?", "Remove a name (the roster has no names yet)", "Who does reviewer act as?", "reviewer acts as sso")
	if r, _, _ := plugin.LoadRoster(); len(r.Participants["reviewer"].Identities) != 1 {
		t.Fatalf("the roster: %+v", r)
	}

	said, err = action(t, world, tui.ActRoster, "2\n1\n")
	if r, _, _ := plugin.LoadRoster(); err != nil || len(r.Participants) != 0 {
		t.Fatalf("%v %+v\n%s", err, r, said)
	}
}

// An action that the guide does not have, and Quit of the text hub.
func TestTheGuideKnowsItsActions(t *testing.T) {
	if _, err := action(t, plugin.Env{Self: "/usr/bin/false"}, "nope", ""); err == nil {
		t.Error("an unknown action ran")
	}

	for _, id := range []string{tui.ActSetup, tui.ActSignIn, tui.ActWho, tui.ActUse, tui.ActAgentNew, tui.ActAgentHave, tui.ActLink, tui.ActRoster, tui.ActSignOut} {
		if !strings.Contains(strings.Join(actionIDs(), " "), id) {
			t.Errorf("%s is not an action", id)
		}
	}

	isolatedProfiles(t)
	var out bytes.Buffer
	said := captureStdout(t, func() {
		if err := textHub(context.Background(), &prompt{in: answers("4\n").in, out: &out}, &out); err != nil {
			t.Error(err)
		}
	})
	has(t, out.String()+said, "This machine", "What do you want to do?", "1) Set up parley here", "2) Who your agents act as", "3) Sign out", "4) Quit")
	if strings.Contains(out.String()+said, "Roster") || strings.Contains(out.String()+said, "5)") {
		t.Errorf("the menu is longer than four lines:\n%s", out.String()+said)
	}
}
