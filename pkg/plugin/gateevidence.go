package plugin

// gateevidence.go is the adapter of the approval gate's Approvals port
// (pkg/gate): it reads a channel and judges a question with the logic of
// `parley approve check`, and answers what the gate compares with the
// command: the session of the question, its action, and the action and the
// time of the decision.

import (
	"context"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
)

// GateApprovals is gate.Approvals on the channels that env can read.
type GateApprovals struct{ Env Env }

// Evidence reads channel and judges question qid for the permission needs.
func (g GateApprovals) Evidence(ctx context.Context, channel, qid string, needs gate.Kind) (gate.Evidence, error) {
	v, q, a, err := readApproval(ctx, g.Env, channel, qid, string(needs))
	if err != nil {
		return gate.Evidence{}, err
	}

	return evidenceOf(v, q, a), nil
}

// GateWho is who checks, for JudgeEvidence.
type GateWho struct {
	Slug    string // the organization's slug
	Gateway string // the pinned gateway member
	Me      string // the identity that checks
	Session string // the session that checks
	Now     time.Time
}

// JudgeEvidence judges question qid in rows, given in the order of the
// channel (the index is the position). It reads nothing: the eval's fake
// parley serves its fixture through it (internal/gateeval).
func JudgeEvidence(rows []event.Event, qid string, needs gate.Kind, w GateWho) gate.Evidence {
	var list []approvalRow
	for i, e := range rows {
		list = append(list, approvalRow{Pos: int64(i), E: e})
	}

	v, q, a := judgeApprovalRows(list, qid, string(needs), approvalWho{Slug: w.Slug, Gateway: Gateway{Name: w.Gateway}, Me: w.Me, Session: w.Session, Now: w.Now})
	return evidenceOf(v, q, a)
}

// evidenceOf is the verdict with the fields of the question and the answer.
func evidenceOf(v Approval, q, a *approvalRow) gate.Evidence {
	ev := gate.Evidence{Approved: v.Exit == ApproveYes, Line: v.Line}
	if q != nil {
		ev.QuestionKind = string(q.E.Kind)
		ev.QuestionSession = q.E.SessionID
		ev.QuestionAction = contentMap(q.E.Content)["action"]
	}

	if a != nil {
		slack := objectOf(contentMap(a.E.Content)["slack"])
		ev.DecisionAction = slack["action"]
		ev.DecidedAt, _ = textOf(slack["decided_at"])
		ev.DecisionTSMs = a.E.TSMs
	}

	return ev
}
