package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func valid() Event {
	return Event{
		ID: NewID(), Seq: 1, TSMs: time.Now().UnixMilli(), SessionID: "s1",
		Source: SourceClaudeCode, Kind: KindUserMessage, Role: RoleUser,
		Identity: "rowan", Content: json.RawMessage(`{"text":"hi"}`),
	}
}

func TestValidateTable(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*Event)
		want error
	}{
		{"ok", func(e *Event) {}, nil},
		{"missing id", func(e *Event) { e.ID = "" }, ErrMissingID},
		{"bad id", func(e *Event) { e.ID = "not-a-ulid" }, ErrBadID},
		{"missing kind", func(e *Event) { e.Kind = "" }, ErrMissingKind},
		{"unknown kind", func(e *Event) { e.Kind = "nope" }, ErrUnknownKind},
		{"missing source", func(e *Event) { e.Source = "" }, ErrMissingSource},
		{"missing time", func(e *Event) { e.TSMs = 0 }, ErrMissingTime},
		{"too large", func(e *Event) { e.Content = json.RawMessage(`"` + strings.Repeat("x", MaxInlineContent) + `"`) }, ErrContentTooLarge},
		{"content and blob", func(e *Event) { e.BlobRef = "s3://b/k" }, ErrContentAndBlob},
		{"bad json", func(e *Event) { e.Content = json.RawMessage(`{`) }, ErrBadContent},
		{"tool result needs parent", func(e *Event) { e.Kind = KindToolResult }, ErrMissingParent},
		{"answer needs parent", func(e *Event) { e.Kind = KindPostAnswer }, ErrMissingParent},
		{"blob only ok", func(e *Event) { e.Content = nil; e.BlobRef = "s3://b/k" }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := valid()
			c.mut(&e)
			err := e.Validate()
			if c.want == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("want %v, got %v", c.want, err)
			}
		})
	}
}

func TestULID(t *testing.T) {
	at := time.UnixMilli(1_725_000_000_000)
	id := NewIDAt(at)
	if !IsULID(id) {
		t.Fatalf("not a ulid: %s", id)
	}

	if got := ULIDTime(id); !got.Equal(at) {
		t.Fatalf("time round trip: want %v got %v", at, got)
	}

	a, b := NewIDAt(at), NewIDAt(at.Add(time.Millisecond))
	if !(a < b) {
		t.Fatalf("ulids must sort by time: %s !< %s", a, b)
	}

	if IsULID("8ZZZZZZZZZZZZZZZZZZZZZZZZZ") {
		t.Fatal("first char above 7 must be rejected")
	}
}

func TestCCAcceptsAListAStringNullAndGarbage(t *testing.T) {
	cases := []struct {
		name string
		cc   string
		want []string
	}{
		{"list", `["alpha","beta"]`, []string{"alpha", "beta"}},
		{"string", `" alpha , beta "`, []string{"alpha", "beta"}},
		{"null", `null`, nil},
		{"number", `1`, nil},
		{"object", `{"who":"beta"}`, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var e Event
			raw := []byte(`{"to":"triager","cc":` + tc.cc + `}`)
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatalf("the row must still decode: %v", err)
			}

			if e.To != "triager" {
				t.Fatalf("to survived: %q", e.To)
			}

			if len(e.CC) != len(tc.want) {
				t.Fatalf("cc: got %q want %q", []string(e.CC), tc.want)
			}

			for i := range tc.want {
				if e.CC[i] != tc.want[i] {
					t.Fatalf("cc: got %q want %q", []string(e.CC), tc.want)
				}
			}
		})
	}
}

func TestFromRecordDecodesStringifiedContent(t *testing.T) {
	e, err := FromRecord(map[string]any{"event_id": NewID(), "kind": "user.message", "source": "claude-code", "ts_ms": int64(1), "content": `{"text":"hi"}`})
	if err != nil {
		t.Fatal(err)
	}

	if string(e.Content) != `{"text":"hi"}` {
		t.Fatalf("content must be the object, got %s", e.Content)
	}
}

func TestRecordRoundTrip(t *testing.T) {
	e := valid()
	e.TokensIn = 12
	m, err := e.Record()
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := m["seq"].(int64); !ok {
		t.Fatalf("seq must be int64 in the record, got %T", m["seq"])
	}

	if _, ok := m["blob_ref"]; ok {
		t.Fatal("zero optional fields must be omitted from the record")
	}

	back, err := FromRecord(m)
	if err != nil {
		t.Fatal(err)
	}

	if back.ID != e.ID || back.Kind != e.Kind || back.TokensIn != 12 || string(back.Content) != string(e.Content) {
		t.Fatalf("round trip mismatch: %+v vs %+v", back, e)
	}
}

// TestGoldenFiles pins the wire encoding: every file under testdata/events
// must validate and re-encode to itself (S1 seam).
func TestGoldenFiles(t *testing.T) {
	// Two goldens are work kinds: they validate once the work extension
	// (pkg/work) has registered them, as it does in every parley process.
	if err := RegisterKinds(KindRule{Kind: KindPostRequest}, KindRule{Kind: KindPostClaim}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ForgetKinds(KindPostRequest, KindPostClaim) })

	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "events", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no golden files: %v", err)
	}

	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}

			var e Event
			if err := json.Unmarshal(raw, &e); err != nil {
				t.Fatal(err)
			}

			if err := e.Validate(); err != nil {
				t.Fatalf("golden must validate: %v", err)
			}

			var want, got any
			_ = json.Unmarshal(raw, &want)
			re, _ := json.Marshal(e)
			_ = json.Unmarshal(re, &got)
			if !jsonEqual(want, got) {
				t.Fatalf("re-encoding drifted from golden:\n%s\n%s", raw, re)
			}
		})
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// A stored row's tags may be a list, a comma-separated string, or null; a
// reader never fails on the shape.
func TestTagsAcceptEveryStoredShape(t *testing.T) {
	for raw, want := range map[string][]string{
		`{"tags":["a","b"]}`: {"a", "b"},
		`{"tags":"a, b"}`:    {"a", "b"},
		`{"tags":"solo"}`:    {"solo"},
		`{"tags":null}`:      nil,
		`{"tags":42}`:        nil,
		`{}`:                 nil,
	} {
		var e Event
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}

		if fmt.Sprint([]string(e.Tags)) != fmt.Sprint(want) {
			t.Fatalf("%s: got %v want %v", raw, e.Tags, want)
		}
	}

	b, _ := json.Marshal(Event{Tags: Labels{"x"}})
	if !strings.Contains(string(b), `"tags":["x"]`) {
		t.Fatalf("written as a list: %s", b)
	}
}

// A key counts only as the contract writes it, alone or beside the right one.
func TestFromRecordReadsAKeyOnlyInItsOwnCase(t *testing.T) {
	row := func(more map[string]any) map[string]any {
		m := map[string]any{"event_id": "E", "kind": "post.comment"}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	e, err := FromRecord(row(map[string]any{"SESSION_ID": "s1", "Via": map[string]any{"host": "codex"}, "Identity": "bob", "extra": "kept out"}))
	if err != nil || e.SessionID != "" || e.Via != nil || e.Identity != "" {
		t.Errorf("other case only: %+v, %v", e, err)
	}

	e, err = FromRecord(row(map[string]any{"session_id": "s1", "Session_Id": "s2", "zession_id": "s3"}))
	if err != nil || e.SessionID != "s1" {
		t.Errorf("both: %+v, %v", e, err)
	}
}

// A post answers one post, whichever of the two keys names it. The parent of
// a row that is not a post is something else, and stays.
func TestFromRecordAPostAnswersOnePost(t *testing.T) {
	for _, c := range []struct{ kind, reply, parent, want string }{
		{"post.claim", "R", "", "R"},
		{"post.claim", "", "R", "R"},
		{"post.claim", "R", "Q", "R"},
		{"post.claim", "", "", ""},
		{"tool.result", "R", "T", "T"},
	} {
		m := map[string]any{"event_id": "E", "kind": c.kind}
		if c.reply != "" {
			m["reply_to"] = c.reply
		}
		if c.parent != "" {
			m["parent_event_id"] = c.parent
		}

		e, err := FromRecord(m)
		if err != nil || e.ParentID != c.want || e.ReplyTo != c.reply {
			t.Errorf("%+v: parent %q, reply %q, %v", c, e.ParentID, e.ReplyTo, err)
		}
	}
}

// Each key reads a value as the kind it holds, whatever form it comes in.
func TestFromRecordReadsAValueAsTheKindOfItsKey(t *testing.T) {
	for _, c := range []struct {
		key  string
		v    any
		want any
	}{
		{"identity", "alice", "alice"},
		{"identity", int64(5), "5"},
		{"identity", json.Number("9007199254740993"), "9007199254740993"},
		{"identity", json.Number("1.0"), "1"},
		{"identity", 1e21, "1e+21"},
		{"identity", 1.5, "1.5"},
		{"identity", true, "true"},
		{"identity", map[string]any{"b": int64(1), "a": "<"}, `{"a":"\u003c","b":1}`},
		{"identity", nil, ""},
		{"ts_ms", int64(1000), int64(1000)},
		{"ts_ms", "1000", int64(1000)},
		{"ts_ms", "9007199254740993", int64(9007199254740993)},
		{"ts_ms", float64(1000), int64(1000)},
		{"ts_ms", 1e21, int64(0)},
		{"ts_ms", 1.5, int64(0)},
		{"ts_ms", "1.5", int64(0)},
		{"ts_ms", "soon", int64(0)},
		{"ts_ms", true, int64(0)},
		{"ts_ms", nil, int64(0)},
		{"indexable", true, true},
		{"indexable", "true", true},
		{"indexable", false, false},
		{"indexable", "false", false},
		{"indexable", "1", false},
		{"indexable", int64(1), false},
		{"indexable", nil, false},
	} {
		e, err := FromRecord(map[string]any{"event_id": "E", "kind": "post.comment", c.key: c.v})
		if err != nil {
			t.Errorf("%s %v: %v", c.key, c.v, err)
			continue
		}

		if got := map[string]any{"identity": e.Identity, "ts_ms": e.TSMs, "indexable": e.Indexable}[c.key]; got != c.want {
			t.Errorf("%s %v (%T): %#v, want %#v", c.key, c.v, c.v, got, c.want)
		}
	}
}

// A stamp is text from the member, or the row has none. Another kind of
// value must not read as a row with no stamp, so the row does not decode; it
// answers its id, which is taken.
func TestFromRecordRefusesAStampThatIsNotText(t *testing.T) {
	for _, key := range []string{"_by", "_act"} {
		for _, v := range []any{int64(5), true, map[string]any{"a": "b"}, []any{"alice"}} {
			if e, err := FromRecord(map[string]any{"event_id": "E", "kind": "post.close", key: v}); !errors.Is(err, ErrBadRow) || !reflect.DeepEqual(e, Event{ID: "E"}) {
				t.Errorf("%s %v: %+v, %v", key, v, e, err)
			}
		}

		if e, err := FromRecord(map[string]any{"event_id": "E", key: nil}); err != nil || e.By != "" || e.Act != "" {
			t.Errorf("%s null: %+v, %v", key, e, err)
		}
	}
}

// A via that does not say in text who wrote the row names nobody. Its keys
// count only in their own case.
func TestViaNamesOnlyWhatItSaysInText(t *testing.T) {
	for _, c := range []struct {
		via  any
		want *Via
	}{
		{map[string]any{"host": "codex", "session": "s", "agent": "a"}, &Via{Host: "codex", Session: "s", Agent: "a"}},
		{`{"host":"codex","agent":"a"}`, &Via{Host: "codex", Agent: "a"}},
		{map[string]any{"host": "codex", "agent": nil}, &Via{Host: "codex"}},
		{map[string]any{"host": "codex", "agent": 5}, &Via{Host: ViaUnknown}},
		{`{"host":"codex","session":{"a":1},"agent":"a"}`, &Via{Host: ViaUnknown}},
		{map[string]any{"host": 5, "agent": "a"}, &Via{Host: ViaUnknown}},
		{map[string]any{"Host": "codex", "AGENT": "a"}, &Via{}},
		{nil, nil},
	} {
		e, err := FromRecord(map[string]any{"event_id": "E", "via": c.via})
		if err != nil || !reflect.DeepEqual(e.Via, c.want) {
			t.Errorf("%v: %+v, %v; want %+v", c.via, e.Via, err, c.want)
		}
	}
}

// A list key reads a list from the list or from its text. Another value is
// read as its text, and a list of something else names nothing.
func TestFromRecordReadsAListInOneWay(t *testing.T) {
	for _, c := range []struct {
		v    any
		want []string
	}{
		{[]any{"a", "b"}, []string{"a", "b"}},
		{`["a","b"]`, []string{"a", "b"}},
		{"a, b", []string{"a", "b"}},
		{[]any{int64(1), "a"}, nil},
		{`[1,"a"]`, nil},
		{map[string]any{"a": "x,y"}, nil},
		{`{"a":"x,y"}`, nil},
		{int64(5), []string{"5"}},
		{"5", []string{"5"}},
		{"[draft], b", []string{"[draft]", "b"}},
		{nil, nil},
	} {
		e, err := FromRecord(map[string]any{"event_id": "E", "cc": c.v, "tags": c.v})
		if err != nil || !slices.Equal(e.CC, c.want) || !slices.Equal(e.Tags, c.want) {
			t.Errorf("%v (%T): cc %q, tags %q, %v; want %q", c.v, c.v, e.CC, e.Tags, err, c.want)
		}
	}

	for _, c := range []struct {
		v    any
		want string
	}{{map[string]any{"text": "x"}, `{"text":"x"}`}, {`{"text":"x"}`, `{"text":"x"}`}, {int64(5), `"5"`}, {json.Number("1.0"), `"1"`}, {"5", `"5"`}, {true, `"true"`}, {nil, ""}} {
		if e, err := FromRecord(map[string]any{"event_id": "E", "content": c.v}); err != nil || string(e.Content) != c.want {
			t.Errorf("content %v (%T): %s, %v; want %s", c.v, c.v, e.Content, err, c.want)
		}
	}
}
