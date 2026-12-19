package gate

import (
	"sort"
	"strings"
	"testing"
)

// shown is a command as a test reads it: the env prefixes, sorted, then the
// words; a dynamic word is in < >, an unreadable command ends in !why.
func shown(c Simple) string {
	var parts []string
	var keys []string
	for k := range c.Env {
		keys = append(keys, k)
	}

	sort.Strings(keys)
	for _, k := range keys {
		parts = append(parts, k+"="+c.Env[k].Text)
	}

	for _, w := range c.Args {
		if w.Dynamic {
			parts = append(parts, "<"+w.Text+">")
			continue
		}

		parts = append(parts, w.Text)
	}

	s := strings.Join(parts, " ")
	if c.Unreadable != "" {
		s += " !" + c.Unreadable
	}

	return s
}

func parseShown(t *testing.T, line string) ([]string, error) {
	t.Helper()
	cmds, err := Parse(line, "/work")
	var out []string
	for _, c := range cmds {
		out = append(out, shown(c))
	}

	return out, err
}

func TestParseFindsEveryCommand(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{`gh pr merge 1`, []string{"gh pr merge 1"}},
		{`a && b || c; d & e | f |& g`, []string{"a", "b", "c", "d", "e", "f", "g"}},
		{"a\nb", []string{"a", "b"}},
		{`(a; b) && { c; }`, []string{"a", "b", "c"}},
		{`if a; then b; else c; fi`, []string{"a", "b", "c"}},
		{`for x in 1 2; do gh pr merge $x; done`, []string{"for x in 1 2", "gh pr merge <>"}},
		{`echo "gh pr merge 1"`, []string{"echo gh pr merge 1"}},
		{`echo 'gh pr merge 1' # gh pr merge 2`, []string{"echo gh pr merge 1"}},
		{`echo a#b`, []string{"echo a#b"}},
		{`echo "$(gh pr merge 1)"`, []string{"gh pr merge 1", "echo <>"}},
		{"echo `gh pr merge 1`", []string{"gh pr merge 1", "echo <>"}},
		{"echo \"`gh pr merge \\`x\\``\"", []string{"x", "gh pr merge <>", "echo <>"}},
		{`x=$(gh pr merge 1)`, []string{"gh pr merge 1"}},
		{`diff <(gh pr merge 1) >(cat)`, []string{"diff", "gh pr merge 1", "cat"}},
		{`echo $(( 1 + 2 )) ${HOME} $USER $1 $@`, []string{"echo <> <> <> <> <>"}},
		{`echo $'a\'b' $"c" "\$x" "a\"b" "\z" $ $/`, []string{`echo a'b c $x a"b \z $ $/`}},
		{`echo $'\n'`, []string{`echo <\n>`}},
		{`echo a\ b \"c\"` + "\\\n" + `d`, []string{`echo a b "c"d`}},
		{`echo "a` + "\\\n" + `b"`, []string{`echo ab`}},
		{`echo end\`, []string{`echo end\`}},
		{`gh pr merge 1 > /dev/null 2>&1 &> log >>x <in 3<&0`, []string{"gh pr merge 1"}},
		{`gh pr merge 1 2> err`, []string{"gh pr merge 1"}},
		{`gh pr merge 1 &>> log`, []string{"gh pr merge 1"}},
		{`echo a>b c`, []string{"echo a c"}},
		{`echo "">b c`, []string{"echo  c"}},
		{`echo a 2>b>c d`, []string{"echo a d"}},
		{`cat <<< "$(gh pr merge 1)"`, []string{"gh pr merge 1", "cat"}},
		{"git commit -m \"$(cat <<'EOF'\nIt's done (really)\nEOF\n)\"", []string{"cat", "git commit -m <>"}},
		{"cat <<EOF\n$(gh pr merge 1)\n`gh pr merge 2` \\$(no) $HOME\nEOF", []string{"gh pr merge 1", "gh pr merge 2", "cat"}},
		{"cat <<-\"EOF\"\n\t$(gh pr merge 1)\n\tEOF\necho done", []string{"cat", "echo done"}},
		{`echo "$(echo "inner $(gh pr merge 1)")"`, []string{"gh pr merge 1", "echo <inner >", "echo <>"}},
		{`echo $(echo a)$(echo b)`, []string{"echo a", "echo b", "echo <>"}},
		{`PARLEY_APPROVAL=01Q PARLEY_CHANNEL=c gh pr merge 1`, []string{"PARLEY_APPROVAL=01Q PARLEY_CHANNEL=c gh pr merge 1"}},
		{`A=1 B="x y" c`, []string{"A=1 B=x y c"}},
		{`A=1`, []string{}},
		{`1A=2 c`, []string{"1A=2 c"}},
		{`A-B=1 c`, []string{"A-B=1 c"}},
		{`=x c`, []string{"<=x> c"}},
		{`ls *.go [ab] {x,y} a?b "*"`, []string{"ls <*.go> <[ab]> <{x,y}> <a?b> *"}},
		{`[ -f x ] && [[ y ]]`, []string{"[ -f x ]", "[[ y ]]"}},
	} {
		got, err := parseShown(t, c.line)
		if err != nil {
			t.Errorf("%q: %v", c.line, err)
			continue
		}

		if strings.Join(got, " | ") != strings.Join(c.want, " | ") {
			t.Errorf("%q:\n got  %q\n want %q", c.line, got, c.want)
		}
	}
}

func TestParseStepsThroughWrappersAndShells(t *testing.T) {
	for _, c := range []struct {
		line string
		want []string
	}{
		{`env -i -u B A=1 gh pr merge 1`, []string{"A=1 gh pr merge 1"}},
		{`env -- gh pr merge 1`, []string{"gh pr merge 1"}},
		{`env -S 'gh pr merge 1'`, []string{"gh pr merge 1"}},
		{`env -C /tmp git push origin main`, []string{"git push origin main"}},
		{`env --chdir=/tmp A=1`, []string{}},
		{`env`, []string{}},
		{`X=1 env Y=2 gh pr merge 1`, []string{"X=1 Y=2 gh pr merge 1"}},
		{`sudo -u root -E gh pr merge 1`, []string{"gh pr merge 1"}},
		{`command gh pr merge 1`, []string{"gh pr merge 1"}},
		{`command -v gh`, []string{}},
		{`builtin exec -a x nohup nice -n 5 time -p stdbuf -o L gh pr merge 1`, []string{"gh pr merge 1"}},
		{`timeout -s KILL 30s gh pr merge 1`, []string{"gh pr merge 1"}},
		{`timeout`, []string{}},
		{`xargs -0 -n 1 gh pr merge`, []string{"gh pr merge"}},
		{`echo 1 | xargs gh pr merge`, []string{"echo 1", "gh pr merge"}},
		{`/usr/local/bin/GH.exe pr merge 1`, []string{"/usr/local/bin/GH.exe pr merge 1"}},
		{`\gh pr merge 1`, []string{"gh pr merge 1"}},
		{`bash -c "gh pr merge 1"`, []string{"gh pr merge 1"}},
		{`A=1 bash -lc 'B=2 gh pr merge 1'`, []string{"A=1 B=2 gh pr merge 1"}},
		{`sh -e -o pipefail -c 'gh pr merge 1' name`, []string{"gh pr merge 1"}},
		{`bash --norc -c 'gh pr merge 1'`, []string{"gh pr merge 1"}},
		{`bash +x -c 'gh pr merge 1'`, []string{"gh pr merge 1"}},
		{`bash -c "$CMD"`, []string{"bash -c <> !the script of bash -c is not literal"}},
		{`echo gh pr merge 1 | bash`, []string{"echo gh pr merge 1", "bash !bash reads its script from a pipe"}},
		{`bash script.sh`, []string{}},
		{`bash -- script.sh`, []string{}},
		{`bash -x`, []string{}},
		{"bash <<EOF && echo ok\ngh pr merge 1\nEOF", []string{"gh pr merge 1", "echo ok"}},
		{`bash <<< 'gh pr merge 1'`, []string{"gh pr merge 1"}},
		{`zsh -c 'eval "gh pr merge 1"'`, []string{"gh pr merge 1"}},
		{`eval gh pr merge "$N"`, []string{"gh pr merge"}},
		{`eval "$(ssh-agent -s)"`, []string{"ssh-agent -s"}},
		{`! gh pr merge 1`, []string{"gh pr merge 1"}},
		{`then`, []string{}},
	} {
		got, err := parseShown(t, c.line)
		if err != nil {
			t.Errorf("%q: %v", c.line, err)
			continue
		}

		if strings.Join(got, " | ") != strings.Join(c.want, " | ") {
			t.Errorf("%q:\n got  %q\n want %q", c.line, got, c.want)
		}
	}
}

func TestParseFollowsTheDirectory(t *testing.T) {
	for _, c := range []struct {
		start, line string
		want        []string
	}{
		{"/work", `git status`, []string{"/work"}},
		{"/work", `cd sub && git status; cd /abs; git status`, []string{"/work/sub", "/abs"}},
		{"/work", `cd ~/x; git status`, []string{""}},
		{"/work", `cd -; a`, []string{""}},
		{"/work", `cd $D; a`, []string{""}},
		{"/work", `cd; a`, []string{""}},
		{"", `cd rel; a`, []string{""}},
		{"", `cd /abs; a`, []string{"/abs"}},
		{"/work", `pushd sub; a`, []string{"/work/sub"}},
		{"/work", `env -C sub a; b`, []string{"/work/sub", "/work"}},
	} {
		cmds, err := Parse(c.line, c.start)
		if err != nil {
			t.Fatalf("%q: %v", c.line, err)
		}

		var dirs []string
		for _, cmd := range cmds {
			dirs = append(dirs, cmd.Dir)
		}

		if strings.Join(dirs, ",") != strings.Join(c.want, ",") {
			t.Errorf("%q from %q: %q, want %q", c.line, c.start, dirs, c.want)
		}
	}
}

func TestParseRefusesWhatItCannotRead(t *testing.T) {
	for _, line := range []string{
		`echo 'a`,
		`echo "a`,
		`echo "$(a"`,
		"echo \"`a\"",
		"cat <<EOF\n`x\nEOF",
		strings.Repeat("eval ", maxDepth+2) + "echo",
		"echo `a",
		`echo $(a`,
		`echo $((1+`,
		`echo $(( $(gh pr merge 1) ))`,
		"echo $(( `x` ))",
		`echo ${a`,
		`echo ${a:-$(gh pr merge 1)}`,
		`echo $'a`,
		"cat <<EOF\nno end",
		"cat <<$X\nx\n$X",
		"cat <<",
		"cat <<EOF",
		`cat <<< "a`,
		`cat <<"a`,
		"cat <<EOF\n$(a\nEOF",
		`bash -c`,
		`find . -exec bash -c ;`,
		`bash -c 'echo "'`,
		`eval "echo 'a"`,
		`env -S 'a "'`,
		"bash <<EOF\necho 'a\nEOF",
		"bash <<EOF\n" + `$(gh pr merge 1` + "\nEOF",
		strings.Repeat("$(", maxDepth+2) + strings.Repeat(")", maxDepth+2),
		strings.Repeat("bash -c '", 1) + strings.Repeat(`eval `, 1) + strings.Repeat("$(", maxDepth) + strings.Repeat(")", maxDepth) + "'",
		strings.Repeat("`", 1) + strings.Repeat("$(", maxDepth+1) + strings.Repeat(")", maxDepth+1) + "`",
	} {
		if _, err := Parse(line, "/work"); err == nil || !strings.Contains(err.Error(), "cannot read") {
			t.Errorf("%q: %v, want an error", line, err)
		}
	}
}
