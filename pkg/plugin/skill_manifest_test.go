package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Claude Code plugin starts no MCP server: each session used to spawn
// its own `parley mcp`, and on 2026-12-04 one timed out on connect after a
// plugin update. The parley skill teaches the CLI instead; `parley mcp`
// stays for a client that opts in through its own config.
func TestPluginStartsNoMCPServer(t *testing.T) {
	b, err := os.ReadFile("../../.claude-plugin/plugin.json")
	if err != nil {
		t.Fatal(err)
	}

	var manifest map[string]any
	if err := json.Unmarshal(b, &manifest); err != nil {
		t.Fatalf("plugin.json: %v", err)
	}

	if _, ok := manifest["mcpServers"]; ok {
		t.Fatal("plugin.json declares mcpServers: the plugin would start `parley mcp` in every session")
	}

	// A .mcp.json at the plugin root is a second way to declare one.
	if _, err := os.Stat("../../.mcp.json"); err == nil {
		t.Fatal(".mcp.json at the plugin root declares an MCP server")
	}
}

// The plugin carries the parley skill in its own skills/ directory, and
// that file is the embedded one, byte for byte: the other hosts get the
// embedded copy from InstallSkills, so the two must not drift.
func TestPluginCarriesTheParleySkill(t *testing.T) {
	onDisk, err := os.ReadFile("../../skills/parley/SKILL.md")
	if err != nil {
		t.Fatalf("the plugin's skills/parley/SKILL.md: %v", err)
	}

	embedded, err := skillFS.ReadFile("skills/parley/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	if string(onDisk) != string(embedded) {
		t.Fatal("skills/parley/SKILL.md differs from pkg/plugin/skills/parley/SKILL.md: copy one over the other")
	}

	if !parleySkill(embedded) {
		t.Fatal("the parley skill does not say author: parley, so uninstall would leave it")
	}
}

// Claude reads the parley skill from the plugin, so it is not written to
// ~/.claude/skills as well (Claude would list it twice). Every other host
// gets it, and uninstall takes it back out.
func TestInstallSkillsLeavesThePluginSkillToClaude(t *testing.T) {
	home := t.TempDir()
	if err := InstallSkillsUnder(home); err != nil {
		t.Fatal(err)
	}

	for _, rel := range hostSkillDirs {
		_, err := os.Stat(filepath.Join(home, rel, "parley", "SKILL.md"))
		if rel == ".claude/skills" {
			if !os.IsNotExist(err) {
				t.Fatalf("%s/parley/SKILL.md was written: the plugin already carries it (%v)", rel, err)
			}

			continue
		}

		if err != nil {
			t.Fatalf("%s/parley/SKILL.md: %v", rel, err)
		}
	}

	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "arm", "SKILL.md")); err != nil {
		t.Fatalf("the arm skill is still Claude's to install: %v", err)
	}

	if err := RemoveSkillsUnder(home); err != nil {
		t.Fatal(err)
	}

	for _, rel := range hostSkillDirs {
		if _, err := os.Stat(filepath.Join(home, rel, "parley", "SKILL.md")); !os.IsNotExist(err) {
			t.Fatalf("uninstall left %s/parley/SKILL.md (%v)", rel, err)
		}
	}
}

// The skill pre-approves parley commands in Claude Code while it is
// active, so posting through it does not stop at a Bash prompt the MCP
// tools never needed. Claude Code's syntax is `Bash(<prefix> *)`; checked
// on 2026-12-04 in a headless `claude -p` run: with the line, `parley
// version` ran; without it, it was denied ("This command requires approval").
func TestParleySkillPreApprovesParleyCommands(t *testing.T) {
	b, err := skillFS.ReadFile("skills/parley/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}

	front := strings.SplitN(string(b), "\n---\n", 2)[0]
	if !strings.Contains(front, "\nallowed-tools: Bash(parley *)\n") {
		t.Fatalf("the parley skill's frontmatter does not pre-approve `Bash(parley *)`:\n%s", front)
	}
}
