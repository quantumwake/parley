package gate

// rename.go: a gated program under another name is refused while its gate is on.

import (
	"path"
	"regexp"
	"strings"
)

// runsItsWords says whether prog runs the words after it.
func runsItsWords(prog string, cmds []Simple) bool {
	_, wrapper := wrappers[prog]
	open := len(cmds) == 0 && (wrapper || shells[prog])
	return open || prog == "eval" || prog == "trap" || prog == "alias" || prog == "hash"
}

// aliasCmd answers cmd and the commands that it holds.
func aliasCmd(cmd Simple, depth int) []Simple {
	out := []Simple{cmd}
	for _, w := range cmd.Args[1:] {
		_, value, ok := strings.Cut(w.Text, "=")
		if w.Dynamic {
			out[0].Unreadable = "an alias is not literal"
			continue
		}

		if !ok {
			continue
		}

		cmds, err := parseIn(value, cmd.Dir, nil, depth+1)
		first, _, _ := strings.Cut(strings.TrimLeft(value, " \t\n"), " ")
		if err != nil || runsItsWords(path.Base(first), cmds) {
			out[0].Unreadable = "the gate cannot read what an alias runs"
			continue
		}

		for i := range cmds {
			cmds[i].Renames = true
		}

		out = append(out, cmds...)
	}

	return out
}

// arrayElement says whether w sets a name that the shell runs.
func arrayElement(w Word) bool {
	hidden := w.Dynamic && w.Quoted && !strings.Contains(w.Lead, "[")
	return commandArray.MatchString(w.Text) || hidden && strings.Contains(w.Text, "[") && strings.Contains(w.Text, "=")
}

var commandArray = regexp.MustCompile(`^(?:dis_)?(?:[gs]?aliases|functions|functions_source|commands|BASH_ALIASES|BASH_CMDS)\[.*\]\+?=`)

// kubeInGit is the program of the kubernetes gate that git or gh would start, or "".
func kubeInGit(args []Word) string {
	alias := false
	for i, a := range args {
		text := a.Text
		wasAlias := alias
		alias = alias || text == "alias" || strings.HasPrefix(text, "alias.")
		if name, value, ok := strings.Cut(text, "="); ok && (strings.HasPrefix(name, "alias.") || name == "--exec") {
			text = value
		} else if i == 0 || args[i-1].Text != "-x" && args[i-1].Text != "--exec" {
			if !wasAlias || !strings.HasPrefix(text, "!") {
				continue
			}
		}

		if m := kubeWord.FindStringSubmatch(text); m != nil {
			return m[1]
		}
	}

	return ""
}

var (
	kubeWord = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.-])(kubectl|helm)(?:[^A-Za-z0-9_.-]|$)`)

	copiers  = words("cp mv ln link install rsync ditto dd scp")
	printers = words("cat head tail")

	findsTool = regexp.MustCompile(`(?:\b(?:which|whence|where|whereis|type|command\s+-[vV])\b[^;|&()\n]*?[\s"'/]|=["']?(?:[^\s"';|&]*/)?|<\s*["']?[^\s"';|&]*/|commands\[["']?)` +
		`(kubectl|helm|gh|git|hub)(?:["'\s;|&)\]]|$)`)
)

// renamed is the gated program that a line gives another name, or "".
func renamed(line string, cmds []Simple, on Gates) string {
	writes := false
	for _, c := range cmds {
		writes = writes || c.Writes || c.Program() == "tee" || c.Program() == "dd"
	}

	for _, c := range cmds {
		prog := c.Program()
		if !copiers[prog] && !(printers[prog] && writes) {
			continue
		}

		dynamic := printers[prog] && len(c.Args) == 1
		for _, w := range c.Args[1:] {
			dynamic = dynamic || w.Dynamic
			tool := path.Base(w.Text)
			if !w.Dynamic && strings.Contains(w.Text, "/") && gatedTools[tool] && on.reads(tool) {
				return tool
			}
		}

		if !dynamic {
			continue
		}

		for _, m := range findsTool.FindAllStringSubmatch(line, -1) {
			if on.reads(m[1]) {
				return m[1]
			}
		}
	}

	return ""
}
