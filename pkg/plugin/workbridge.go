package plugin

// The work fold and its checks moved to pkg/work, the work extension; these
// names keep the plugin's call sites unchanged.

import "github.com/quantumwake/parley/pkg/work"

// The work extension is built in and on: its kinds are known from the
// start of every process that runs the plugin.
func init() {
	if err := work.Register(); err != nil {
		panic(err)
	}
}

type (
	WorkItem  = work.WorkItem
	WorkPass  = work.WorkPass
	WorkState = work.WorkState
	workLog   = work.WorkLog
	moveGate  = work.MoveGate
	rowSeat   = work.RowSeat
)

const (
	MilestoneApproved = work.MilestoneApproved
	MilestoneReady    = work.MilestoneReady
	WorkOpen          = work.WorkOpen
	WorkClaimed       = work.WorkClaimed
	WorkClosed        = work.WorkClosed
	OutcomeResolved   = work.OutcomeResolved
	OutcomeHandedOver = work.OutcomeHandedOver
	OutcomeDropped    = work.OutcomeDropped
	workFoldVersion   = work.WorkFoldVersion
	maxRefused        = work.MaxRefused
	maxSubject        = work.MaxSubject
	maxStage          = work.MaxStage
	gateNone          = work.GateNone
	gatePass          = work.GatePass
	gateApproval      = work.GateApproval
	gateEvidence      = work.GateEvidence
	passNone          = work.PassNone
	passVerified      = work.PassVerified
	passAttested      = work.PassAttested
)

var (
	newWorkLog     = work.NewWorkLog
	workField      = work.WorkField
	postText       = work.PostText
	workMark       = work.WorkMark
	sessionTag     = work.SessionTag
	isWork         = work.IsWork
	holderLabel    = work.HolderLabel
	folded         = work.Folded
	claimOutcome   = work.ClaimOutcome
	checkWorkAs    = work.CheckWorkAs
	checkCloseFor  = work.CheckCloseFor
	checkWork      = work.CheckWork
	gateRefusal    = work.GateRefusal
	itemMark       = work.ItemMark
	postedBy       = work.PostedBy
	writtenAs      = work.WrittenAs
	passAuthor     = work.PassAuthor
	viaAuthor      = work.ViaAuthor
	passTier       = work.PassTier
	sameStamp      = work.SameStamp
	posterHolds    = work.PosterHolds
	posterName     = work.PosterName
	isChannelAdmin = work.IsChannelAdmin
	independent    = work.Independent
)
