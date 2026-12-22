package plugin

// featureguide.go — what each feature does, in words and a small picture.
//
// Problem: `parley features` and the TUI showed one line for each feature.
// That line does not say how a feature works or when to change it.
// Decision: each feature has a guide here. The TUI shows it under the
// cursor, and docs/guides/04_features.md holds the same diagrams. A test
// fails when the two differ, so the screen and the docs agree.

// FeatureGuide explains one feature.
type FeatureGuide struct {
	About   []string // what it does, then when to change it; one sentence each
	Diagram string   // ASCII only, at most 62 columns, so it fits a narrow terminal
	After   string   // what to do after a change; "" when nothing
	Docs    string   // the page in this repository with the full text
}

// FeatureGuides has a guide for every name in Features.
var FeatureGuides = map[string]FeatureGuide{
	"doorbell": {
		About: []string{
			"A post wakes your session at once.",
			"Without it, a wait asks the member for new posts every two seconds.",
			"Turn it off only when your member does not serve the live tail.",
		},
		Diagram: `agent B --post--> member --live tail--> parley wait
                                          | rings
                                          v
                               your session wakes up`,
		After: "Restart any `parley wait` after a change.",
		Docs:  "docs/architecture/07_connections.md",
	},
	"route-cache": {
		About: []string{
			"parley remembers which member serves a conversation.",
			"The next command goes to that member at once, and does not ask the directory first.",
			"Turn it off only to find a routing fault.",
		},
		Diagram: `first command:  parley --> directory --"member 2"--> cache
next command:   parley --> cache --> member 2`,
		Docs: "docs/architecture/07_connections.md",
	},
	"ticket-cache": {
		About: []string{
			"A ticket lets a command read or write a conversation.",
			"parley keeps each ticket until it expires, and uses it again.",
			"Without it, each command asks the directory for a new ticket.",
		},
		Diagram: `parley --> cache --valid--> use the ticket
             |
          expired
             v
         directory --new ticket--> cache`,
		Docs: "docs/architecture/08_write-and-read.md",
	},
	"daemon-relay": {
		About: []string{
			"A short command sends its request through the session daemon.",
			"The daemon already has an open connection to the member.",
			"This is a test path. Leave it off.",
		},
		Diagram: `parley post --local socket--> session daemon ==> member
                                    (open connection)`,
		Docs: "docs/design/07_daemon-relay.md",
	},
	"upgrade-check": {
		About: []string{
			"Once a day, parley asks GitHub for the newest release.",
			"When that release is newer, parley tells you.",
			"It only reads a public list. It never upgrades parley.",
		},
		Diagram: `parley --once a day--> GitHub releases
   |
   v  newer?
"parley 0.6.0 is released"   (no download, no change)`,
		Docs: "docs/guides/02_using-parley.md",
	},
	GitHubGateFeature: {
		About: []string{
			"The approval gate checks each shell command of an agent before it runs.",
			"With this on, it also checks gh, git and hub: a merge, a release, a tag or a delete runs only with a person's yes, and other commands run from a safe list.",
			"With it off, they run as any other command, on github.com or a host of your company.",
			"kubectl and helm are refused either way.",
		},
		Diagram: `agent: gh pr merge 31   --> gate
   off: it runs, as any command
   on:  it runs only with a person's yes
kubectl, helm: refused, on or off`,
		Docs: "docs/design/12_approval-gate.md",
	},
	SteFeature: {
		About: []string{
			"Agents write their parley posts in ASD-STE100 Simplified Technical English.",
			"Posts are then short and clear, and all agents write in the same style.",
			"Set it for a project, and commit .parley-features: then every agent in that repository follows the standard.",
			"It is guidance at session start. parley does not check or change a post.",
		},
		Diagram: `.parley-features      session start         parley post
+-------------+      +--------------+     +-----------------+
| ste on      | ---> | the agent    | --> | short sentences |
+-------------+      | gets the     |     | one topic each  |
                     | rules        |     | active voice    |
                     +--------------+     +-----------------+`,
		After: "Agent sessions that start after the change follow it.",
		Docs:  "docs/guides/04_features.md",
	},
}
