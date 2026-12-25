package seattest

import (
	"testing"

	"github.com/quantumwake/parley/pkg/seat"
)

func TestTheFakeIsADriver(t *testing.T) {
	Conformance(t,
		func(*testing.T) (seat.Driver, seat.Spec) { return &Fake{}, seat.Spec{} },
		func(*testing.T) (seat.Driver, seat.Spec) { return &Fake{NoGate: true}, seat.Spec{} })
}
