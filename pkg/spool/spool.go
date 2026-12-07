// Package spool is the S3 seam: the plugin's local, append-only buffer
// between capture and delivery. One JSONL file per session holds events
// in arrival order; a sidecar holds the byte offset of the last line the
// push acknowledged. Several processes append to one session (each hook
// is its own process, the tailer is another), which O_APPEND single-write
// lines make safe; exactly one push process reads and acks.
package spool

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/quantumwake/parley/pkg/event"
)

// Session names one spool.
type Session struct {
	Dir string // spool directory
	ID  string // client session id
}

// Path is the JSONL file; AckPath the offset sidecar.
func (s Session) Path() string    { return filepath.Join(s.Dir, safe(s.ID)+".jsonl") }
func (s Session) AckPath() string { return filepath.Join(s.Dir, safe(s.ID)+".ack") }

// BadPath is the quarantine sidecar: one JSON line per spool line the
// push could not parse and stepped past.
func (s Session) BadPath() string { return filepath.Join(s.Dir, safe(s.ID)+".bad") }

// Append validates and writes one event as one line, fsyncing when sync
// is set (the plugin sets it for session.end).
func (s Session) Append(e event.Event, sync bool) error {
	if err := e.Validate(); err != nil {
		return err
	}

	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}

	line, err := json.Marshal(e)
	if err != nil {
		return err
	}

	f, err := os.OpenFile(s.Path(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	defer f.Close()
	line = append(line, '\n')
	if n, err := writeLine(f, line); err != nil {
		// A short write (a full disk) leaves part of a line, and the next
		// append would run on from it. End the fragment here, so it spoils
		// only its own line; Read reports it and the push steps past it.
		if n > 0 && n < len(line) {
			_, _ = f.Write([]byte{'\n'})
		}

		return err
	}

	if sync {
		return f.Sync()
	}

	return nil
}

// writeLine is the one write of a line; tests make it fail part way.
var writeLine = func(f *os.File, b []byte) (int, error) { return f.Write(b) }

// Entry is one spooled event and the offset just past its line.
type Entry struct {
	Event event.Event
	Index int64 // zero-based line number; the push uses it as seq
	Next  int64 // byte offset after this line; pass to Ack
}

// BadLine is a spool line that does not parse: torn by a short write, or
// written by something other than Append. Next is where reading resumes:
// past the line, or at a complete event the torn bytes ran into, which
// Read yields next.
type BadLine struct {
	Path  string
	Start int64  // byte offset of the line
	Next  int64  // byte offset to resume from
	Line  []byte // the bytes that did not parse
	Err   error
}

func (b *BadLine) Error() string {
	return fmt.Sprintf("spool: %s at %d: %v", b.Path, b.Next, b.Err)
}

func (b *BadLine) Unwrap() error { return b.Err }

// Read yields entries starting at byte offset from (0 = the beginning). A
// trailing partial line (a writer mid-append) ends the iteration without
// error; the next Read picks it up once complete. A line that does not
// parse is yielded as a *BadLine error, and reading goes on after it.
func (s Session) Read(from int64) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		f, err := os.Open(s.Path())
		if errors.Is(err, os.ErrNotExist) {
			return
		}

		if err != nil {
			yield(Entry{}, err)
			return
		}

		defer f.Close()
		id := identify(f)
		idx := lineIndex(s.Path(), id, from)
		if _, err := f.Seek(from, io.SeekStart); err != nil {
			yield(Entry{}, err)
			return
		}

		r := bufio.NewReaderSize(f, 64<<10) // ReadBytes still returns longer lines whole
		off := from
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				markLines(s.Path(), id, off, idx)
				return // EOF or a partial trailing line: stop here
			}

			start := off
			off += int64(len(line))
			var e event.Event
			if jerr := json.Unmarshal(line, &e); jerr != nil {
				bad := &BadLine{Path: s.Path(), Start: start, Next: off, Line: line, Err: jerr}
				at, rest, ok := runOn(line)
				if ok {
					bad.Next, bad.Line, e = start+int64(at), line[:at], rest
				}

				if !yield(Entry{}, bad) {
					return
				}

				if !ok {
					idx++
					continue
				}
			}

			if !yield(Entry{Event: e, Index: idx, Next: off}, nil) {
				return
			}

			idx++
		}
	}
}

// eventStart is how every line Append writes begins: event_id is the
// first field of event.Event.
var eventStart = []byte(`{"event_id":`)

// runOn finds a complete, valid event that a torn line ran into: the
// earliest eventStart after the line's own whose bytes to the end of the
// line parse. at is its offset in line.
func runOn(line []byte) (at int, e event.Event, ok bool) {
	for i := 1; i < len(line); i++ {
		j := bytes.Index(line[i:], eventStart)
		if j < 0 {
			return 0, event.Event{}, false
		}

		i += j
		var cand event.Event
		if json.Unmarshal(line[i:], &cand) == nil && cand.Validate() == nil {
			return i, cand, true
		}
	}

	return 0, event.Event{}, false
}

// Quarantine records a line the push stepped past in the BadPath sidecar,
// so nothing is lost: the spool itself is never edited. line_b64 holds the
// exact bytes (line is the same text for reading, with any broken UTF-8
// replaced). A line already recorded, by its start offset, is not
// recorded again, so a restarted push does not repeat it: added is false.
func (s Session) Quarantine(b *BadLine) (added bool, err error) {
	if s.quarantined(b.Start) {
		return false, nil
	}

	rec, err := json.Marshal(map[string]any{
		"start": b.Start, "next": b.Next, "error": b.Err.Error(),
		"line": string(b.Line), "line_b64": base64.StdEncoding.EncodeToString(b.Line),
	})
	if err != nil {
		return false, err
	}

	f, err := os.OpenFile(s.BadPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return false, err
	}

	defer f.Close()
	if _, err := f.Write(append(rec, '\n')); err != nil {
		return false, err
	}

	return true, nil
}

// quarantined says the sidecar already records a line starting at start.
func (s Session) quarantined(start int64) bool {
	f, err := os.Open(s.BadPath())
	if err != nil {
		return false
	}

	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	for sc.Scan() {
		var rec struct {
			Start *int64 `json:"start"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Start != nil && *rec.Start == start {
			return true
		}
	}

	return false
}

// Ack records that everything before offset has been delivered.
func (s Session) Ack(offset int64) error {
	tmp := s.AckPath() + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(offset, 10)), 0o600); err != nil {
		return err
	}

	return os.Rename(tmp, s.AckPath())
}

// AckOffset is the last acknowledged offset (0 when none).
func (s Session) AckOffset() int64 {
	b, err := os.ReadFile(s.AckPath())
	if err != nil {
		return 0
	}

	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

// lineMarks remembers, per spool file, how many complete lines come
// before the furthest offset a Read reached, so the next Read counts only
// the lines after it. Counting from the start on every Read made each
// poll cost the whole spool: the push polls every 250 ms, and a 136 MB
// spool kept a daemon above one core (a review).
var lineMarks sync.Map // path → lineMark

type lineMark struct {
	file fileID // the file counted; a replaced file counts afresh
	off  int64
	n    int64
}

// fileID tells one spool file from another at the same path. The inode
// alone cannot: Linux hands a freed inode straight back, so a spool
// removed and recreated can look like the same file (a review).
// The first bytes hold the first record's event_id, a ULID, which a new
// file does not share.
type fileID struct {
	info os.FileInfo
	head string
}

const headBytes = 64

func identify(f *os.File) fileID {
	info, err := f.Stat()
	if err != nil {
		return fileID{}
	}

	b := make([]byte, headBytes)
	n, _ := f.ReadAt(b, 0)
	return fileID{info: info, head: string(b[:n])}
}

// same is a file this mark may count from: the same inode and the same
// first bytes.
func (m lineMark) same(id fileID) bool {
	return m.file.info != nil && id.info != nil && os.SameFile(m.file.info, id.info) && m.file.head == id.head
}

func markLines(path string, id fileID, off, n int64) {
	if id.info == nil {
		return
	}

	if v, ok := lineMarks.Load(path); ok {
		if m := v.(lineMark); m.same(id) && m.off >= off {
			return
		}
	}

	lineMarks.Store(path, lineMark{file: id, off: off, n: n})
}

// lineIndex counts complete lines before byte offset from, so Index is
// stable across reads that start mid-file. It starts from the furthest
// mark at or before from.
func lineIndex(path string, id fileID, from int64) int64 {
	if from == 0 {
		return 0
	}

	start, n := int64(0), int64(0)
	if v, ok := lineMarks.Load(path); ok {
		if m := v.(lineMark); m.same(id) && m.off <= from {
			start, n = m.off, m.n
		}
	}

	if start < from {
		f, err := os.Open(path)
		if err != nil {
			return 0
		}

		defer f.Close()
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return 0
		}

		n += countLines(io.LimitReader(f, from-start))
	}

	markLines(path, id, from, n)
	return n
}

// countLines counts newlines without allocating per line.
func countLines(r io.Reader) int64 {
	buf := make([]byte, 64<<10)
	var n int64
	for {
		k, err := r.Read(buf)
		n += int64(bytes.Count(buf[:k], []byte{'\n'}))
		if err != nil {
			return n
		}
	}
}

func safe(id string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}

		return '_'
	}, id)
}
