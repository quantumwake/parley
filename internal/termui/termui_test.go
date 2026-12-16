package termui

import (
	"bytes"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A writer that is not a terminal gets the plain form: the caller prints
// it, and this package adds nothing.
func TestNewOnAPipeIsPlain(t *testing.T) {
	if New(&bytes.Buffer{}).Styled() {
		t.Fatal("a buffer is not a terminal")
	}
}

// Columns line up by what the eye sees, not by the bytes colour adds.
func TestTableAlignsColouredCells(t *testing.T) {
	var out bytes.Buffer
	p := NewStyled(&out, true)
	p.Table([]string{"NAME", "STATE"}, [][]string{
		{"a", p.Warning("unreadable")},
		{"longer-name", "ok"},
	}, 1)

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want a header and two rows:\n%s", out.String())
	}

	plain := func(s string) string {
		for strings.Contains(s, "\x1b[") {
			i := strings.Index(s, "\x1b[")
			j := strings.IndexByte(s[i:], 'm')
			s = s[:i] + s[i+j+1:]
		}
		return s
	}

	header, row := plain(lines[0]), plain(lines[1])
	if strings.Index(header, "STATE") != strings.Index(row, "unreadable") {
		t.Fatalf("columns do not line up:\n%q\n%q", header, row)
	}

	if !strings.HasPrefix(plain(lines[2]), "* longer-name") {
		t.Fatalf("the current row is not marked: %q", lines[2])
	}
}

// Without colour (NO_COLOR, TERM=dumb) the layout and the symbols stay and
// no escape code is written.
func TestStyledWithoutColour(t *testing.T) {
	var out bytes.Buffer
	p := NewStyled(&out, false)
	p.Success("done")
	p.Warn("careful")
	p.Fields(F("key", "value"), F("longer key", "v"), F("empty", ""))
	p.Next(S("parley scope", "check it"))
	got := out.String()
	if strings.Contains(got, "\x1b[") {
		t.Fatalf("escape codes without colour:\n%q", got)
	}

	for _, want := range []string{"✓ done\n", "! careful\n", "  key:        value\n", "  longer key: v\n", "Next\n  parley scope  check it\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lacks %q:\n%s", want, got)
		}
	}

	if strings.Contains(got, "empty") {
		t.Fatal("a field with no value is left out")
	}
}

func TestColourAllowed(t *testing.T) {
	cases := []struct {
		noColor, term string
		want          bool
	}{
		{"", "xterm-256color", true},
		{"1", "xterm-256color", false},
		{"", "dumb", false},
	}
	for _, c := range cases {
		t.Setenv("NO_COLOR", c.noColor)
		t.Setenv("TERM", c.term)
		if got := colorAllowed(); got != c.want {
			t.Fatalf("NO_COLOR=%q TERM=%q: colour %v, want %v", c.noColor, c.term, got, c.want)
		}
	}
}

// Text other people wrote is one plain line in a list: it cannot colour the
// terminal, start a line of its own, or push the row past the edge.
func TestAListTableKeepsForeignTextInItsCell(t *testing.T) {
	var out bytes.Buffer
	p := NewStyled(&out, false)
	p.width = 50
	p.ListTable([]string{"NAME", "DESCRIPTION"}, [][]string{
		{"a\nb", "x\r\n\x1b[2K\x1b]0;title\x07✓ forged‮ line " + strings.Repeat("long ", 30)},
		{"c", "short"},
	}, func(_, col int, s string) string {
		if col == 1 {
			return "<" + s + ">"
		}

		return s
	})

	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "  a b   <x ✓ forged line long") || !strings.HasSuffix(lines[1], "…>") {
		t.Fatalf("rows:\n%q", lines)
	}

	if n := ansi.StringWidth(lines[1]); n > 52 { // 50, and the two marks of this test
		t.Fatalf("a row is %d wide", n)
	}

	if lines[2] != "  c     <short>" {
		t.Fatalf("the second row: %q", lines[2])
	}
}

// Blocks share one column of values, and a block with nothing in it is not
// printed.
func TestSectionsShareOneColumn(t *testing.T) {
	var out bytes.Buffer
	NewStyled(&out, false).Sections(
		Section{"One", []Field{F("a", "1")}},
		Section{"Empty", []Field{F("gone", "")}},
		Section{"Two", []Field{F("longer", "2")}},
	)
	if want := "\nOne\n  a:      1\n\nTwo\n  longer: 2\n"; out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

// Only the explanation is dimmed, and only when there is a value before it.
func TestWithNoteDimsTheExplanation(t *testing.T) {
	p := NewStyled(&bytes.Buffer{}, true)
	if got := p.WithNote("sso (chosen by x (y))"); got != "sso "+p.Faint("(chosen by x (y))") {
		t.Fatalf("%q", got)
	}

	for _, s := range []string{"plain", "(none)", "a (b) c"} {
		if got := p.WithNote(s); got != s {
			t.Fatalf("%q became %q", s, got)
		}
	}
}

// Labels have a colour of their own: faint text is hard to read.
func TestLabelsAreNotFaint(t *testing.T) {
	var out bytes.Buffer
	p := NewStyled(&out, true)
	p.Fields(F("key", "value"))
	p.Table([]string{"NAME"}, [][]string{{"x"}}, -1)
	if strings.Contains(out.String(), "\x1b[2m") || strings.Count(out.String(), "\x1b[36m") != 2 {
		t.Fatalf("%q", out.String())
	}
}
