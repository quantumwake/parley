package spool

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quantumwake/parley/pkg/event"
)

func ev(kind event.Kind) event.Event {
	return event.Event{ID: event.NewID(), TSMs: time.Now().UnixMilli(), SessionID: "s", Source: event.SourceClaudeCode,
		Kind: kind, Identity: "t", Content: json.RawMessage(`{"x":1}`)}
}

func TestAppendReadAck(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "sess/1"}
	for i := 0; i < 3; i++ {
		if err := s.Append(ev(event.KindUserMessage), i == 2); err != nil {
			t.Fatal(err)
		}
	}

	var got []Entry
	for e, err := range s.Read(0) {
		if err != nil {
			t.Fatal(err)
		}

		got = append(got, e)
	}

	if len(got) != 3 || got[0].Index != 0 || got[2].Index != 2 {
		t.Fatalf("read: %+v", got)
	}

	if err := s.Ack(got[1].Next); err != nil {
		t.Fatal(err)
	}

	var rest []Entry
	for e, err := range s.Read(s.AckOffset()) {
		if err != nil {
			t.Fatal(err)
		}

		rest = append(rest, e)
	}

	if len(rest) != 1 || rest[0].Index != 2 || rest[0].Event.ID != got[2].Event.ID {
		t.Fatalf("resume after ack: %+v", rest)
	}
}

func TestPartialTrailingLineIsSkipped(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "p"}
	_ = s.Append(ev(event.KindUserMessage), false)
	f, _ := os.OpenFile(s.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"event_id":"partial`)
	f.Close()
	n := 0
	for _, err := range s.Read(0) {
		if err != nil {
			t.Fatal(err)
		}

		n++
	}

	if n != 1 {
		t.Fatalf("want 1 complete line, got %d", n)
	}
}

func TestInvalidEventRefused(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "v"}
	if err := s.Append(event.Event{}, false); err == nil {
		t.Fatal("invalid event must be refused")
	}
}

func appendRaw(t *testing.T, s Session, b string) {
	t.Helper()
	f, err := os.OpenFile(s.Path(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close()
	if _, err := f.WriteString(b); err != nil {
		t.Fatal(err)
	}
}

type readItem struct {
	e   Entry
	bad *BadLine
}

func readAll(t *testing.T, s Session, from int64) []readItem {
	t.Helper()
	var out []readItem
	for e, err := range s.Read(from) {
		if err != nil {
			bad, ok := err.(*BadLine)
			if !ok {
				t.Fatalf("read error is not a *BadLine: %v", err)
			}

			out = append(out, readItem{bad: bad})
			continue
		}

		out = append(out, readItem{e: e})
	}

	return out
}

// A line that does not parse is reported with where to resume, and the
// lines after it are still read.
func TestReadReportsABadLineAndGoesOn(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	first, last := ev(event.KindUserMessage), ev(event.KindAssistantText)
	if err := s.Append(first, false); err != nil {
		t.Fatal(err)
	}

	before, _ := os.Stat(s.Path())
	appendRaw(t, s, "not json at all\n")
	if err := s.Append(last, false); err != nil {
		t.Fatal(err)
	}

	got := readAll(t, s, 0)
	if len(got) != 3 || got[0].e.Event.ID != first.ID || got[1].bad == nil || got[2].e.Event.ID != last.ID {
		t.Fatalf("read: %+v", got)
	}

	bad := got[1].bad
	if bad.Start != before.Size() || bad.Next != before.Size()+int64(len("not json at all\n")) || string(bad.Line) != "not json at all\n" {
		t.Fatalf("bad line: start %d next %d line %q (first line ends at %d)", bad.Start, bad.Next, bad.Line, before.Size())
	}

	if got[2].e.Index != 2 {
		t.Fatalf("the line after a bad one keeps its line number: index %d", got[2].e.Index)
	}

	if again := readAll(t, s, bad.Next); len(again) != 1 || again[0].e.Event.ID != last.ID {
		t.Fatalf("reading from the bad line's Next: %+v", again)
	}
}

// A torn line that the next record ran into (no newline between them)
// gives up only the torn bytes: the complete record is read, and reading
// from the bad line's Next starts at it.
func TestReadRecoversARecordATornLineRanInto(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	first, after := ev(event.KindUserMessage), ev(event.KindAssistantText)
	if err := s.Append(first, false); err != nil {
		t.Fatal(err)
	}

	before, _ := os.Stat(s.Path())
	torn := `{"event_id":"01M3ZQDKV6BHWB7QNDNEGS1ZBF","kind":"tool.result","content":{"text":"…api/v1/age`
	appendRaw(t, s, torn)
	if err := s.Append(after, false); err != nil {
		t.Fatal(err)
	}

	got := readAll(t, s, 0)
	if len(got) != 3 || got[1].bad == nil || got[2].e.Event.ID != after.ID {
		t.Fatalf("read: %+v", got)
	}

	bad := got[1].bad
	if string(bad.Line) != torn || bad.Next != before.Size()+int64(len(torn)) {
		t.Fatalf("bad line: next %d line %q", bad.Next, bad.Line)
	}

	end, _ := os.Stat(s.Path())
	if got[2].e.Next != end.Size() {
		t.Fatalf("recovered record ends at %d, file at %d", got[2].e.Next, end.Size())
	}

	if again := readAll(t, s, bad.Next); len(again) != 1 || again[0].e.Event.ID != after.ID {
		t.Fatalf("reading from the bad line's Next: %+v", again)
	}
}

// A torn line with no complete, valid record after its start is skipped
// whole: a cut-off record, or JSON that is not an event.
func TestReadDoesNotRecoverAPartialRecord(t *testing.T) {
	for _, line := range []string{
		`{"event_id":"a","kind":"tool.re{"event_id":"b","kin`,
		`{"event_id":"a","kind":"tool.re{"event_id":"b"}`,
	} {
		s := Session{Dir: t.TempDir(), ID: "s"}
		appendRaw(t, s, line+"\n")
		got := readAll(t, s, 0)
		if len(got) != 1 || got[0].bad == nil || got[0].bad.Next != int64(len(line))+1 {
			t.Fatalf("%s: read %+v", line, got)
		}
	}
}

// A write cut short (a full disk) ends its fragment with a newline, so the
// next append starts a line of its own.
func TestAShortWriteSpoilsOnlyItsOwnLine(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	prev := writeLine
	writeLine = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, errors.New("no space left on device")
	}
	if err := s.Append(ev(event.KindAssistantText), false); err == nil {
		t.Fatal("a short write must fail the append")
	}

	writeLine = prev
	next := ev(event.KindUserMessage)
	if err := s.Append(next, false); err != nil {
		t.Fatal(err)
	}

	got := readAll(t, s, 0)
	if len(got) != 2 || got[0].bad == nil || got[1].e.Event.ID != next.ID {
		t.Fatalf("read: %+v", got)
	}

	// The fragment is a line of its own, not run into the next record.
	if line := got[0].bad.Line; len(line) == 0 || line[len(line)-1] != '\n' || got[1].e.Index != 1 {
		t.Fatalf("fragment %q, next record at line %d", line, got[1].e.Index)
	}
}

func TestQuarantineKeepsTheBytes(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	torn := []byte("torn \xe2\x82") // cut inside a multi-byte character (€ is e2 82 ac)
	bad := &BadLine{Path: s.Path(), Start: 10, Next: 20, Line: torn, Err: errors.New("boom")}
	if added, err := s.Quarantine(bad); err != nil || !added {
		t.Fatalf("added %v, err %v", added, err)
	}

	b, err := os.ReadFile(s.BadPath())
	if err != nil {
		t.Fatal(err)
	}

	var rec map[string]any
	if err := json.Unmarshal(b, &rec); err != nil {
		t.Fatal(err)
	}

	if rec["start"] != float64(10) || rec["next"] != float64(20) || rec["error"] != "boom" {
		t.Fatalf("quarantine record: %s", b)
	}

	raw, err := base64.StdEncoding.DecodeString(rec["line_b64"].(string))
	if err != nil || !bytes.Equal(raw, torn) {
		t.Fatalf("line_b64 %q, want the exact bytes %q", raw, torn)
	}

	if !strings.HasPrefix(rec["line"].(string), "torn ") {
		t.Fatalf("line %q", rec["line"])
	}
}

// A line is quarantined once, by its start offset: a restarted push that
// meets it again adds nothing.
func TestQuarantineRecordsALineOnce(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	first := &BadLine{Path: s.Path(), Start: 10, Next: 20, Line: []byte("a"), Err: errors.New("x")}
	other := &BadLine{Path: s.Path(), Start: 30, Next: 40, Line: []byte("b"), Err: errors.New("y")}
	for i, c := range []struct {
		bad  *BadLine
		want bool
	}{{first, true}, {first, false}, {other, true}, {first, false}, {other, false}} {
		added, err := s.Quarantine(c.bad)
		if err != nil || added != c.want {
			t.Fatalf("call %d (start %d): added %v, err %v; want %v", i, c.bad.Start, added, err, c.want)
		}
	}

	b, _ := os.ReadFile(s.BadPath())
	if n := bytes.Count(b, []byte{'\n'}); n != 2 {
		t.Fatalf("sidecar holds %d records, want 2:\n%s", n, b)
	}
}

// Index is the line number whatever offset a Read starts from, before,
// at or after the line counts a previous Read remembered.
func TestIndexStaysRightAcrossReads(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	var nexts []int64
	for i := 0; i < 6; i++ {
		if err := s.Append(ev(event.KindUserMessage), false); err != nil {
			t.Fatal(err)
		}

		st, _ := os.Stat(s.Path())
		nexts = append(nexts, st.Size())
	}

	for _, from := range []int{5, 2, 4, 0, 3, 1} { // line i starts at nexts[i-1]
		off := int64(0)
		if from > 0 {
			off = nexts[from-1]
		}

		i := int64(from)
		for e, err := range s.Read(off) {
			if err != nil {
				t.Fatal(err)
			}

			if e.Index != i {
				t.Fatalf("read from line %d: entry index %d, want %d", from, e.Index, i)
			}

			i++
		}

		if i != 6 {
			t.Fatalf("read from line %d ended at %d", from, i)
		}
	}

	// A file replaced at the same path is counted afresh.
	if err := os.Remove(s.Path()); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		if err := s.Append(ev(event.KindUserMessage), false); err != nil {
			t.Fatal(err)
		}
	}

	for e, err := range s.Read(mustNext(t, s, 0)) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Index != 1 {
			t.Fatalf("replaced file, read from line 1: index %d", e.Index)
		}
	}
}

func mustNext(t *testing.T, s Session, line int) int64 {
	t.Helper()
	for e, err := range s.Read(0) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Index == int64(line) {
			return e.Next
		}
	}

	t.Fatalf("no line %d", line)
	return 0
}

// BenchmarkReadAtTheEnd is the push's idle poll on a large spool: a Read
// from the end, which finds nothing new.
func BenchmarkReadAtTheEnd(b *testing.B) {
	s := Session{Dir: b.TempDir(), ID: "s"}
	big := ev(event.KindUserMessage)
	big.Content = json.RawMessage(`{"text":"` + strings.Repeat("x", 4096) + `"}`)
	for i := 0; i < 20000; i++ { // about 80 MB
		big.ID = event.NewID()
		if err := s.Append(big, false); err != nil {
			b.Fatal(err)
		}
	}

	st, _ := os.Stat(s.Path())
	for range s.Read(0) {
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for range s.Read(st.Size()) {
		}
	}
}

// A Read after a previous one counts only the lines past where that one
// stopped: the bytes before it are not read again. Rewriting them in
// place after the head (same file, no newlines) shows it: a recount would
// see fewer lines.
func TestAReadCountsOnlyThePastTheLastRead(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	for i := 0; i < 3; i++ {
		if err := s.Append(ev(event.KindUserMessage), false); err != nil {
			t.Fatal(err)
		}
	}

	st, _ := os.Stat(s.Path())
	mark := st.Size()
	for range s.Read(0) {
	}

	f, err := os.OpenFile(s.Path(), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.WriteAt([]byte(strings.Repeat("x", int(mark)-headBytes)), headBytes); err != nil { // the head stays: it identifies the file
		t.Fatal(err)
	}
	f.Close()

	last := ev(event.KindUserMessage)
	if err := s.Append(last, false); err != nil {
		t.Fatal(err)
	}

	n := 0
	for e, err := range s.Read(mark) {
		if err != nil {
			t.Fatal(err)
		}

		n++
		if e.Event.ID != last.ID || e.Index != 3 {
			t.Fatalf("entry %s at index %d, want %s at 3 (counted from the mark)", e.Event.ID, e.Index, last.ID)
		}
	}

	if n != 1 {
		t.Fatalf("read %d entries", n)
	}
}

func evSized(n int) event.Event {
	e := ev(event.KindUserMessage)
	e.Content = json.RawMessage(`{"text":"` + strings.Repeat("y", n) + `"}`)
	return e
}

func lineStarts(t *testing.T, s Session) []int64 {
	t.Helper()
	starts := []int64{0}
	for e, err := range s.Read(0) {
		if err != nil {
			t.Fatal(err)
		}

		starts = append(starts, e.Next)
	}

	return starts
}

func overwrite(t *testing.T, s Session, upto int64) {
	t.Helper()
	f, err := os.OpenFile(s.Path(), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	defer f.Close()
	if _, err := f.WriteAt([]byte(strings.Repeat("x", int(upto)-headBytes)), headBytes); err != nil { // the head stays: it identifies the file
		t.Fatal(err)
	}
}

// Counts remembered for one file are not used for another at the same
// path, in either direction: a larger replacement is not counted from the
// old file's mark, and a smaller one still gets marks of its own.
func TestAReplacedSpoolIsCountedAfresh(t *testing.T) {
	t.Run("larger", func(t *testing.T) {
		s := Session{Dir: t.TempDir(), ID: "s"}
		for i := 0; i < 6; i++ {
			_ = s.Append(evSized(10), false)
		}
		for range s.Read(0) {
		}

		_ = os.Remove(s.Path())
		for i := 0; i < 8; i++ {
			_ = s.Append(evSized(400), false) // lines far longer: the old mark falls mid-line
		}

		b, _ := os.ReadFile(s.Path()) // offsets from the bytes: a Read here would re-mark the file
		from := int64(0)
		for i, lines := 0, 0; lines < 7; i++ {
			if b[i] == '\n' {
				lines++
				from = int64(i + 1)
			}
		}

		for e, err := range s.Read(from) {
			if err != nil {
				t.Fatal(err)
			}

			if e.Index != 7 {
				t.Fatalf("index %d, want 7", e.Index)
			}
		}
	})

	t.Run("smaller", func(t *testing.T) {
		s := Session{Dir: t.TempDir(), ID: "s"}
		for i := 0; i < 6; i++ {
			_ = s.Append(evSized(400), false)
		}
		for range s.Read(0) {
		}

		_ = os.Remove(s.Path())
		for i := 0; i < 2; i++ {
			_ = s.Append(evSized(10), false)
		}

		end := lineStarts(t, s)[2] // reads the new file to its end, marking it
		overwrite(t, s, end)
		last := evSized(10)
		_ = s.Append(last, false)
		for e, err := range s.Read(end) {
			if err != nil {
				t.Fatal(err)
			}

			if e.Event.ID != last.ID || e.Index != 2 {
				t.Fatalf("index %d, want 2 counted from the new file's mark", e.Index)
			}
		}
	})
}

// A reader that stops early (the push does, when it opens the namespace)
// still leaves the count at its start for the next Read from there.
func TestAReadThatStopsEarlyStillMarksItsStart(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	for i := 0; i < 4; i++ {
		_ = s.Append(evSized(10), false)
	}

	starts := []int64{0}
	for e, err := range s.Read(0) {
		if err != nil {
			t.Fatal(err)
		}

		starts = append(starts, e.Next)
		break // stops early: no mark at the end
	}

	from := starts[1]
	for range s.Read(from) {
		break
	}

	overwrite(t, s, from)
	for e, err := range s.Read(from) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Index != 1 {
			t.Fatalf("index %d, want 1 counted from the early reader's mark", e.Index)
		}

		break
	}
}

// A file whose first bytes changed is another file, even at the same
// inode (Linux reuses a freed inode at once).
func TestAMarkNeedsTheSameFirstBytes(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	for i := 0; i < 3; i++ {
		_ = s.Append(evSized(10), false)
	}

	st, _ := os.Stat(s.Path())
	mark := st.Size()
	for range s.Read(0) {
	}

	// Same inode, new first record id: the file it was is gone.
	f, err := os.OpenFile(s.Path(), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := f.WriteAt([]byte(`{"event_id":"`+event.NewID()+`"`), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
	overwriteLines := func() { // drop the newlines before the mark, after the head
		f, _ := os.OpenFile(s.Path(), os.O_WRONLY, 0)
		defer f.Close()
		_, _ = f.WriteAt([]byte(strings.Repeat("x", int(mark)-headBytes)), headBytes)
	}
	overwriteLines()
	last := evSized(10)
	_ = s.Append(last, false)
	for e, err := range s.Read(mark) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Event.ID != last.ID || e.Index != 0 {
			t.Fatalf("index %d, want 0: a file with other first bytes is counted afresh", e.Index)
		}
	}
}

// A replacement that starts with the same bytes (a copy put in place) is
// still another file: its own inode.
func TestAMarkNeedsTheSameInode(t *testing.T) {
	s := Session{Dir: t.TempDir(), ID: "s"}
	for i := 0; i < 3; i++ {
		_ = s.Append(evSized(10), false)
	}

	st, _ := os.Stat(s.Path())
	mark := st.Size()
	for range s.Read(0) {
	}

	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}

	copy(b[headBytes:], strings.Repeat("x", int(mark)-headBytes)) // same head, no newlines before the mark
	tmp := s.Path() + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(tmp, s.Path()); err != nil {
		t.Fatal(err)
	}

	last := evSized(10)
	_ = s.Append(last, false)
	for e, err := range s.Read(mark) {
		if err != nil {
			t.Fatal(err)
		}

		if e.Event.ID != last.ID || e.Index != 0 {
			t.Fatalf("index %d, want 0: a file put in place is counted afresh", e.Index)
		}
	}
}
