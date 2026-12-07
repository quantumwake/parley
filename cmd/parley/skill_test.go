package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// subcommanded are the commands whose second word is a subcommand the
// help names on its own line (`parley identity use`).
var subcommanded = map[string]bool{"identity": true, "profile": true, "org": true, "auth": true}

var (
	fenceRE   = regexp.MustCompile("(?s)```[a-z]*\n(.*?)```")
	spanRE    = regexp.MustCompile("`([^`]+)`")
	commentRE = regexp.MustCompile(`\s{2,}#.*$`)
	wordRE    = regexp.MustCompile(`^[a-z][a-z-]*$`)
)

// skillCommands is every `parley …` command a skill names, in a fenced
// block or an inline code span, one per entry, from "parley" on.
func skillCommands(text string) []string {
	var out []string
	add := func(s string) {
		s = commentRE.ReplaceAllString(s, "")
		i := strings.Index(s, "parley ")
		if i < 0 {
			return
		}

		out = append(out, strings.TrimSpace(s[i:]))
	}

	for _, m := range fenceRE.FindAllStringSubmatch(text, -1) {
		for _, line := range strings.Split(m[1], "\n") {
			add(line)
		}
	}

	prose := strings.ReplaceAll(fenceRE.ReplaceAllString(text, ""), "\n", " ")
	for _, m := range spanRE.FindAllStringSubmatch(prose, -1) {
		add(m[1])
	}

	return out
}

// flagWord is "--name" for a token that is a flag, "" otherwise. Go's flag
// package takes -name and --name alike; the help spells them --name.
func flagWord(tok string) string {
	if !strings.HasPrefix(tok, "-") || tok == "-" {
		return ""
	}

	name := strings.SplitN(strings.TrimLeft(tok, "-"), "=", 2)[0]
	if !wordRE.MatchString(name) {
		return ""
	}

	return "--" + name
}

// skillCommandDrift is what cmd names that the CLI help does not have: a
// command, a subcommand, or a flag. Empty when the help has all of it.
func skillCommandDrift(cmd string) []string {
	toks := strings.Fields(cmd)
	if len(toks) < 2 || !wordRE.MatchString(toks[1]) {
		return nil // `parley` alone, or `parley <command>`
	}

	name := toks[1]
	help := helpLines(name)
	if help == usageText() {
		return []string{"the help has no `parley " + name + "`"}
	}

	var drift []string
	if subcommanded[name] && len(toks) > 2 && wordRE.MatchString(toks[2]) && !strings.Contains(help, "parley "+name+" "+toks[2]) {
		drift = append(drift, "the help has no `parley "+name+" "+toks[2]+"`")
	}

	for _, tok := range toks[2:] {
		f := flagWord(tok)
		if f == "" {
			continue
		}

		if !regexp.MustCompile(regexp.QuoteMeta(f) + `\b`).MatchString(help) {
			drift = append(drift, "`parley "+name+" --help` has no "+f)
		}
	}

	return drift
}

// Every command and flag a parley skill tells an agent to run is one the
// CLI's own help lists, so a renamed flag fails here instead of in a
// session. The parley skill replaced the MCP tools on every host, so it is
// the agent's whole reference.
func TestSkillCommandsAreInTheHelp(t *testing.T) {
	paths, err := filepath.Glob("../../pkg/plugin/skills/*/SKILL.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no skills found: %v", err)
	}

	sawParley := false
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}

		skill := filepath.Base(filepath.Dir(p))
		cmds := skillCommands(string(b))
		if skill == "parley" {
			sawParley = len(cmds) > 20
		}

		for _, c := range cmds {
			for _, d := range skillCommandDrift(c) {
				t.Errorf("%s skill: `%s`: %s", skill, c, d)
			}
		}
	}

	if !sawParley {
		t.Fatal("the parley skill names too few commands to be the agent's reference")
	}
}

// The checker itself catches a flag and a command the help lacks.
func TestSkillCheckCatchesDrift(t *testing.T) {
	cmds := skillCommands("run `parley post c --text-fil x` or\n```bash\nparley postx c\n```\n")
	if len(cmds) != 2 {
		t.Fatalf("want 2 commands, got %q", cmds)
	}

	for _, c := range cmds {
		if len(skillCommandDrift(c)) == 0 {
			t.Errorf("`%s` passed the check", c)
		}
	}

	if d := skillCommandDrift("parley identity use bot --session"); len(d) != 0 {
		t.Fatalf("a real command failed the check: %v", d)
	}
}

// The parley skill names the commands each retired MCP tool maps to.
func TestParleySkillCoversEveryMCPTool(t *testing.T) {
	b, err := os.ReadFile("../../pkg/plugin/skills/parley/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	text := string(b)
	for tool, cmd := range map[string]string{
		"search_conversations": "parley list",
		"list_labels":          "parley labels",
		"create_conversation":  "parley create",
		"join_conversation":    "parley join",
		"set_participant":      "parley participant",
		"leave_conversation":   "parley leave",
		"post_message":         "parley post",
		"list_work":            "parley work",
		"read_conversation":    "parley read",
		"my_subscriptions":     "parley subscriptions",
		"grant_access":         "parley grant",
		"whoami":               "parley whoami",
		"list_identities":      "parley identity list",
		"use_identity":         "parley identity use",
		"multi-line bodies":    "--text-file",
	} {
		if !strings.Contains(text, cmd) {
			t.Errorf("the parley skill does not name %q (the %s tool)", cmd, tool)
		}
	}
}
