package work

import "github.com/quantumwake/parley/pkg/event"

// Kinds are the kinds the work extension adds to the core. A close and a
// move answer the claim (or request) they act on.
var Kinds = []event.KindRule{
	{Kind: event.KindPostRequest},
	{Kind: event.KindPostClaim},
	{Kind: event.KindPostClose, RequiresParent: true},
	{Kind: event.KindPostMove, RequiresParent: true},
	{Kind: event.KindPostObjective},
	{Kind: event.KindPostAssessment},
}

// Register adds the work kinds to the core. Until it runs, a write of a
// work kind is refused as an unknown kind.
func Register() error {
	return event.RegisterKinds(Kinds...)
}
