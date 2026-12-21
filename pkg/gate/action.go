package gate

// action.go is content.action: what a question to a person asks to do, in
// fields that the gate can compare with a command. The agent writes it with
// `parley post --action`; the Slack gateway copies it, unchanged, into its
// decision (docs/design/12_approval-gate.md).

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Kind is what a gated command does.
type Kind string

// The kinds of gated commands. They are the words of the ask_* kinds.
const (
	Merge   Kind = "merge"
	Release Kind = "release"
	Delete  Kind = "delete"
	// Force is a force push, and Rerun starts a run of a workflow again. Only
	// the person at the terminal can say yes to them: Slack has no question of
	// these kinds.
	Force Kind = "force"
	Rerun Kind = "rerun"
)

// Action is content.action of a question.
type Action struct {
	Kind   Kind   `json:"kind"`
	Repo   string `json:"repo,omitempty"`   // owner/name
	PR     int    `json:"pr,omitempty"`     // merge
	Head   string `json:"head,omitempty"`   // merge and release: the full commit id
	Tag    string `json:"tag,omitempty"`    // release
	Target string `json:"target,omitempty"` // delete: what is deleted, in free text
}

// The forms of the fields, as the Slack gateway checks them (statefs-slack
// SPEC-0010 §1). The gateway is strict: an action that it cannot read can
// not be approved, so parley refuses such an action when it is posted.
var (
	repoRe   = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	headRe   = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./+-]{0,99}$`)
	targetRe = regexp.MustCompile("^[!-_a-~]([ -_a-~]{0,198}[!-_a-~])?$") // printable ASCII, no backtick, no space at an end
)

// actionKeys are the keys an action may have. Keys are read exactly: a
// struct decoder would also take "Repo" or "REPO".
var actionKeys = map[string]bool{"kind": true, "repo": true, "pr": true, "head": true, "tag": true, "target": true}

// ParseAction reads content.action: a JSON object, or a JSON string that
// holds one (statefs gives a sealed row's value as text). It refuses a key
// it does not know, a key that stands twice, and a value of the wrong type.
func ParseAction(raw json.RawMessage) (Action, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = json.RawMessage(text)
	}

	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return Action{}, errors.New("the action is not a JSON object")
	}

	var a Action
	seen := map[string]bool{}
	for dec.More() {
		t, _ := dec.Token()
		key, _ := t.(string)
		if !actionKeys[key] || seen[key] {
			return Action{}, fmt.Errorf("the action has an unknown or repeated key %q", key)
		}

		seen[key] = true
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return Action{}, errors.New("the action is not valid JSON")
		}

		if err := a.set(key, v); err != nil {
			return Action{}, err
		}
	}

	if _, err := dec.Token(); err != nil {
		return Action{}, errors.New("the action is not valid JSON")
	}

	return a, nil
}

// set puts one value of the JSON form into the action.
func (a *Action) set(key string, v json.RawMessage) error {
	if key == "pr" {
		n, err := prNumber(v)
		a.PR = n
		return err
	}

	var s string
	if json.Unmarshal(v, &s) != nil {
		return fmt.Errorf("the action's %s is not text", key)
	}

	a.setText(key, s)
	return nil
}

// prNumber reads a PR number: a JSON number or the text of one.
func prNumber(v json.RawMessage) (int, error) {
	text := strings.TrimSpace(string(v))
	var s string
	if json.Unmarshal(v, &s) == nil {
		text = s
	}

	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 || !isDigits(text) {
		return 0, errors.New("the action's pr is not a PR number")
	}

	return n, nil
}

func (a *Action) setText(key, s string) {
	switch key {
	case "kind":
		a.Kind = Kind(s)
	case "repo":
		a.Repo = s
	case "head":
		a.Head = s
	case "tag":
		a.Tag = s
	case "target":
		a.Target = s
	}
}

// ParseActionFlag reads `--action key=value,...`. After target, a part that
// is not key=value of a known key belongs to the target, so a target can
// hold a comma. kind is the kind
// of the question; an action that names another kind is refused.
func ParseActionFlag(flag string, kind Kind) (Action, error) {
	a := Action{Kind: kind}
	key := ""
	values := map[string]string{}
	for _, part := range strings.Split(flag, ",") {
		k, v, ok := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if !ok || !actionKeys[k] {
			if key != "target" {
				return Action{}, fmt.Errorf("--action: %q is not key=value of kind, repo, pr, head, tag or target", part)
			}

			values[key] += "," + part
			continue
		}

		if _, dup := values[k]; dup {
			return Action{}, fmt.Errorf("--action: %s stands twice", k)
		}

		key = k
		values[k] = v
	}

	for k, v := range values {
		v = strings.TrimSpace(v)
		if k == "pr" {
			n, err := prNumber(json.RawMessage(strconv.Quote(v)))
			if err != nil {
				return Action{}, fmt.Errorf("--action: %w", err)
			}

			a.PR = n
			continue
		}

		if k == "kind" && kind != "" && Kind(v) != kind {
			return Action{}, fmt.Errorf("--action: kind %s does not agree with the question (%s)", v, kind)
		}

		a.setText(k, v)
	}

	return a, a.Validate()
}

// Validate says what is wrong with an action, or nil. Each kind has its
// fields, and no other:
//
//	merge    repo, pr, head
//	release  repo, tag, head
//	delete   target; repo when it has one
func (a Action) Validate() error {
	var bad []string
	need := func(ok bool, what string) {
		if !ok {
			bad = append(bad, what)
		}
	}

	switch a.Kind {
	case Merge:
		need(repoRe.MatchString(a.Repo), "repo as owner/name")
		need(a.PR > 0, "pr as a number above 0")
		need(headRe.MatchString(a.Head), "head as the full commit id (40 or 64 hex)")
		need(a.Tag == "" && a.Target == "", "no tag and no target")
	case Release:
		need(repoRe.MatchString(a.Repo), "repo as owner/name")
		need(tagRe.MatchString(a.Tag), "tag of at most 100 characters of A-Z a-z 0-9 _ . / + -, not starting with . / + -")
		need(headRe.MatchString(a.Head), "head as the full commit id (40 or 64 hex)")
		need(a.PR == 0 && a.Target == "", "no pr and no target")
	case Delete:
		need(a.Repo == "" || repoRe.MatchString(a.Repo), "repo as owner/name")
		need(targetRe.MatchString(a.Target), "target of at most 200 printable ASCII characters, no backtick, no space at an end")
		need(a.PR == 0 && a.Head == "" && a.Tag == "", "no pr, head or tag")
	default:
		return fmt.Errorf("the action's kind is %q, not merge, release or delete", a.Kind)
	}

	if len(bad) == 0 {
		return nil
	}

	sort.Strings(bad)
	return fmt.Errorf("the %s action needs %s", a.Kind, strings.Join(bad, "; "))
}

// Equal says whether two actions ask for the same thing. A repo is compared
// without letter case, as GitHub does.
func (a Action) Equal(b Action) bool {
	return a.Kind == b.Kind && strings.EqualFold(a.Repo, b.Repo) && a.PR == b.PR &&
		a.Head == b.Head && a.Tag == b.Tag && a.Target == b.Target
}

// String is the action in the form of --action, for a line that a person
// or an agent reads.
func (a Action) String() string {
	parts := []string{"kind=" + string(a.Kind)}
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+"="+v)
		}
	}

	add("repo", a.Repo)
	if a.PR > 0 {
		add("pr", strconv.Itoa(a.PR))
	}

	add("head", a.Head)
	add("tag", a.Tag)
	add("target", a.Target)
	return strings.Join(parts, ",")
}
