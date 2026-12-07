package main

import (
	"reflect"
	"testing"

	"github.com/quantumwake/parley/pkg/plugin"
)

// Re-enrolling changes who the machine is and nothing it has chosen: a
// dropped features_off would quietly turn a disabled feature back on.
func TestReenrollingKeepsWhatTheMachineChose(t *testing.T) {
	cur := plugin.Config{
		Directory: "https://old.example", Identity: "/k/old", Tenant: "t-old", StatefsAI: "https://ai.old",
		Gates:       []plugin.Gate{{Name: "g", Command: "true"}},
		Features:    []string{"daemon-relay"},
		FeaturesOff: []string{"doorbell"},
	}

	got := reenrolled(cur, "https://new.example", "/k/new", "t-new", "https://ai.new")
	want := cur
	want.Directory, want.Identity, want.Tenant, want.StatefsAI = "https://new.example", "/k/new", "t-new", "https://ai.new"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("re-enrolled config:\n got %+v\nwant %+v", got, want)
	}
}
