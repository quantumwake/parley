package gate

// shell.go reads a shell command line into its simple commands. It is not a
// shell: it knows enough of POSIX sh and bash to find every command that a
// line can start, and it refuses (an error) what it cannot read. The gate
// denies a line that it cannot read.
//
// What it finds:
//   - the commands of a list: ;  &&  ||  &  |  |&  and new lines
//   - the commands in ( ), { }, if/while/for bodies and in process
//     substitution <( ) >( )
//   - every word of a command: a ( after its first word does not end it. The
//     shell gives the words after the ) to the same program
//   - the commands in a command substitution $( ) or ` `, also inside
//     double quotes and in a here-document that is not quoted
//   - the here-documents and here-strings of a command, so that
//     `bash <<EOF` can be read as a script (see expand.go)
//
// What a word is: the text after quote removal. A word that holds an
// expansion ($x, ${x}, $(...), `...`, $((...))) is dynamic: its text is not
// known before the shell runs it.
//
// Agents run zsh too, and zsh has forms that make several words inside double
// quotes: "$a[@]", "$=x", "${=x}", "${(f)x}". So only the expansions that are
// known to stay one word there count as one (oneWord).

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// maxDepth is how deep substitutions and `bash -c` scripts may nest. A deeper
// line is refused; nobody writes one by hand.
const maxDepth = 16

// errUnreadable is the root of every error of the reader.
var errUnreadable = errors.New("the gate cannot read this command")

func unreadable(why string) error {
	return fmt.Errorf("%w: %s", errUnreadable, why)
}

// Word is one word of a command after quote removal.
type Word struct {
	Text    string
	Dynamic bool   // the text holds an expansion; the shell decides it
	DynName bool   // an expansion stands before the first =, so it can make a flag's name
	Splits  bool   // the shell can make several words of it: an expansion with no quotes, "$@", "$a[@]" in zsh, a brace
	Quoted  bool   // a part of it was quoted or is an expansion, so it is no keyword
	Lead    string // of a dynamic word: the text before its first expansion, which the shell does not change
	Tail    string // of a dynamic word: the text after its last expansion
	Sub     string // of a word with one expansion that is a $( ): what stands inside
}

// rawSeg is one simple command as the reader found it, before env prefixes
// and wrappers are taken off (expand.go).
type rawSeg struct {
	Words   []Word
	Stdin   []string // here-document bodies and here-strings given to it
	Piped   bool     // it reads the output of the command before it (a |)
	Writes  bool     // its output goes to a file
	ProcSub bool     // it has an argument <( ), >( ) or =( ): a file the gate cannot read
	opening opening
}

func (seg *rawSeg) add(w Word) {
	seg.Words = append(seg.Words, w)
	seg.opening.add(w)
}

// lexer reads one source text. Substitutions read on in the same text, so
// a ) inside quotes or a here-document never ends them early.
type lexer struct {
	src     string
	i       int
	depth   int
	out     []*rawSeg
	pending []heredoc // here-documents whose bodies start at the next new line
}

type heredoc struct {
	delim  string
	strip  bool    // <<- : leading tabs are removed
	quoted bool    // the delimiter was quoted: no expansion in the body
	seg    *rawSeg // the command that reads it; a later | or && does not lose the body
}

// wordState is the word being read.
type wordState struct {
	b       strings.Builder
	started bool
	dynamic bool
	dynName bool
	splits  bool
	quoted  bool
	lead    string
	sub     string
	parts   int  // the expansions in it
	tailAt  int  // where the text after the last expansion starts
	glob    bool // an unquoted * ? [ ] { } or a leading = (zsh): the shell can expand it
}

// word is the word read so far. A word with a glob or a brace is dynamic,
// except the test brackets and the group braces, which are words of their own.
func (w *wordState) word() Word {
	text := w.b.String()
	glob := w.glob && text != "[" && text != "[[" && text != "]" && text != "]]" && text != "{" && text != "}"
	out := Word{Text: text, Dynamic: w.dynamic || glob, DynName: w.dynName, Splits: w.splits || glob, Quoted: w.quoted || w.dynamic, Lead: w.lead}
	if w.dynamic {
		out.Tail = text[w.tailAt:]
		if w.parts == 1 {
			out.Sub = w.sub
		}
	}

	return out
}

// expand notes an expansion at this place of the word.
func (w *wordState) expand(splits bool) {
	if !w.dynamic {
		w.lead = w.b.String()
	}

	w.started, w.dynamic, w.tailAt = true, true, w.b.Len()
	w.parts++
	w.splits = w.splits || splits
	w.dynName = w.dynName || !strings.Contains(w.b.String(), "=")
}

func (w *wordState) add(s string) {
	w.b.WriteString(s)
	w.started = true
}

// parseScript reads a command line into its simple commands, in the order the
// reader finds them: a substitution comes before the command it is in.
func parseScript(src string, depth int) ([]*rawSeg, error) {
	if depth > maxDepth {
		return nil, unreadable("it nests too deep")
	}

	lx := &lexer{src: src, depth: depth}
	if err := lx.list(false); err != nil {
		return nil, err
	}

	if len(lx.pending) > 0 {
		return nil, unreadable("a here-document has no body")
	}

	return lx.out, nil
}

// list reads commands up to the end of the text or, in a substitution, up
// to the ) that closes it.
func (lx *lexer) list(inSubst bool) error {
	seg := &rawSeg{}
	var w wordState
	redirect := false // the next word is the target of a redirection
	cases := 0        // the case … esac that are open in this list
	var parens []int  // the ( ) that are open in this list: the cases that were open at each
	outer := func() int {
		if len(parens) == 0 {
			return 0
		}

		return parens[len(parens)-1]
	}

	endWord := func() {
		if !w.started {
			return
		}

		word := w.word()
		w = wordState{}
		if redirect {
			redirect = false
			return
		}

		seg.add(word)
	}

	endSeg := func(piped bool) {
		endWord()
		redirect = false
		if len(seg.Words) > 0 {
			lx.out = append(lx.out, seg)
			if seg.opening.opensCase {
				cases++
			} else if !seg.Piped && cases > outer() && endsCase(seg.Words) {
				cases--
			}
		}

		seg = &rawSeg{Piped: piped}
	}

	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch {
		case c == ' ' || c == '\t':
			endWord()
			lx.i++
		case c == '\n':
			endWord()
			lx.i++
			if err := lx.bodies(); err != nil {
				return err
			}

			endSeg(false)
		case c == ';':
			endSeg(false)
			lx.i++
		case c == '&' && lx.peek(1) == '>':
			endWord()
			lx.i++
			lx.redirOp()
			redirect = true
		case c == '&':
			endSeg(false)
			lx.i++
			if lx.peek(0) == '&' {
				lx.i++
			}
		case c == '|':
			lx.i++
			piped := true
			if lx.peek(0) == '|' {
				lx.i++
				piped = false
			} else if lx.peek(0) == '&' {
				lx.i++
			}

			endSeg(piped)
		case c == '(':
			before := seg.opening
			if w.started {
				before.add(w.word())
			}

			starts, err := lx.startsList(before, w)
			if err != nil {
				return err
			}

			if !starts {
				if err := lx.parenWord(&w, seg); err != nil {
					return err
				}

				continue
			}

			arith, err := lx.arithCommand(before)
			if err != nil {
				return err
			}

			endSeg(false)
			if !arith {
				parens = append(parens, cases)
				lx.i++
			}
		case c == ')':
			endSeg(false)
			lx.i++
			switch {
			case cases > outer() && inSubst:
				// The ) of a pattern looks like the end of the $( ).
				return unreadable("a case inside $( ) whose patterns are not written as (pattern)")
			case cases > outer(): // the ) of a pattern
			case len(parens) > 0:
				parens = parens[:len(parens)-1]
			case inSubst:
				return nil
			default:
				return unreadable("a ) closes nothing")
			}
		case c == '<' || c == '>':
			if err := lx.redirect(&w, seg, &redirect); err != nil {
				return err
			}
		case c == '#' && !w.started:
			for lx.i < len(lx.src) && lx.src[lx.i] != '\n' {
				lx.i++
			}
		default:
			if err := lx.wordPart(&w); err != nil {
				return err
			}
		}
	}

	if inSubst {
		return unreadable("a $( has no )")
	}

	endSeg(false)
	return nil
}

// leads are words, beside the keywords, that a compound command can follow in
// the same list of words.
var leads = map[string]bool{
	"time": true, "coproc": true, "function": true, "repeat": true, "always": true, "[[": true, "{": true, "}": true,
}

// opening is what the words of a command, read so far, say about a ( after them.
// It is kept word by word, so a long line is read once.
type opening struct {
	n             int // the words after the keywords in front
	first, second Word
	lead          bool // one of leads is among the words
	opensCase     bool // a case starts in these words. It can be true when none does, never the other way
}

func (o *opening) add(w Word) {
	o.opensCase = o.opensCase || w.Text == "case" && !w.Quoted && (o.n == 0 || o.lead)
	o.lead = o.lead || !w.Quoted && leads[w.Text]
	if o.n == 0 && !w.Quoted && keywords[w.Text] {
		return
	}

	o.n++
	switch o.n {
	case 1:
		o.first = w
	case 2:
		o.second = w
	}
}

// prefix says whether the words only stand in front of a ( ): time, time -p,
// coproc.
func (o *opening) prefix() bool {
	if o.first.Quoted || o.first.Text != "time" && o.first.Text != "coproc" {
		return false
	}

	return o.n == 1 || o.n == 2 && o.first.Text == "time" && o.second.Text == "-p"
}

// endsCase says whether the words are an esac, with only keywords before it.
func endsCase(words []Word) bool {
	for _, w := range words {
		if w.Quoted || !keywords[w.Text] {
			return false
		}

		if w.Text == "esac" {
			return true
		}
	}

	return false
}

// startsList says whether the ( at this place opens a list of its own, so that
// what comes after the ) is another command: a subshell, the () of a function,
// a pattern of case, the words of for. Anywhere else it is part of a word.
func (lx *lexer) startsList(before opening, w wordState) (bool, error) {
	if before.n == 0 || before.prefix() || before.opensCase {
		return true, nil
	}

	if w.started && strings.HasSuffix(w.b.String(), "=") {
		return false, nil // an array, also an empty one
	}

	first := before.first.Text
	if strings.HasPrefix(strings.TrimLeft(lx.src[lx.i+1:], " \t"), ")") {
		// zsh makes a function of each word in front: what follows is a body.
		if before.n > 1 && first != "function" {
			return false, unreadable("a () after more than one word")
		}

		return true, nil
	}

	return first == "for" || first == "foreach" || first == "select", nil
}

// parenWord reads a ( ) that is part of a word: a zsh pattern x(N), the
// elements of an array a=(1 2), a zsh =( ). Its commands are kept, and the word
// goes on after it.
func (lx *lexer) parenWord(w *wordState, seg *rawSeg) error {
	seg.ProcSub = seg.ProcSub || w.b.String() == "="
	lx.i++
	w.expand(true)
	return lx.substitution()
}

func (lx *lexer) peek(n int) byte {
	if lx.i+n >= len(lx.src) {
		return 0
	}

	return lx.src[lx.i+n]
}

// redirOp steps over the rest of a redirection operator: >, >>, >&, >|, <>,
// <&, &>, &>>.
func (lx *lexer) redirOp() {
	for lx.i < len(lx.src) && strings.IndexByte("<>&|", lx.src[lx.i]) >= 0 {
		lx.i++
	}
}

// redirect reads a redirection at < or >. A word of digits right before it
// is the file descriptor, not an argument. <( and >( are process
// substitutions: a part of a word that the shell decides, with commands in it.
func (lx *lexer) redirect(w *wordState, seg *rawSeg, target *bool) error {
	if lx.peek(1) == '(' {
		seg.ProcSub = true
		lx.i += 2
		w.expand(false)
		return lx.substitution()
	}

	if w.started && !w.dynamic && isDigits(w.b.String()) {
		*w = wordState{}
	}

	if w.started {
		word := w.word()
		*w = wordState{}
		if *target {
			*target = false
		} else {
			seg.add(word)
		}
	}

	if strings.HasPrefix(lx.src[lx.i:], "<<<") {
		lx.i += 3
		return lx.hereString(seg)
	}

	if strings.HasPrefix(lx.src[lx.i:], "<<") {
		lx.i += 2
		return lx.hereDoc(seg)
	}

	start := lx.i
	lx.i++
	lx.redirOp()
	seg.Writes = seg.Writes || writesFile(lx.src[start:lx.i], lx.src[lx.i:])
	*target = true
	return nil
}

// writesFile says whether a redirection sends output to a file. after is the
// text behind the operator: 2>&1 and >/dev/null write none.
func writesFile(op, after string) bool {
	after = strings.TrimLeft(after, " \t")
	toStream := strings.HasSuffix(op, "&") && after != "" && strings.IndexByte("0123456789-", after[0]) >= 0
	return strings.Contains(op, ">") && !toStream && !devNull.MatchString(after)
}

var devNull = regexp.MustCompile(`^/dev/null([\s;&|)]|$)`)

// hereString reads the word after <<< as text given to the command.
func (lx *lexer) hereString(seg *rawSeg) error {
	lx.blanks()
	var w wordState
	for lx.i < len(lx.src) && !isBreak(lx.src[lx.i]) {
		if err := lx.wordPart(&w); err != nil {
			return err
		}
	}

	seg.Stdin = append(seg.Stdin, w.b.String())
	return nil
}

// hereDoc reads the delimiter of a here-document. The body is read at the
// next new line (bodies).
func (lx *lexer) hereDoc(seg *rawSeg) error {
	h := heredoc{seg: seg}
	if lx.peek(0) == '-' {
		h.strip = true
		lx.i++
	}

	lx.blanks()
	var w wordState
	start := lx.i
	for lx.i < len(lx.src) && !isBreak(lx.src[lx.i]) {
		if err := lx.wordPart(&w); err != nil {
			return err
		}
	}

	raw := lx.src[start:lx.i]
	if !w.started || w.dynamic {
		return unreadable("a here-document has no plain delimiter")
	}

	h.delim = w.b.String()
	h.quoted = strings.ContainsAny(raw, `'"\`)
	lx.pending = append(lx.pending, h)
	return nil
}

// bodies reads the bodies of the pending here-documents, which start at the
// current position (just after a new line).
func (lx *lexer) bodies() error {
	docs := lx.pending
	lx.pending = nil
	for _, h := range docs {
		var body []string
		found := false
		for lx.i < len(lx.src) {
			end := strings.IndexByte(lx.src[lx.i:], '\n')
			line := lx.src[lx.i:]
			next := len(lx.src)
			if end >= 0 {
				line = lx.src[lx.i : lx.i+end]
				next = lx.i + end + 1
			}

			lx.i = next
			check := line
			if h.strip {
				check = strings.TrimLeft(line, "\t")
			}

			if check == h.delim {
				found = true
				break
			}

			body = append(body, line)
		}

		if !found {
			return unreadable("a here-document does not end")
		}

		text := strings.Join(body, "\n")
		if !h.quoted {
			if err := lx.expandBody(text); err != nil {
				return err
			}
		}

		h.seg.Stdin = append(h.seg.Stdin, text)
	}

	return nil
}

// expandBody finds the command substitutions in the body of a here-document
// that is not quoted: the shell runs them.
func (lx *lexer) expandBody(text string) error {
	sub := &lexer{src: text, depth: lx.depth}
	var w wordState
	for sub.i < len(sub.src) {
		switch sub.src[sub.i] {
		case '\\':
			sub.i += 2
		case '$':
			if err := sub.dollar(&w, true); err != nil {
				return err
			}
		case '`':
			if err := sub.backtick(&w, true); err != nil {
				return err
			}
		default:
			sub.i++
		}
	}

	lx.out = append(lx.out, sub.out...)
	return nil
}

func (lx *lexer) blanks() {
	for lx.i < len(lx.src) && (lx.src[lx.i] == ' ' || lx.src[lx.i] == '\t') {
		lx.i++
	}
}

// isBreak says whether c ends a word outside quotes.
func isBreak(c byte) bool {
	return strings.IndexByte(" \t\n;&|()<>", c) >= 0
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}

	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}

// wordPart reads one part of a word at the current position: a quoted
// text, an escape, an expansion or one plain character.
func (lx *lexer) wordPart(w *wordState) error {
	c := lx.src[lx.i]
	switch c {
	case '\'':
		end := strings.IndexByte(lx.src[lx.i+1:], '\'')
		if end < 0 {
			return unreadable("a ' has no end")
		}

		w.quoted = true
		w.add(lx.src[lx.i+1 : lx.i+1+end])
		lx.i += end + 2
		return nil
	case '"':
		lx.i++
		return lx.double(w)
	case '\\':
		switch lx.peek(1) {
		case 0:
			w.add(`\`)
			lx.i++
		case '\n':
			lx.i += 2
		default:
			w.quoted = true
			w.add(lx.src[lx.i+1 : lx.i+2])
			lx.i += 2
		}

		return nil
	case '$':
		return lx.dollar(w, false)
	case '`':
		return lx.backtick(w, false)
	}

	if strings.IndexByte("*?[]{}", c) >= 0 || (c == '=' && !w.started) {
		w.glob = true
		w.dynName = w.dynName || !strings.Contains(w.b.String(), "=")
	}

	w.add(lx.src[lx.i : lx.i+1])
	lx.i++
	return nil
}

// double reads the inside of a "...", the opening quote already read.
func (lx *lexer) double(w *wordState) error {
	w.started, w.quoted = true, true
	for lx.i < len(lx.src) {
		c := lx.src[lx.i]
		switch c {
		case '"':
			lx.i++
			return nil
		case '\\':
			next := lx.peek(1)
			switch {
			case next == '\n':
				lx.i += 2
			case next != 0 && strings.IndexByte("$`\"\\", next) >= 0:
				w.add(string(next))
				lx.i += 2
			default:
				w.add(`\`)
				lx.i++
			}
		case '$':
			if err := lx.dollar(w, true); err != nil {
				return err
			}
		case '`':
			if err := lx.backtick(w, true); err != nil {
				return err
			}
		default:
			w.add(string(c))
			lx.i++
		}
	}

	return unreadable(`a " has no end`)
}

// dollar reads an expansion at $.
func (lx *lexer) dollar(w *wordState, quoted bool) error {
	next := lx.peek(1)
	switch {
	case next == '(' && lx.peek(2) == '(':
		return lx.arithmetic(w)
	case next == '(':
		lx.i += 2
		w.expand(!quoted)
		start := lx.i
		if err := lx.substitution(); err != nil {
			return err
		}

		w.sub = lx.src[start : lx.i-1]
		return nil
	case next == '{':
		return lx.braced(w, quoted)
	case next == '\'' && !quoted:
		lx.i++
		return lx.ansiC(w)
	case next == '"' && !quoted:
		lx.i += 2
		return lx.double(w)
	case isNameStart(next) || (next != 0 && strings.IndexByte("@*#?$!-0123456789", next) >= 0):
		lx.i += 2
		if isNameStart(next) {
			for lx.i < len(lx.src) && isNameChar(lx.src[lx.i]) {
				lx.i++
			}
		}

		// In zsh "$a[@]" is the list; in bash the [ is text. Both are refused.
		w.expand(!quoted || next == '@' || lx.peek(0) == '[')
		return nil
	case next == '=' || next == '^' || next == '~':
		// zsh: $=x splits, $^x and $~x change how a list or a glob expands.
		lx.i += 2
		w.expand(true)
		return nil
	}

	w.add("$")
	lx.i++
	return nil
}

// substitution reads the list inside $( ), the $( already read, and keeps
// its commands.
func (lx *lexer) substitution() error {
	if lx.depth+1 > maxDepth {
		return unreadable("it nests too deep")
	}

	sub := &lexer{src: lx.src, i: lx.i, depth: lx.depth + 1}
	if err := sub.list(true); err != nil {
		return err
	}

	lx.i = sub.i
	lx.out = append(lx.out, sub.out...)
	return nil
}

// backtick reads `...`. Inside, \` \\ and \$ stand for the character.
func (lx *lexer) backtick(w *wordState, quoted bool) error {
	var inner strings.Builder
	j := lx.i + 1
	for ; j < len(lx.src) && lx.src[j] != '`'; j++ {
		if lx.src[j] == '\\' && j+1 < len(lx.src) && strings.IndexByte("`\\$", lx.src[j+1]) >= 0 {
			j++
		}

		inner.WriteByte(lx.src[j])
	}

	if j >= len(lx.src) {
		return unreadable("a ` has no end")
	}

	segs, err := parseScript(inner.String(), lx.depth+1)
	if err != nil {
		return err
	}

	lx.out = append(lx.out, segs...)
	lx.i = j + 1
	w.expand(!quoted)
	return nil
}

// errNotArithmetic is for a (( that the shell reads as two ( of commands.
var errNotArithmetic = unreadable("a (( )) that is not arithmetic")

// arithmetic reads $(( )).
func (lx *lexer) arithmetic(w *wordState) error {
	lx.i += 3
	if err := lx.arith(); err != nil {
		return err
	}

	w.expand(false)
	return nil
}

// arithCommand reads a (( )) that stands as a command or after for. It answers
// false, and reads nothing, when the (( opens two lists.
func (lx *lexer) arithCommand(before opening) (bool, error) {
	if lx.peek(1) != '(' || before.opensCase {
		return false, nil
	}

	start, found := lx.i, len(lx.out)
	lx.i += 2
	err := lx.arith()
	if errors.Is(err, errNotArithmetic) {
		lx.i, lx.out = start, lx.out[:found]
		return false, nil
	}

	return err == nil, err
}

// arith reads up to the )) that closes a ((, already read. Its own ( ) match.
// The commands in it are kept.
func (lx *lexer) arith() error {
	var w wordState
	depth, quoted := 0, false
	for lx.i < len(lx.src) {
		var err error
		switch lx.src[lx.i] {
		case '(':
			depth++
			lx.i++
		case ')':
			if depth == 0 && lx.peek(1) != ')' {
				return errNotArithmetic
			}

			if depth == 0 && quoted {
				return unreadable("a quote inside (( ))")
			}

			if depth == 0 {
				lx.i += 2
				return nil
			}

			depth--
			lx.i++
		case '"':
			lx.i++
			err = lx.double(&w)
		case '$':
			err = lx.dollar(&w, true)
		case '`':
			err = lx.backtick(&w, true)
		case '\'', '\\':
			quoted = true
			err = lx.wordPart(&w)
		default:
			lx.i++
		}

		if err != nil {
			return err
		}
	}

	return unreadable("a (( has no ))")
}

// oneWord is the inside of a ${...} that stays one word in double quotes, in
// bash and in zsh: a name or a length, one element or [*], and then nothing or
// an operator with plain text. It leaves out the zsh flags ${(f)x}, ${=x},
// ${^x} and ${~x}, the bash ${!x}, and the zsh list operators ${a:^b}, ${a:|b}
// and ${a:*b}.
var oneWord = regexp.MustCompile(`^#?([A-Za-z_][A-Za-z0-9_]*|[0-9]+|[*?$!#-])(\[([0-9]+|\*)\])?([-+=?#%/,^][^$@]*|:([^$@|^*][^$@]*)?)?$`)

// braced reads ${...}. A command inside one is refused.
func (lx *lexer) braced(w *wordState, quoted bool) error {
	end := strings.IndexByte(lx.src[lx.i:], '}')
	if end < 0 {
		return unreadable("a ${ has no }")
	}

	inner := lx.src[lx.i+2 : lx.i+end]
	if strings.HasPrefix(inner, "|") || strings.TrimLeft(inner, " \t\n") != inner {
		return unreadable("a command inside ${ }") // bash 5.3 and zsh 5.10 run it
	}

	if strings.ContainsAny(inner, "`\"'") || strings.Contains(inner, "$(") || strings.Contains(inner, "${") {
		return unreadable("an expansion inside ${ }")
	}

	lx.i += end + 1
	w.expand(!quoted || !oneWord.MatchString(inner))
	return nil
}

// ansiC reads $'...', the $ already read. The escapes are kept as written,
// except \' and \\; the text is close enough to find a command name.
func (lx *lexer) ansiC(w *wordState) error {
	w.quoted = true
	j := lx.i + 1
	var b strings.Builder
	for ; j < len(lx.src) && lx.src[j] != '\''; j++ {
		if lx.src[j] == '\\' && j+1 < len(lx.src) {
			j++
			if lx.src[j] != '\'' && lx.src[j] != '\\' {
				// Another escape can make any character: the text is not known.
				w.expand(false)
				b.WriteByte('\\')
			}
		}

		b.WriteByte(lx.src[j])
	}

	if j >= len(lx.src) {
		return unreadable("a $' has no end")
	}

	w.add(b.String())
	lx.i = j + 1
	return nil
}

func isNameStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isNameChar(c byte) bool {
	return isNameStart(c) || (c >= '0' && c <= '9')
}
