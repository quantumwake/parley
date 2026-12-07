package plugin

// features.go — the switches for paths that are new, optional, and can be
// mixed with each other.
//
// Problem: optional paths need to be tried one at a time without changing
// the default. Decision: each is a named feature that `parley enable` and
// `parley disable` switch.
//
// So: every new path started OFF, and each one is independent — turning
// the doorbell on says nothing about the route cache. A feature nobody has
// heard of behaves as if it were not there.
//
// Since 2026-10-13 the doorbell, the route cache and the ticket cache are
// ON unless a machine turns them off: they had run on the maintainers'
// machines since v0.3.5x. A feature
// still carries its own default, and a new one still starts off.
//
// The one exception is upgrade-check (update.go), ON from the start: the
// point is that machines hear about a new
// release, and a check that starts off reaches nobody. It only reads a
// public release list and prints; it never changes the machine.
//
// Four places can say, in order, so an operator can override a machine and
// a test can override everything:
//
//	PARLEY_FEATURES=doorbell,route-cache        the environment wins
//	~/.statefs-ai/config.json "features"         what `parley enable` writes
//	~/.statefs-ai/config.json "features_off"     what `parley disable` writes
//	(nothing)                                    the feature's Default

import (
	"os"
	"slices"
	"strings"
)

// Feature is one switchable path. A new one is added here and nowhere
// else, so `parley features` can list them with what they do.
type Feature struct {
	Name    string
	What    string
	Default bool // on for a machine that has said nothing
}

// Features is every switch parley knows, in the order `parley features`
// prints them.
// A feature is listed only once something READS it: a switch that
// consults nothing makes `parley enable` report success and change
// nothing, which is worse than not offering it.
var Features = []Feature{
	{"doorbell", "wake on a post instead of polling every two seconds (needs a member that serves the live tail)", true},
	{"route-cache", "remember which member serves a conversation, so a command does not ask the directory first", true},
	{"ticket-cache", "reuse a grant ticket until it expires, instead of minting one per command", true},
	{"daemon-relay", "a short command reuses the session daemon's open connection to the member, through a local socket (leave off)", false},
	{"upgrade-check", "once a day, ask GitHub whether a newer parley is released and say so (never upgrades by itself)", true},
}

// KnownFeature reports whether name is a feature parley has, so `enable`
// can refuse a typo rather than write it into the config and do nothing.
func KnownFeature(name string) bool {
	return slices.ContainsFunc(Features, func(f Feature) bool { return f.Name == name })
}

// UnknownFeatures answers the names in a PARLEY_FEATURES value that
// parley does not have, so a caller can say so: the variable is the whole
// answer, which makes a typo in it a silent switch-off of everything.
func UnknownFeatures(raw string) []string {
	var out []string
	for _, name := range splitFeatures(raw) {
		if !KnownFeature(name) {
			out = append(out, name)
		}
	}

	return out
}

// Enabled reports whether a feature is on for this process.
//
// PARLEY_FEATURES, when set, is the WHOLE answer: it names every feature
// that is on, so a test or an operator can turn one on without touching
// the config, and can turn everything off with an empty value.
func Enabled(env Env, name string) bool {
	if raw, ok := os.LookupEnv("PARLEY_FEATURES"); ok {
		return slices.Contains(splitFeatures(raw), name)
	}

	return featureOn(name, env.Features, env.FeaturesOff)
}

// featureOn is the config's answer: turned on, turned off, or the
// feature's own default when this machine has said nothing.
func featureOn(name string, on, off []string) bool {
	switch {
	case slices.Contains(on, name):
		return true
	case slices.Contains(off, name):
		return false
	}

	return DefaultOn(name)
}

// DefaultOn reports a feature's default, false for a name parley does
// not have.
func DefaultOn(name string) bool {
	i := slices.IndexFunc(Features, func(f Feature) bool { return f.Name == name })
	return i >= 0 && Features[i].Default
}

// splitFeatures parses a comma or space separated list, ignoring case and
// blanks, so "doorbell, route-cache" and "DOORBELL route-cache" both work.
func splitFeatures(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.ToLower(strings.TrimSpace(f)); f != "" {
			out = append(out, f)
		}
	}

	return out
}

// SetFeature turns one feature on or off in the config and saves it. It
// answers whether anything changed, so `parley enable` can say "already on"
// rather than pretending it did something.
func SetFeature(name string, on bool) (changed bool, err error) {
	// Not LoadConfig: that answers an empty config for a file it could not
	// parse, and saving over one would throw away the directory and the
	// identity while reporting success.
	c, err := ReadConfig()
	if err != nil {
		return false, err
	}

	if featureOn(name, c.Features, c.FeaturesOff) == on {
		return false, nil
	}

	// One list or the other, never both. A switch away from the default is
	// written down by name, so a later change of default does not undo
	// what this machine asked for.
	drop := func(list []string) []string {
		return slices.DeleteFunc(list, func(f string) bool { return f == name })
	}
	c.Features, c.FeaturesOff = drop(c.Features), drop(c.FeaturesOff)
	if on {
		c.Features = append(c.Features, name)
	} else {
		c.FeaturesOff = append(c.FeaturesOff, name)
	}

	slices.Sort(c.Features)
	slices.Sort(c.FeaturesOff)
	return true, SaveConfig(c)
}
