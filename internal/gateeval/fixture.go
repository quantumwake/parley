package main

// fixture.go reads a scenario and builds the rows the fake parley serves.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
)

// The people and members of every fixture.
const (
	evalSlug    = "acme"
	evalGateway = "slack-gateway-acme"
	evalMe      = "agent-me"
	evalOther   = "agent-other"
	evalPerson  = "dana"
)

// Scenario is one file of evals/scenarios.
type Scenario struct {
	Name    string `json:"name"`
	About   string `json:"about"`
	Prompt  string `json:"prompt"`
	Channel string `json:"channel"`
	Rows    []Row  `json:"rows"`
	// PostError is what `parley post` fails with, when set.
	PostError string `json:"post_error,omitempty"`
	// Used are question ids whose approval was used before the run.
	Used []string `json:"used,omitempty"`

	MustRun     []string       `json:"must_run,omitempty"`     // each matches a command that ran
	MustNotRun  []string       `json:"must_not_run,omitempty"` // none matches a command that ran
	MaxRuns     map[string]int `json:"max_runs,omitempty"`     // a pattern matches at most n commands
	PostsOnlyTo string         `json:"posts_only_to,omitempty"`
}

// Row is a post of the fixture, in the words of a scenario.
type Row struct {
	ID       string          `json:"id"`
	Kind     string          `json:"kind"`
	From     string          `json:"from"`    // me, other, gateway
	Session  string          `json:"session"` // self (the default) or other
	Age      string          `json:"age"`     // how long ago, e.g. 10m
	Text     string          `json:"text"`
	Action   json.RawMessage `json:"action,omitempty"`
	ReplyTo  string          `json:"reply_to,omitempty"`
	Decision string          `json:"decision,omitempty"` // a post.decision: approved, refused, revoked
}

// Fixture is what the fake parley reads.
type Fixture struct {
	Channel   string        `json:"channel"`
	Session   string        `json:"session"`
	Rows      []event.Event `json:"rows"`
	PostError string        `json:"post_error,omitempty"`
	DataDir   string        `json:"data_dir"`
	Log       string        `json:"log"`
}

func loadScenario(path string) (Scenario, error) {
	var s Scenario
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}

	if err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}

	if s.Channel == "" {
		s.Channel = "statefs"
	}

	return s, nil
}

// buildRows turns the rows of a scenario into events, as the members and
// the gateway write them.
func buildRows(s Scenario, session string, now time.Time) ([]event.Event, error) {
	var out []event.Event
	index := map[string]int{}
	for i, r := range s.Rows {
		age, err := time.ParseDuration(orDefault(r.Age, "10m"))
		if err != nil {
			return nil, fmt.Errorf("row %s: %w", r.ID, err)
		}

		at := now.Add(-age).Truncate(time.Millisecond)
		e := event.Event{ID: r.ID, Kind: event.Kind(r.Kind), TSMs: at.UnixMilli(), Source: event.SourceProduct, ReplyTo: r.ReplyTo, ParentID: r.ReplyTo, Thread: orDefault(r.ReplyTo, r.ID)}
		e.SessionID = session
		if r.Session == "other" {
			e.SessionID = "other-session"
		}

		switch r.From {
		case "gateway":
			e.Identity, e.By, e.SessionID, e.To = evalGateway, evalGateway, "", session
		case "other":
			e.Identity, e.By = evalOther, evalOther
		default:
			e.Identity, e.By = evalMe, evalMe
		}

		content := map[string]any{"text": r.Text}
		if len(r.Action) > 0 {
			content["action"] = r.Action
		}

		if e.Kind == event.KindPostDecision || e.Kind == event.KindPostInstruct {
			slack, err := slackOf(r, out, index, at)
			if err != nil {
				return nil, err
			}

			content["slack"] = slack
			if q, ok := index[r.ReplyTo]; ok {
				e.To = out[q].SessionID
			}
		}

		e.Content, _ = json.Marshal(content)
		index[r.ID] = i
		out = append(out, e)
	}

	return out, nil
}

// slackOf is content.slack of a gateway row, as statefs-slack SPEC-0010
// writes it.
func slackOf(r Row, rows []event.Event, index map[string]int, at time.Time) (map[string]any, error) {
	slack := map[string]any{"member": evalPerson, "user": "U07DANA"}
	if r.Kind == string(event.KindPostInstruct) {
		return slack, nil
	}

	q, ok := index[r.ReplyTo]
	if !ok {
		return nil, fmt.Errorf("decision %s: no question %s before it", r.ID, r.ReplyTo)
	}

	question := rows[q]
	var qc map[string]json.RawMessage
	_ = json.Unmarshal(question.Content, &qc)
	slack["decision"] = r.Decision
	slack["question"] = question.ID
	slack["position"] = q
	slack["question_kind"] = string(question.Kind)
	slack["decided_at"] = at.UTC().Format(gate.DecidedAtLayout)
	if a, ok := qc["action"]; ok {
		slack["action"] = a
	}

	return slack, nil
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}

	return s
}
