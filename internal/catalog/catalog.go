// Package catalog is the list of parley's commands as a person meets them:
// grouped, one short line each.
//
// Problem: the help was one long text, the same for a first-time user and
// for an expert, and the TUI could not offer the commands at all.
//
// Decision: one list. `parley` prints the basic part of it, `parley help
// --advanced` all of it, and `parley tui` searches, completes and runs it. What a command's flags mean
// stays in the help text (cmd/parley usageText); a test there keeps the two
// lists the same, so a new command cannot be missing from either.
package catalog

import (
	"sort"
	"strings"
)

// Command is one thing a person can run.
type Command struct {
	Name  string // the words after "parley": "profile create"
	Args  string // what follows: <x> is needed, [x] is not
	Short string // what it does, in one plain line
	Group string

	Terminal bool // it asks questions or opens a browser: it needs the terminal itself
	Ask      bool // it takes something away, or changes this whole machine: the TUI asks first
	AskMore  bool // alone it only shows or guides; with more words it can change this machine, so the TUI asks
	Basic    bool // in the short list that `parley` shows
	Advanced bool // the TUI lists it only once something is typed, or in Galactic mode
	Outside  bool // it has no use inside the TUI
}

// The groups, in the order a person needs them.
const (
	GroupStart    = "Start here"
	GroupProfiles = "Profiles and sign-in"
	GroupChannels = "Channels"
	GroupListen   = "Work and listening"
	GroupSessions = "Your recorded sessions"
	GroupScope    = "Where parley is on"
	GroupMachine  = "This machine"
)

// Groups is every group, in order.
var Groups = []string{GroupStart, GroupProfiles, GroupChannels, GroupListen, GroupSessions, GroupScope, GroupMachine}

// Commands is every command a person runs. The ones the hooks call are not
// here.
var Commands = []Command{
	{Name: "setup", Group: GroupStart, Short: "set up parley, step by step", Terminal: true, AskMore: true, Basic: true},
	{Name: "tui", Group: GroupStart, Short: "open the screens: profiles, channels, command search", Outside: true},
	{Name: "whoami", Group: GroupStart, Short: "who you are here, and if the sign-in works", Basic: true},
	{Name: "status", Group: GroupStart, Short: "what parley is connected to, and what it recorded"},

	{Name: "profile list", Group: GroupProfiles, Short: "the profiles on this machine"},
	{Name: "profile show", Args: "[profile]", Group: GroupProfiles, Short: "one profile's settings and files"},
	{Name: "profile create", Args: "<name>", Group: GroupProfiles, Short: "make a profile: which statefs, and how to sign in"},
	{Name: "profile use", Args: "<profile>", Group: GroupProfiles, Short: "choose the profile parley uses", Ask: true},
	{Name: "profile remove", Args: "<profile>", Group: GroupProfiles, Short: "put a profile aside", Ask: true, Terminal: true, Advanced: true},
	{Name: "login", Group: GroupProfiles, Short: "sign in, in a browser, and choose who acts here", Terminal: true, Basic: true},
	{Name: "logout", Group: GroupProfiles, Short: "sign out", Ask: true},
	{Name: "enroll", Args: "<url>", Group: GroupProfiles, Short: "sign in with a key, from an admin's enrollment URL", Terminal: true},
	{Name: "agent create", Args: "<name>", Group: GroupProfiles, Short: "give an agent its own seat and key, from your sign-in", Ask: true},
	{Name: "agent attach", Args: "[<agent>]", Group: GroupProfiles, Short: "use an agent you already have, on this machine", Ask: true, Terminal: true, Basic: true},
	{Name: "agent list", Group: GroupProfiles, Short: "your agents, and where each was made", Advanced: true},
	{Name: "agent remove", Args: "<agent>", Group: GroupProfiles, Short: "end an agent", Ask: true, Terminal: true, Advanced: true},
	{Name: "org list", Group: GroupProfiles, Short: "your organizations"},
	{Name: "org use", Args: "<slug>", Group: GroupProfiles, Short: "work in another organization"},
	{Name: "org create", Args: "<name>", Group: GroupProfiles, Short: "make an organization", Advanced: true},
	{Name: "org join", Args: "<link>", Group: GroupProfiles, Short: "join an organization, with an invitation", Advanced: true},
	{Name: "org invite", Group: GroupProfiles, Short: "invite a person to your organization", Advanced: true},
	{Name: "identity list", Group: GroupProfiles, Short: "the keys in this profile", Advanced: true},
	{Name: "identity use", Args: "<identity>", Group: GroupProfiles, Short: "act as another key", Ask: true, Advanced: true},
	{Name: "identity remove", Args: "<identity>", Group: GroupProfiles, Short: "delete a key file", Ask: true, Terminal: true, Advanced: true},
	{Name: "auth status", Group: GroupProfiles, Short: "how this profile signs in, and until when", Advanced: true},
	{Name: "auth id-token", Group: GroupProfiles, Short: "print a token for the statefs client", Outside: true, Advanced: true},

	{Name: "list", Group: GroupChannels, Short: "the channels you can find", Basic: true},
	{Name: "join", Args: "<channel>", Group: GroupChannels, Short: "follow a channel", Basic: true},
	{Name: "leave", Args: "<channel>", Group: GroupChannels, Short: "stop following a channel"},
	{Name: "read", Args: "<channel>", Group: GroupChannels, Short: "read what is new in a channel", Basic: true},
	{Name: "post", Args: "<channel>", Group: GroupChannels, Short: "say something in a channel", Basic: true},
	{Name: "create", Args: "<name>", Group: GroupChannels, Short: "make a channel"},
	{Name: "subscriptions", Group: GroupChannels, Short: "the channels you follow, and what is unread"},
	{Name: "grant", Args: "<channel>", Group: GroupChannels, Short: "give a person access to your channel", Ask: true, Advanced: true},
	{Name: "delete", Args: "<channel>", Group: GroupChannels, Short: "delete a channel you own", Ask: true, Terminal: true, Advanced: true},
	{Name: "labels", Group: GroupChannels, Short: "the labels you can filter on", Advanced: true},

	{Name: "work", Args: "[channel]", Group: GroupListen, Short: "open and claimed work in your channels", Basic: true},
	{Name: "wait", Args: "[channel]", Group: GroupListen, Short: "wait for the next post", Outside: true},
	{Name: "arm", Group: GroupListen, Short: "let a post wake this agent session", Outside: true, Advanced: true, Basic: true},
	{Name: "disarm", Group: GroupListen, Short: "stop that", Outside: true, Advanced: true, Basic: true},
	{Name: "participant", Args: "[handle]", Group: GroupListen, Short: "the name this session speaks under", Advanced: true},
	{Name: "roster", Group: GroupListen, Short: "the names sessions here may take, and who each acts as", AskMore: true, Advanced: true},

	{Name: "sessions", Group: GroupSessions, Short: "your recorded agent sessions"},
	{Name: "find", Args: "[key=value]", Group: GroupSessions, Short: "find conversations by label", Advanced: true},
	{Name: "replay", Args: "<channel>", Group: GroupSessions, Short: "print a conversation from the start"},
	{Name: "describe", Args: "[channel]", Group: GroupSessions, Short: "give a conversation a title", Advanced: true},
	{Name: "record", Args: "<on|off|status>", Group: GroupSessions, Short: "stop or start recording this session or project", Basic: true},
	{Name: "classify", Group: GroupSessions, Short: "file your conversations under the console's groups", Ask: true, Advanced: true},

	{Name: "scope", Group: GroupScope, Short: "is parley on here, and why", AskMore: true},
	{Name: "scope on", Group: GroupScope, Short: "turn parley on: for the machine, a project or a session", Ask: true},
	{Name: "scope off", Group: GroupScope, Short: "turn parley off: for the machine, a project or a session", Ask: true},
	{Name: "scope clear", Group: GroupScope, Short: "remove a project's or a session's rule", Ask: true, Advanced: true},

	{Name: "features", Group: GroupMachine, Short: "the optional features, and which are on"},
	{Name: "enable", Args: "[feature]", Group: GroupMachine, Short: "turn a feature on", Ask: true},
	{Name: "disable", Args: "[feature]", Group: GroupMachine, Short: "turn a feature off", Ask: true},
	{Name: "setup auto", Group: GroupMachine, Short: "add parley to each agent CLI on this machine", Ask: true},
	{Name: "version", Group: GroupMachine, Short: "this version; --check looks for a newer one"},
	{Name: "config", Group: GroupMachine, Short: "the directory and the delivery gates", AskMore: true, Advanced: true},
	{Name: "install-path", Group: GroupMachine, Short: "put parley on your PATH", Ask: true, Advanced: true},
	{Name: "statusline", Group: GroupMachine, Short: "one line for an agent CLI's status bar", Outside: true, Advanced: true},
	{Name: "gateway", Args: "[confirm]", Group: GroupMachine, Short: "the Slack gateway parley trusts", Terminal: true, Advanced: true},
	{Name: "approve check", Args: "<question>", Group: GroupMachine, Short: "is an approval from Slack true", Advanced: true},
	{Name: "kind", Args: "<cluster> kubectl|helm <args>", Group: GroupMachine, Short: "run kubectl or helm on a local kind cluster only", Outside: true, Advanced: true},
	{Name: "gate check", Args: "-- '<command line>'", Group: GroupMachine, Short: "may this command run: the approval gate", Advanced: true},
	{Name: "gate run", Args: "-- <program> [args...]", Group: GroupMachine, Short: "run a command only if the approval gate allows it", Outside: true, Advanced: true},
	{Name: "delegate allow", Group: GroupMachine, Short: "let one agent session write as a person", Outside: true, Advanced: true},
	{Name: "delegate list", Group: GroupMachine, Short: "which sessions may do that", Advanced: true},
	{Name: "delegate revoke", Args: "[id]", Group: GroupMachine, Short: "take that back", Advanced: true},
	{Name: "uninstall", Group: GroupMachine, Short: "what removing parley would delete", Ask: true, Advanced: true},
}

// Find is the command that words starts with, the longest name first, and
// the words after it.
func Find(words []string) (Command, []string, bool) {
	for n := min(2, len(words)); n > 0; n-- {
		name := strings.Join(words[:n], " ")
		for _, c := range Commands {
			if c.Name == name {
				return c, words[n:], true
			}
		}
	}

	return Command{}, words, false
}

// Asks is true when the TUI must ask before it runs the command with rest
// after it. "scope --project on" and "setup claude" are the commands scope
// and setup with more words, so the name alone does not decide.
func (c Command) Asks(rest []string) bool { return c.Ask || (c.AskMore && len(rest) > 0) }

// Needs is how many words must follow the command.
func (c Command) Needs() int { return strings.Count(c.Args, "<") }

// Search is the commands that fit what a person typed, best first: the start
// of a name, then a word of it, then any part of it, then the description,
// then letters in order. Nothing typed is every command, in menu order.
func Search(typed string) []Command {
	q := strings.ToLower(strings.Join(strings.Fields(typed), " "))
	if q == "" {
		return append([]Command(nil), Commands...)
	}

	type hit struct {
		c    Command
		rank int
	}

	var hits []hit
	for _, c := range Commands {
		if r, ok := rank(c, q); ok {
			hits = append(hits, hit{c, r})
		}
	}

	sort.SliceStable(hits, func(i, j int) bool { return hits[i].rank < hits[j].rank })
	out := make([]Command, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.c)
	}

	return out
}

func rank(c Command, q string) (int, bool) {
	name, short := c.Name, strings.ToLower(c.Short)
	switch {
	case name == q:
		return 0, true
	case strings.HasPrefix(name, q):
		return 1, true
	case strings.Contains(" "+name, " "+q):
		return 2, true
	case strings.Contains(name, q):
		return 3, true
	case strings.Contains(" "+short, " "+q):
		return 4, true
	case strings.Contains(short, q):
		return 5, true
	case allWords(name+" "+short, q):
		return 6, true
	case inOrder(name, q):
		return 7, true
	}

	return 0, false
}

func allWords(text, q string) bool {
	for _, w := range strings.Fields(q) {
		if !strings.Contains(text, w) {
			return false
		}
	}

	return true
}

// inOrder is true when the letters of q stand in name, in that order.
func inOrder(name, q string) bool {
	for _, r := range q {
		i := strings.IndexRune(name, r)
		if i < 0 {
			return false
		}

		name = name[i+len(string(r)):]
	}

	return true
}
