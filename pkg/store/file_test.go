package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
	"github.com/quantumwake/parley/pkg/store/storetest"
)

func TestFileConformance(t *testing.T) {
	storetest.Conformance(t,
		func(t *testing.T) store.Store {
			f, err := store.NewFile(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}

			return f
		},
		func(s string) string { return s })
}

// The file store reads a line as the statefs store reads a row.
func TestTheFileStoreReadsALineAsARow(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	st, err := store.NewFile(dir)
	if err != nil {
		t.Fatal(err)
	}

	ns, err := st.Open(ctx, "c", store.Scope{})
	if err != nil {
		t.Fatal(err)
	}

	lines := `{"event_id":"A","kind":"post.claim","SESSION_ID":"s","reply_to":"R","ts_ms":"9007199254740993","content":{"b":1.0,"a":"<"}}
not a row
{"event_id":"B","kind":"post.claim","_by":5}
`
	if err := os.WriteFile(filepath.Join(dir, ns.ID+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	var got []event.Event
	var bad []bool
	for e, err := range st.Scan(ctx, ns.ID, 0, 0) {
		got, bad = append(got, e), append(bad, errors.Is(err, event.ErrBadRow))
	}

	if len(got) != 3 || bad[0] || !bad[1] || !bad[2] || got[2].ID != "B" {
		t.Fatalf("%+v, bad %v", got, bad)
	}

	if a := got[0]; a.SessionID != "" || a.ParentID != "R" || a.TSMs != 9007199254740993 {
		t.Errorf("%+v", a)
	}

	var content map[string]any
	if err := json.Unmarshal(got[0].Content, &content); err != nil || content["a"] != "<" || content["b"] != 1.0 {
		t.Errorf("content %s: %v", got[0].Content, err)
	}
}
