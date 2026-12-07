package plugin

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/quantumwake/parley/pkg/event"
)

// statefs.ai's Initiatives page reads four optional fields
// from posts that already exist. None of them is a gate or a grant: they
// say what a close shipped in, who must decide, which objective an
// objective belongs to, and how work is grouped. Old clients ignore them.
const (
	maxShippedIn = 300
	maxDecide    = 120
	maxLabels    = 10
	maxLabelVal  = 80
)

var workLabelKey = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,31}$`)

// decider is who decide names: an identity (an agent's username, or a
// person's, which is their email) or a handle, as --to names a recipient.
// A display name such as "Rowan Ellery" cannot be matched to a viewer, so
// it is refused.
var decider = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]*$`)

// WithInitiative sets the initiative fields: shipped_in on a resolved close,
// decide on a request or a question (an identity or a handle, matched the
// way --to is), part_of on an objective, and
// key=value labels on a request or an objective.
func WithInitiative(shippedIn, decide, partOf string, labels []string) PostOption {
	return func(o *postOptions) {
		o.shippedIn, o.decide, o.partOf, o.labels = shippedIn, decide, partOf, labels
	}
}

// oneLine is a plain text value: trimmed, no line breaks or control
// characters, at most limit bytes. what names it in a refusal.
func oneLine(what, v string, limit int) (string, error) {
	v = strings.TrimSpace(v)
	if len(v) > limit {
		return "", fmt.Errorf("%s is at most %d characters", what, limit)
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s is one line of plain text", what)
		}
	}
	return v, nil
}

// initiativeFields checks the initiative fields against the post kind and
// answers the ones to add to the post's content.
func initiativeFields(k event.Kind, outcome string, o postOptions) (map[string]any, error) {
	out := map[string]any{}

	shipped, err := oneLine("shipped_in", o.shippedIn, maxShippedIn)
	if err != nil {
		return nil, err
	}
	if shipped != "" {
		if k != event.KindPostClose || outcome != OutcomeResolved {
			return nil, errors.New("shipped_in goes on a close with outcome resolved: the merge, release or deploy it shipped in")
		}
		out["shipped_in"] = shipped
	}

	decide, err := oneLine("decide", o.decide, maxDecide)
	if err != nil {
		return nil, err
	}
	if decide != "" {
		if k != event.KindPostRequest && k != event.KindPostQuestion {
			return nil, errors.New("decide goes on a request or a question: who must decide it")
		}
		decide = strings.TrimPrefix(decide, "@")
		if !decider.MatchString(decide) {
			return nil, fmt.Errorf("decide names an identity or a handle, as --to does (ana@example.com, reviewer), not %q", decide)
		}
		out["decide"] = decide
	}

	if partOf := strings.TrimSpace(o.partOf); partOf != "" {
		if k != event.KindPostObjective {
			return nil, errors.New("part_of goes on an objective: the event id of the objective it belongs to")
		}
		if !event.IsULID(partOf) {
			return nil, fmt.Errorf("part_of is an objective's event id, not %q", partOf)
		}
		out["part_of"] = partOf
	}

	if len(o.labels) > 0 {
		if k != event.KindPostRequest && k != event.KindPostObjective {
			return nil, errors.New("a label goes on a request or an objective")
		}
		labels, err := cleanLabels(o.labels)
		if err != nil {
			return nil, err
		}
		if len(labels) > 0 {
			out["labels"] = labels
		}
	}

	return out, nil
}

// cleanLabels checks each key=value label and drops repeats, keeping the
// order given.
func cleanLabels(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, l := range in {
		key, val, ok := strings.Cut(strings.TrimSpace(l), "=")
		key, val = strings.TrimSpace(key), strings.TrimSpace(val)
		if !ok || !workLabelKey.MatchString(key) || val == "" {
			return nil, fmt.Errorf("a label is key=value, a key such as project or sprint, not %q", l)
		}
		v, err := oneLine("a label's value", val, maxLabelVal)
		if err != nil {
			return nil, err
		}
		pair := key + "=" + v
		if !seen[pair] {
			seen[pair] = true
			out = append(out, pair)
		}
	}
	if len(out) > maxLabels {
		return nil, fmt.Errorf("at most %d labels", maxLabels)
	}
	return out, nil
}
