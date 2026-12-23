package plugin

import (
	"bytes"
	"context"
	"fmt"
	"iter"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// meetingStore holds each Scan until want of them have begun.
type meetingStore struct {
	store.Store
	want  int
	begun atomic.Int64
	all   chan struct{}
}

func (m *meetingStore) Scan(ctx context.Context, ns string, from, to store.Position) iter.Seq2[event.Event, error] {
	if m.begun.Add(1) == int64(m.want) {
		close(m.all)
	}

	select {
	case <-m.all:
		return m.Store.Scan(ctx, ns, from, to)
	case <-ctx.Done():
	case <-time.After(20 * time.Second):
	}

	return func(yield func(event.Event, error) bool) {
		yield(event.Event{}, fmt.Errorf("only %d of %d reads began together", m.begun.Load(), m.want))
	}
}

func TestPendingReadsConversationsTogether(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111", "bbbbbbbb-2222")
	a, b := s["aaaaaaaa-1111"], s["bbbbbbbb-2222"]
	names := []string{"alpha", "bravo", "charlie", "delta"}
	follow(t, a, names...)
	follow(t, b, names...)
	ctx := context.Background()
	for _, name := range names {
		if err := Post(ctx, b, name, "comment", "row-"+name, "", "", nil, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}

	st, err := StoreFromEnv(a)
	if err != nil {
		t.Fatal(err)
	}
	// Each read waits until all of them have begun. Reads one after the
	// other never meet, and end at the limit, which is no measure of speed.
	together := &meetingStore{Store: st, want: len(names), all: make(chan struct{})}
	items, ran, failed := pendingRound(ctx, a, together, Subscriptions(a))
	if !ran {
		t.Fatal("the round did not run")
	}
	if len(failed) != 0 {
		t.Fatal(failed)
	}

	got := make([]string, len(items))
	for i, it := range items {
		got[i] = it.sub.Name
	}
	want := make([]string, 0, len(names))
	for _, sub := range Subscriptions(a) {
		want = append(want, sub.Name)
	}
	if len(got) != len(want) {
		t.Fatalf("delivered %v, subscriptions %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order changed: got %v want %v", got, want)
		}
	}
}

func TestPollerScansConversationsTogether(t *testing.T) {
	s, _ := sessions(t, "aaaaaaaa-1111")
	a := s["aaaaaaaa-1111"]
	names := []string{"alpha", "bravo", "charlie", "delta"}
	follow(t, a, names...)
	st, err := StoreFromEnv(a)
	if err != nil {
		t.Fatal(err)
	}

	groups := map[string]*nsGroup{}
	for _, sub := range Subscriptions(a) {
		groups[sub.ID] = &nsGroup{id: sub.ID, name: sub.Name, from: 0}
	}

	together := &meetingStore{Store: st, want: len(names), all: make(chan struct{})}
	scans, scanErr, _, pending, _ := newScanner().round(context.Background(), a, together, groups, time.Minute)
	if len(scanErr) != 0 {
		t.Fatal(scanErr)
	}
	if len(pending) != 0 {
		t.Fatalf("within budget nothing is pending: %v", pending)
	}
	if len(scans) != len(names) {
		t.Fatalf("scanned %d of %d", len(scans), len(names))
	}
}
