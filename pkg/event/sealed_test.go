package event

import (
	"encoding/json"
	"slices"
	"testing"
)

// A row that statefs moved into a sealed block has each list as the text of
// its JSON. The tags and the cc of such a row are the same as before.
func TestListsOfASealedRow(t *testing.T) {
	for in, want := range map[string][]string{
		`["a","b"]`:             {"a", "b"},      // in the WAL
		`"[\"a\",\"b\"]"`:       {"a", "b"},      // sealed
		`"[\"approve\"]"`:       {"approve"},     // sealed, one
		`" [ \"a\" , \"b\" ] "`: {"a", "b"},      // sealed, spaces
		`"[\"a,b\",\"c\"]"`:     {"a,b", "c"},    // sealed, a comma in a value
		`"[]"`:                  nil,             // sealed, empty
		`"a, b"`:                {"a", "b"},      // the old form
		`"[draft, b"`:           {"[draft", "b"}, // not JSON: the old form
		`null`:                  nil,
		`7`:                     nil,
	} {
		var l Labels
		if err := json.Unmarshal([]byte(in), &l); err != nil || !slices.Equal(l, want) {
			t.Errorf("labels %s gave %q (%v), want %q", in, l, err, want)
		}
		var c CC
		if err := json.Unmarshal([]byte(in), &c); err != nil || !slices.Equal(c, want) {
			t.Errorf("cc %s gave %q (%v), want %q", in, c, err, want)
		}
	}
}
