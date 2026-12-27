package gate

// expand.go turns the commands that shell.go found into the commands that
// run: it takes off env prefixes (NAME=value), steps through wrappers (env,
// sudo, xargs, timeout, ...), reads the script of `bash -c '...'`, of
// `eval ...` and of a shell that reads a here-document, and follows `cd` for
// the commands after it.

import (
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Simple is one command that the line runs.
type Simple struct {
	Env  map[string]Word // the env prefixes that apply to it, the outer ones too
	Args []Word          // the program, then its arguments
	Dir  string          // the directory it runs in; "" when the gate cannot know
	// Unreadable says why the command cannot be read; "" when it can.
	// The gate denies such a command.
	Unreadable string
	// Gives are the gated tools that a shell gets as arguments of its script.
	// Then Unreadable holds only while the gate of one of them is on.
	Gives []string
	// Added says that a wrapper adds words to the command that the gate
	// does not see: xargs reads them from its input, find -exec puts in the
	// names of files.
	Added bool
	// Renames says that it runs later, under another name.
	Renames bool
	// SetsUp says that it is a line of the list in setup.go.
	SetsUp bool
	// AfterSet says that the script sets a variable before it.
	AfterSet bool
	// Repeats says that watch runs it again and again.
	Repeats bool
	// Writes says that its output goes to a file.
	Writes bool
}

// plainProgram is the last part of a path that names a program.
var plainProgram = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]*$`)

// Program is the base name of the program, or "" when it is not known. The
// directory may be a variable: "$HOME/bin/tool" is tool.
func (s Simple) Program() string {
	if len(s.Args) == 0 {
		return ""
	}

	text := s.Args[0].Text
	if s.Args[0].Dynamic {
		i := strings.LastIndexByte(s.Args[0].Tail, '/')
		if i < 0 || !plainProgram.MatchString(s.Args[0].Tail[i+1:]) {
			return ""
		}

		text = s.Args[0].Tail[i+1:]
	}

	base := path.Base(strings.ReplaceAll(text, `\`, "/"))
	return strings.TrimSuffix(strings.ToLower(base), ".exe")
}

// Parse reads a command line into the commands that it runs. dir is the
// directory the line starts in ("" when not known). An error means the
// gate cannot read the line.
func Parse(line, dir string) ([]Simple, error) {
	return parseIn(line, dir, nil, 0)
}

func parseIn(line, dir string, env map[string]Word, depth int) ([]Simple, error) {
	segs, err := parseScript(line, depth)
	if err != nil {
		return nil, err
	}

	var out []Simple
	set := false
	for _, seg := range segs {
		cmds, next, err := expandSeg(seg, dir, env, depth)
		if err != nil {
			return nil, err
		}

		for i := range cmds {
			cmds[i].AfterSet = cmds[i].AfterSet || set
		}

		set = set || onlySets(seg.Words)

		out = append(out, cmds...)
		dir = next
	}

	return out, nil
}

// keywords stand in front of a command and change nothing about it.
var keywords = map[string]bool{
	"!": true, "{": true, "}": true, "then": true, "else": true, "elif": true,
	"do": true, "if": true, "while": true, "until": true, "fi": true, "done": true, "esac": true,
}

// onlySets says that a segment sets variables and runs nothing.
func onlySets(words []Word) bool {
	for len(words) > 0 && keywords[words[0].Text] {
		words = words[1:]
	}

	return len(words) > 0 && len(takeAssignments(words, map[string]Word{})) == 0
}

// expandSeg answers the commands of one segment and the directory for the
// next one.
func expandSeg(seg *rawSeg, dir string, outer map[string]Word, depth int) ([]Simple, string, error) {
	words := seg.Words
	for len(words) > 0 && keywords[words[0].Text] && (!words[0].Dynamic || words[0].Text == "{" || words[0].Text == "}") {
		words = words[1:]
	}

	env := copyEnv(outer)
	words = takeAssignments(words, env)
	if len(words) == 0 {
		return nil, dir, nil
	}

	return expandCmd(words, seg, dir, env, depth)
}

func copyEnv(env map[string]Word) map[string]Word {
	out := make(map[string]Word, len(env))
	for k, v := range env {
		out[k] = v
	}

	return out
}

// takeAssignments moves the leading NAME=value words into env.
func takeAssignments(words []Word, env map[string]Word) []Word {
	for len(words) > 0 {
		name, value, ok := assignment(words[0])
		if !ok {
			return words
		}

		env[name] = value
		words = words[1:]
	}

	return words
}

// assignment reads NAME=value and NAME+=value. The name must be plain text.
func assignment(w Word) (string, Word, bool) {
	eq := strings.IndexByte(w.Text, '=')
	if eq <= 0 {
		return "", Word{}, false
	}

	name := strings.TrimSuffix(w.Text[:eq], "+")
	if !isName(name) {
		return "", Word{}, false
	}

	return name, Word{Text: w.Text[eq+1:], Dynamic: w.Dynamic, Splits: w.Splits}, true
}

func isName(s string) bool {
	if s == "" || !isNameStart(s[0]) {
		return false
	}

	for i := 1; i < len(s); i++ {
		if !isNameChar(s[i]) {
			return false
		}
	}

	return true
}

// wrappers are programs that run the command after their options. The value
// is the options that take a value as the next word.
var wrappers = map[string]string{
	"command": "", "builtin": "", "exec": "-a", "nohup": "", "time": "",
	"nice": "-n", "stdbuf": "-i -o -e", "caffeinate": "-t -w",
	"sudo": "-u -g -C -h -p -D -U -r -t -T", "doas": "-u -C",
	"timeout": "-s -k", "xargs": "-I -n -P -L -d -E -s -a -i -l",
	"env": "-u -C -P -S", "watch": "-n -d",
	"noglob": "", "nocorrect": "", "setsid": "", "-": "",
}

// shells read a script after -c.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "mksh": true, "fish": true}

func expandCmd(words []Word, seg *rawSeg, dir string, env map[string]Word, depth int) ([]Simple, string, error) {
	cmd := Simple{Env: env, Args: words, Dir: dir, Writes: seg.Writes}
	prog := cmd.Program()
	switch {
	case prog == "cd" || prog == "pushd":
		return nil, changeDir(dir, words[1:]), nil
	case prog == "eval" && slices.ContainsFunc(words[1:], func(w Word) bool { return w.Dynamic }):
		if setsUpShell(words[1:]) {
			cmd.SetsUp = true
			return []Simple{cmd}, dir, nil
		}

		cmd.Unreadable = "the script of eval is not literal"
		return []Simple{cmd}, dir, nil
	case prog == "eval":
		return evalCmd(words[1:], dir, env, depth)
	case shells[prog]:
		return shellCmd(cmd, seg, depth)
	case prog == "command" && len(words) > 1 && (words[1].Text == "-v" || words[1].Text == "-V"):
		return nil, dir, nil // a lookup; it runs nothing
	case prog == "trap" && len(words) > 1 && words[1].Dynamic:
		cmd.Unreadable = "the script of trap is not literal"
		return []Simple{cmd}, dir, nil
	case prog == "trap" && len(words) > 1:
		out, err := parseIn(words[1].Text, dir, env, depth+1) // the script of the trap runs later
		return out, dir, err
	case prog == "alias":
		return aliasCmd(cmd, depth), dir, nil
	case prog == "find":
		return findExec(cmd, seg, depth)
	case (prog == "source" || prog == ".") && seg.ProcSub:
		cmd.Unreadable = prog + " reads a script from a process substitution"
		return []Simple{cmd}, dir, nil
	}

	opts, ok := wrappers[prog]
	if !ok {
		return append(commandsInVars(cmd, depth), cmd), dir, nil
	}

	rest, wdir, script := unwrap(prog, opts, words[1:], dir, env)
	if script != nil {
		out, err := parseIn(script.Text, wdir, env, depth+1)
		return out, dir, err
	}

	if len(rest) == 0 {
		return nil, dir, nil
	}

	// watch gives its words to a shell, as one script.
	if prog == "watch" && !rest[0].Dynamic {
		cmds, _, err := evalCmd(rest, wdir, env, depth)
		for i := range cmds {
			cmds[i].Repeats = true
		}

		return cmds, dir, err
	}

	// A wrapper's own directory (env -C) is for the command it runs only.
	cmds, _, err := expandCmd(rest, seg, wdir, env, depth)
	if prog == "xargs" {
		for i := range cmds {
			cmds[i].Added = true
		}
	}

	return cmds, dir, err
}

// holdsCommand says whether programs run the value of a variable: a pager, an
// editor, a browser and the like.
func holdsCommand(name string) bool {
	switch name {
	case "EDITOR", "VISUAL", "BROWSER", "LESSOPEN", "LESSCLOSE", "RSYNC_RSH", "KUBECTL_EXTERNAL_DIFF":
		return true
	}

	return strings.HasSuffix(name, "PAGER") || strings.HasSuffix(name, "_EDITOR") || strings.HasSuffix(name, "_COMMAND") || strings.HasSuffix(name, "_ASKPASS")
}

// commandsInVars answers the commands that stand in the variables of cmd, in
// front of it or as the words of export. They run later, once or many times, so
// no approval counts for them.
func commandsInVars(cmd Simple, depth int) []Simple {
	vars := map[string]Word{}
	for name, value := range cmd.Env {
		vars[name] = value
	}

	switch cmd.Program() {
	case "export", "declare", "typeset":
		for _, w := range cmd.Args[1:] {
			if name, value, ok := assignment(w); ok {
				vars[name] = value
			}
		}
	}

	var out []Simple
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		value := vars[name]
		if !holdsCommand(name) || harmlessVar(name, value) {
			continue
		}

		cmds, err := parseIn(value.Text, cmd.Dir, nil, depth+1)
		if err != nil {
			// It cannot be read: a gated tool at its start is enough.
			cmds = append(cmds, Simple{Args: []Word{{Text: name}, {Text: value.Text}}, Dir: cmd.Dir})
		}

		out = append(out, cmds...)
	}

	return out
}

// findExec answers find itself, and each command of its -exec, -execdir,
// -ok and -okdir, which runs with the names of files added.
func findExec(cmd Simple, seg *rawSeg, depth int) ([]Simple, string, error) {
	out := []Simple{cmd}
	words := cmd.Args
	for i := 0; i < len(words); i++ {
		switch words[i].Text {
		case "-exec", "-execdir", "-ok", "-okdir":
		default:
			continue
		}

		end := i + 1
		for end < len(words) && words[end].Text != ";" && words[end].Text != "+" {
			end++
		}

		if end == i+1 {
			continue
		}

		cmds, _, err := expandCmd(words[i+1:end], seg, cmd.Dir, cmd.Env, depth)
		if err != nil {
			return nil, cmd.Dir, err
		}

		for j := range cmds {
			cmds[j].Added = true
		}

		out = append(out, cmds...)
		i = end
	}

	return out, cmd.Dir, nil
}

// unwrap steps over a wrapper's options. It answers the wrapped command,
// its directory, and for `env -S`, the string that env splits into a command.
func unwrap(prog, opts string, words []Word, dir string, env map[string]Word) (rest []Word, wdir string, script *Word) {
	takesValue := map[string]bool{}
	for _, o := range strings.Fields(opts) {
		takesValue[o] = true
	}

	wdir = dir
	for len(words) > 0 {
		w := words[0]
		if w.Text == "--" && !w.Dynamic {
			words = words[1:]
			break
		}

		if !strings.HasPrefix(w.Text, "-") || w.Dynamic || w.Text == "-" {
			break
		}

		words = words[1:]
		flag, value, inline := strings.Cut(w.Text, "=")
		if !takesValue[flag] || inline || len(words) == 0 {
			continue
		}

		value, words = words[0].Text, words[1:]
		switch {
		case prog == "env" && flag == "-S":
			s := Word{Text: value}
			return nil, wdir, &s
		case prog == "env" && flag == "-C":
			wdir = changeDir(wdir, []Word{{Text: value}})
		}
	}

	if prog == "env" || prog == "sudo" {
		words = takeAssignments(words, env)
	}

	if prog == "timeout" && len(words) > 0 {
		words = words[1:] // the duration
	}

	return words, wdir, nil
}

// changeDir is the directory after `cd args`.
func changeDir(dir string, args []Word) string {
	if len(args) == 0 || args[0].Dynamic {
		return ""
	}

	to := args[0].Text
	switch {
	case to == "-" || strings.HasPrefix(to, "~"):
		return ""
	case filepath.IsAbs(to):
		return filepath.Clean(to)
	case dir == "":
		return ""
	}

	return filepath.Join(dir, to)
}

// evalCmd reads words as a script.
func evalCmd(words []Word, dir string, env map[string]Word, depth int) ([]Simple, string, error) {
	var parts []string
	for _, w := range words {
		if w.Dynamic {
			continue
		}

		parts = append(parts, w.Text)
	}

	out, err := parseIn(strings.Join(parts, " "), dir, env, depth+1)
	return out, dir, err
}

// shellCmd reads `sh -c 'script'`, or the here-documents and here-strings a
// shell reads as its script. A shell that reads its script from a pipe is
// not read: the gate cannot see the script.
func shellCmd(cmd Simple, seg *rawSeg, depth int) ([]Simple, string, error) {
	args := cmd.Args[1:]
	for i := 0; i < len(args); i++ {
		t := args[i].Text
		switch {
		case seg.ProcSub && (t == "--" || args[i].Dynamic):
			cmd.Unreadable = cmd.Program() + " reads its script from a process substitution"
			return []Simple{cmd}, cmd.Dir, nil
		case t == "-o" || t == "+o":
			i++ // the option's name
			continue
		case t == "--":
			return nil, cmd.Dir, nil // a script file follows: the gate does not read files
		case strings.HasPrefix(t, "--"):
			continue
		case !strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "+"):
			return nil, cmd.Dir, nil // a script file
		case !strings.Contains(t, "c"):
			continue
		}

		if i+1 >= len(args) {
			return nil, cmd.Dir, unreadable("-c has no script")
		}

		script := args[i+1]
		if script.Dynamic {
			cmd.Unreadable = "the script of " + cmd.Program() + " -c is not literal"
			return []Simple{cmd}, cmd.Dir, nil
		}

		out, err := parseIn(script.Text, cmd.Dir, cmd.Env, depth+1)
		// The words after the script are $0, $1, …: the script can run them.
		dynamic := false
		for _, a := range args[i+2:] {
			tool := strings.TrimSuffix(strings.ToLower(path.Base(a.Text)), ".exe")
			dynamic = dynamic || a.Dynamic
			if gatedTools[tool] {
				cmd.Gives = append(cmd.Gives, tool)
			}
		}

		if dynamic || len(cmd.Gives) > 0 {
			cmd.Unreadable = "the script of " + cmd.Program() + " -c gets a gated tool or a dynamic word as an argument"
			if dynamic {
				cmd.Gives = nil // it can be any tool
			}

			out = append(out, cmd)
		}

		return out, cmd.Dir, err
	}

	if seg.ProcSub {
		cmd.Unreadable = cmd.Program() + " reads its script from a process substitution"
		return []Simple{cmd}, cmd.Dir, nil
	}

	if len(seg.Stdin) > 0 {
		var out []Simple
		for _, s := range seg.Stdin {
			cmds, err := parseIn(s, cmd.Dir, cmd.Env, depth+1)
			if err != nil {
				return nil, cmd.Dir, err
			}

			out = append(out, cmds...)
		}

		return out, cmd.Dir, nil
	}

	if seg.Piped {
		cmd.Unreadable = cmd.Program() + " reads its script from a pipe"
		return []Simple{cmd}, cmd.Dir, nil
	}

	return nil, cmd.Dir, nil
}
