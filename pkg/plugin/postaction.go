package plugin

// postaction.go is `parley post --action key=value,...`: the action that a
// question to a person asks for, in fields (statefs-slack SPEC-0010). The
// Slack gateway shows the fields, copies them into its decision, and the
// approval gate compares them with the command (pkg/gate).

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
)

// WithAction is the --action flag of a post.
func WithAction(flag string) PostOption {
	return func(o *postOptions) { o.action = flag }
}

// withUsedApproval marks a status post as the gate's record that the
// approval of qid was used (gateevidence.go). It is not a flag: only the gate
// writes it.
func withUsedApproval(qid string) PostOption {
	return func(o *postOptions) { o.usedApproval = qid }
}

// postAction checks --action against the kind of the post, and answers the
// action to store as content.action (nil for a post with no action).
//
//	ask_merge, ask_release, ask_delete  --action is required
//	ask_approval and the other kinds    --action is refused: the gateway
//	                                    approves no action on them
func postAction(k event.Kind, flag string) (*gate.Action, error) {
	kind := askKind(k)
	flag = strings.TrimSpace(flag)
	switch {
	case kind == "" && flag != "":
		return nil, errors.New("--action is only for ask_merge, ask_release and ask_delete")
	case kind == "":
		return nil, nil
	case flag == "":
		return nil, fmt.Errorf("--action is required: %s", actionExample(kind))
	}

	a, err := gate.ParseActionFlag(flag, kind)
	if err != nil {
		return nil, fmt.Errorf("%w; %s", err, actionExample(kind))
	}

	return &a, nil
}

// askKind is the gated kind of an ask: merge for post.ask_merge. "" for any
// other kind, post.ask_approval too.
func askKind(k event.Kind) gate.Kind {
	switch k {
	case event.KindPostAskMerge:
		return gate.Merge
	case event.KindPostAskRelease:
		return gate.Release
	case event.KindPostAskDelete:
		return gate.Delete
	}

	return ""
}

func actionExample(kind gate.Kind) string {
	switch kind {
	case gate.Merge:
		return "--action repo=owner/name,pr=31,head=<the full commit id>"
	case gate.Release:
		return "--action repo=owner/name,tag=v1.2.3,head=<the full commit id>"
	}

	return "--action repo=owner/name,target=<the branch, the tag, owner/name or the API path, as the command names it>"
}

// actionNote is content.action of a row as one cleaned word for a post line,
// or "" when the row has none. An action that does not read is shown as such:
// the gateway will not approve it either.
func actionNote(content map[string]any) string {
	raw, ok := content["action"]
	if !ok {
		return ""
	}

	b, _ := json.Marshal(raw)
	a, err := gate.ParseAction(b)
	if err != nil {
		return " action:unreadable"
	}

	return " action:" + cleanField(strings.ReplaceAll(a.String(), " ", "_"))
}
