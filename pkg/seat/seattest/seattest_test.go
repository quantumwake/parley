package seattest

import (
	"testing"

	"github.com/quantumwake/parley/pkg/seat"
)

func TestTheFakeIsADriver(t *testing.T) {
	rig := func(f *Fake) Rig {
		return Rig{Driver: f, Spec: seat.Spec{}, Running: f.Running, ToolRan: func() bool { return f.Tools > 0 }}
	}
	Conformance(t,
		func(*testing.T) Rig { return rig(&Fake{}) },
		func(*testing.T) Rig { return rig(&Fake{NoGate: true}) })
}
