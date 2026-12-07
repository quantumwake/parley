package termui

import (
	"bytes"
	"strings"
	"testing"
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
