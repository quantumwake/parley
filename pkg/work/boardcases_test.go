package work

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
)

// boardCase is rows of one channel as statefs stores them, and the board
// that they make. The website folds the same rows with its own code, so
// these cases are the rules that the two share.
type boardCase struct {
	Name          string           `json:"name"`
	Rows          []map[string]any `json:"rows"`
	Admins        []string         `json:"admins"` // the channel owner and the tenant admins
	AdminsUnknown bool             `json:"admins_unknown"`
	Gates         map[string]struct {
		Gate      string   `json:"gate"`
		Approvers []string `json:"approvers"`
		Poster    bool     `json:"poster"`
	} `json:"gates"` // by stage
	Want boardWant `json:"want"`
}

type boardWant struct {
	Items        []boardItem `json:"items"`
	RefusedMoves []string    `json:"refused_moves"`
	Unread       int         `json:"unread"`
}

type boardItem struct {
	ID, State, Holder, Outcome, ClosedBy, ClosedFor, Evidence, Refused, Stage, Pass string
}

func TestTheBoardOfEachSharedCase(t *testing.T) {
	b, err := os.ReadFile("testdata/board_cases.json")
	if err != nil {
		t.Fatal(err)
	}

	var cases []boardCase
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			if got := foldCase(t, c); !reflect.DeepEqual(got, c.Want) {
				t.Errorf("got  %+v\nwant %+v", got, c.Want)
			}
		})
	}
}

// foldCase folds the rows as a reader does. A move that its gate refuses is
// not written by parley, so it is not folded here.
func foldCase(t *testing.T, c boardCase) boardWant {
	t.Helper()
	got := boardWant{Items: []boardItem{}}
	l := NewWorkLog()
	l.AdminLookup = func() ([]string, bool) { return c.Admins, !c.AdminsUnknown }
	for i, row := range c.Rows {
		e, err := event.FromRecord(row)
		if errors.Is(err, event.ErrBadRow) {
			l.Skip(e.ID, int64(i+1))
			got.Unread++
			continue
		}

		if err != nil {
			t.Fatal(err)
		}

		if e.Kind == event.KindPostMove && gateRefuses(l, c, e) {
			got.RefusedMoves = append(got.RefusedMoves, e.ID)
			continue
		}

		l.Apply(e, int64(i+1))
	}

	for _, id := range l.Order {
		item := l.Items[id]
		b := boardItem{ID: item.ID, State: string(item.State), Outcome: item.Outcome, ClosedBy: item.ClosedBy, ClosedFor: item.ClosedFor, Evidence: item.Evidence, Refused: item.Refused, Stage: item.Stage}
		if item.State == WorkClaimed {
			b.Holder, b.Pass = item.HoldID, bestPass(item)
		}
		got.Items = append(got.Items, b)
	}

	return got
}

func gateRefuses(l *WorkLog, c boardCase, e event.Event) bool {
	item := l.Items[l.Claims[e.ParentID]]
	if item == nil || item.State != WorkClaimed || item.ClaimID != e.ParentID || PostedBy(e) != item.HoldID {
		return false // the fold ignores this move, whatever the gate is
	}

	g := MoveGate{Evidence: postString(e, "evidence")}
	if rule, ok := c.Gates[item.Stage]; ok {
		g.Gate, g.Poster, g.Approvers = rule.Gate, rule.Poster, append([]string{}, rule.Approvers...)
	}

	return strings.TrimSpace(GateRefusal(item, g)) != ""
}

// bestPass is the strongest pass that the holder's stage has.
func bestPass(item *WorkItem) string {
	best := ""
	for _, p := range item.Passes {
		if p.Pos <= item.StageAt {
			continue
		}

		if tier := PassTier(item, p); tier == PassVerified || best == "" {
			best = tier
		}
	}

	return best
}
