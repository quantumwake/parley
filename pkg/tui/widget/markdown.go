package widget

import (
	"regexp"
	"strings"
	"sync"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/ansi"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	xansi "github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// Markdown renders post bodies. Posts are markdown written by agents and
// people: headings, lists, tables and fenced code are the norm, and shown
// raw they are hard to read.
//
// A render is cached by (key, width): scrolling and re-drawing never
// render a post twice, and a resize renders each post once at the new
// width when it is next drawn. The zero value is not usable; NewMarkdown.
type Markdown struct {
	theme Theme

	mu        sync.Mutex
	renderers map[int]*glamour.TermRenderer
	cache     map[cacheKey][]string
}

type cacheKey struct {
	key   string
	width int
}

// NewMarkdown is a renderer for theme.
func NewMarkdown(theme Theme) *Markdown {
	return &Markdown{theme: theme, renderers: map[int]*glamour.TermRenderer{}, cache: map[cacheKey][]string{}}
}

// minWidth is the narrowest a body is wrapped to: narrower and tables
// and code blocks stop being readable at all.
const minWidth = 20

// Lines renders text at width and answers its lines. key identifies the
// text (a post's id); the same key at the same width is answered from the
// cache. A body glamour cannot render is shown as it was written, wrapped.
func (m *Markdown) Lines(key, text string, width int) []string {
	width = max(width, minWidth)
	m.mu.Lock()
	defer m.mu.Unlock()

	ck := cacheKey{key, width}
	if lines, ok := m.cache[ck]; ok && key != "" {
		return lines
	}

	lines := m.render(text, width)
	if key != "" {
		m.cache[ck] = lines
	}

	return lines
}

// Forget drops every cached render, for a theme or content change.
func (m *Markdown) Forget() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cache = map[cacheKey][]string{}
}

func (m *Markdown) render(text string, width int) []string {
	r := m.renderer(width)
	if r == nil {
		return plainLines(text, width)
	}

	// A tab is drawn as a jump to the next tab stop, which leaves what was
	// on screen before showing between the words: spaces only.
	out, err := r.Render(strings.ReplaceAll(text, "\t", "    "))
	if err != nil {
		return plainLines(text, width)
	}

	var lines []string
	for _, l := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		lines = append(lines, fit(trimPadding(l), width)...)
	}

	return trimBlank(lines)
}

// fit breaks a line wider than width: glamour wraps prose but not code,
// and a code line past the pane's edge would push the layout apart.
func fit(line string, width int) []string {
	if xansi.StringWidth(line) <= width {
		return []string{line}
	}

	return strings.Split(xansi.Hardwrap(line, width, true), "\n")
}

// padding is the run of styled spaces glamour pads every line with to the
// wrap width: a third of what it writes, and drawn as nothing.
var padding = regexp.MustCompile(`(?:\x1b\[[0-9;]*m| )+$`)

// trimPadding drops a line's trailing padding and closes its styling.
func trimPadding(line string) string {
	trimmed := padding.ReplaceAllString(line, "")
	if trimmed == line || !strings.Contains(trimmed, "\x1b[") {
		return trimmed
	}

	return trimmed + "\x1b[0m"
}

// renderer is glamour's renderer for one width, made once.
func (m *Markdown) renderer(width int) *glamour.TermRenderer {
	if r, ok := m.renderers[width]; ok {
		return r
	}

	profile := lipgloss.ColorProfile()
	if !m.theme.Color {
		profile = termenv.Ascii
	}

	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(bodyStyle(m.theme)),
		glamour.WithColorProfile(profile),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return nil
	}

	m.renderers[width] = r
	return r
}

// bodyStyle is glamour's style for the theme with the page margins taken
// off: a post sits inside a card that already indents it, and a blank line
// above and below every post wastes a tenth of a small terminal.
func bodyStyle(t Theme) ansi.StyleConfig {
	s := styles.NoTTYStyleConfig
	switch {
	case t.Color && t.Dark:
		s = styles.DarkStyleConfig
	case t.Color:
		s = styles.LightStyleConfig
	}

	zero := uint(0)
	s.Document.Margin = &zero
	s.Document.BlockPrefix, s.Document.BlockSuffix = "", ""
	return s
}

// trimBlank drops the blank lines glamour leaves at either end. A line of
// spaces and escape codes is blank too.
func trimBlank(lines []string) []string {
	blank := func(s string) bool { return strings.TrimSpace(xansi.Strip(s)) == "" }
	for len(lines) > 0 && blank(lines[0]) {
		lines = lines[1:]
	}

	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}

	return lines
}

// plainLines is text wrapped to width with no markdown, the fallback.
func plainLines(text string, width int) []string {
	return strings.Split(xansi.Wrap(strings.ReplaceAll(text, "\t", "    "), width, ""), "\n")
}
