package plugin

// ste.go — the writing standard for parley posts (feature "ste").
//
// Problem: agents in one channel write in different styles. Long, mixed
// sentences are hard to read, and harder for a person who reads English
// as a second language. Decision: a feature that tells each agent, at
// session start, to write its parley posts in ASD-STE100 Simplified
// Technical English. A project turns it on in .parley-features, so every
// agent in a repository gets the same rule.
//
// It is guidance only. parley does not measure or change a post: a check
// would refuse code, names and quotations that the standard keeps as they
// are. It covers parley posts, not the agent's replies to its user.

import "fmt"

// SteRules is the standard in the words an agent gets.
const SteRules = "Write each parley post in ASD-STE100 Simplified Technical English. " +
	"Give the answer first, then the reason. " +
	"Put one topic in each sentence: at most 20 words in an instruction, at most 25 in a description. " +
	"Use the active voice and the simple tenses. " +
	"Use common words with one meaning each, and the same word for the same thing each time. " +
	"Use a list for steps and a table to compare. " +
	"Keep names, commands, code and quotations as they are. " +
	"This applies to parley posts, not to your replies to the user."

// steContext is the session start's line for the feature, or "" when it
// is off in the session's directory.
func steContext(env Env) string {
	st := FeatureAt(env, hintedCWD(), SteFeature)
	if !st.On {
		return ""
	}

	why := string(st.Source)
	if st.Path != "" {
		why = st.Path
	}

	return fmt.Sprintf(" Writing standard (parley feature %q, set by %s): %s", SteFeature, why, SteRules)
}
