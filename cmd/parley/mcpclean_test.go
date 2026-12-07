package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each fixture is a host config holding parley's server among others;
// want is the same file with only parley's entry gone, byte for byte.
var mcpCleanCases = []struct {
	name       string
	toml       bool
	in, want   string
	wantRemove bool
}{
	{
		name: "codex: parley between two servers, with an env subtable; the others keep their subtables",
		toml: true,
		in: "model = \"gpt-5\"\n\n[mcp_servers.node_repl]\nargs = []\ncommand = \"/Applications/x/node_repl\"\n\n[mcp_servers.node_repl.env]\nA = \"1\"\n\n" +
			"[mcp_servers.parley]\ncommand = \"/Users/k/.statefs-ai/bin/parley\"\nargs = [\"mcp\"]\n\n[mcp_servers.parley.env]\nX = \"y\"\n\n" +
			"[mcp_servers.other]\ncommand = \"other\"\n",
		want: "model = \"gpt-5\"\n\n[mcp_servers.node_repl]\nargs = []\ncommand = \"/Applications/x/node_repl\"\n\n[mcp_servers.node_repl.env]\nA = \"1\"\n\n" +
			"[mcp_servers.other]\ncommand = \"other\"\n",
		wantRemove: true,
	},
	{
		name:       "grok: parley as `grok mcp add --scope user` wrote it, the last table",
		toml:       true,
		in:         "[ui]\ntheme = \"dark\"\n\n[mcp_servers.github]\ncommand = \"npx\"\nargs = [\"-y\", \"@modelcontextprotocol/server-github\"]\n\n[mcp_servers.parley]\ncommand = \"/Users/k/.statefs-ai/bin/parley\"\nargs = [\"mcp\"]\nenabled = true\n",
		want:       "[ui]\ntheme = \"dark\"\n\n[mcp_servers.github]\ncommand = \"npx\"\nargs = [\"-y\", \"@modelcontextprotocol/server-github\"]\n",
		wantRemove: true,
	},
	{
		name:       "toml: a server named parley that is not ours stays",
		toml:       true,
		in:         "[mcp_servers.parley]\ncommand = \"npx\"\nargs = [\"parley-mcp\"]\n",
		want:       "[mcp_servers.parley]\ncommand = \"npx\"\nargs = [\"parley-mcp\"]\n",
		wantRemove: false,
	},
	{
		name:       "toml: parley's binary with other arguments stays",
		toml:       true,
		in:         "[mcp_servers.parley]\ncommand = \"/bin/parley\"\nargs = [\"serve\"]\n",
		want:       "[mcp_servers.parley]\ncommand = \"/bin/parley\"\nargs = [\"serve\"]\n",
		wantRemove: false,
	},
	{
		name: "cursor: pretty-printed, parley first",
		in: "{\n  \"mcpServers\": {\n    \"parley\": {\n      \"args\": [\n        \"mcp\"\n      ],\n      \"command\": \"/Users/k/.statefs-ai/bin/parley\"\n    },\n" +
			"    \"github\": {\n      \"command\": \"npx\",  \"args\": [\"-y\"]\n    }\n  },\n  \"other\": true\n}\n",
		want:       "{\n  \"mcpServers\": {\n    \"github\": {\n      \"command\": \"npx\",  \"args\": [\"-y\"]\n    }\n  },\n  \"other\": true\n}\n",
		wantRemove: true,
	},
	{
		name:       "cursor: parley in the middle",
		in:         "{\"mcpServers\": {\"a\": {\"command\": \"a\"}, \"parley\": {\"command\": \"parley\", \"args\": [\"mcp\"]}, \"b\": {\"command\": \"b\"}}}",
		want:       "{\"mcpServers\": {\"a\": {\"command\": \"a\"}, \"b\": {\"command\": \"b\"}}}",
		wantRemove: true,
	},
	{
		name:       "antigravity: parley last, a Windows path",
		in:         "{\"x\":1,\"mcpServers\":{\"a\":{\"command\":\"a\"},\"parley\":{\"command\":\"C:\\\\Users\\\\k\\\\.statefs-ai\\\\bin\\\\parley.exe\",\"args\":[\"mcp\"]}}}",
		want:       "{\"x\":1,\"mcpServers\":{\"a\":{\"command\":\"a\"}}}",
		wantRemove: true,
	},
	{
		name:       "json: parley alone",
		in:         "{\n  \"mcpServers\": {\n    \"parley\": {\"command\": \"./scripts/parley\", \"args\": [\"mcp\"]}\n  }\n}\n",
		want:       "{\n  \"mcpServers\": {}\n}\n",
		wantRemove: true,
	},
	{
		name:       "json: a parley server that is not ours stays",
		in:         "{\"mcpServers\":{\"parley\":{\"command\":\"node\",\"args\":[\"parley.js\"]}}}",
		want:       "{\"mcpServers\":{\"parley\":{\"command\":\"node\",\"args\":[\"parley.js\"]}}}",
		wantRemove: false,
	},
}

func TestCutParleyMCPLeavesTheRestByteForByte(t *testing.T) {
	for _, c := range mcpCleanCases {
		got, removed, err := cutParleyMCP([]byte(c.in), c.toml)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}

		if removed != c.wantRemove {
			t.Fatalf("%s: removed %v, want %v", c.name, removed, c.wantRemove)
		}

		if string(got) != c.want {
			t.Fatalf("%s:\ngot  %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestRemoveParleyMCPLeavesMissingAndMalformedFiles(t *testing.T) {
	dir := t.TempDir()
	missing := mcpConfig{host: "cursor", path: filepath.Join(dir, "mcp.json")}
	if removed, err := removeParleyMCP(missing); removed || err != nil {
		t.Fatalf("missing file: %v %v", removed, err)
	}

	if _, err := os.Stat(missing.path); !os.IsNotExist(err) {
		t.Fatal("a missing config was created")
	}

	bad := "{\"mcpServers\": {\"parley\": "
	if err := os.WriteFile(missing.path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := removeParleyMCP(missing); err == nil {
		t.Fatal("malformed JSON was not reported")
	}

	if b, _ := os.ReadFile(missing.path); string(b) != bad {
		t.Fatalf("a malformed config was changed: %q", b)
	}
}

// fakeHostCLIs puts grok and cursor-agent stand-ins on PATH, so setup for
// those hosts runs without the real CLIs. Nothing they would do is run:
// setup no longer calls them.
func fakeHostCLIs(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"grok", "cursor-agent"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", bin)
}

// An upgraded machine: each host's config holds the parley server an
// older setup wrote beside a server of the person's own. Setup leaves the
// other server's bytes as they were, drops parley's, registers no new
// one, and installs the parley skill instead.
func TestSetupDropsTheOldMCPServerAndInstallsTheSkill(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeHostCLIs(t)
	fixtures := map[string][2]string{
		"codex": {
			"[mcp_servers.mine]\ncommand = \"mine\"\n\n[mcp_servers.parley]\ncommand = \"/old/parley\"\nargs = [\"mcp\"]\n",
			"[mcp_servers.mine]\ncommand = \"mine\"\n",
		},
		"grok": {
			"[mcp_servers.parley]\ncommand = \"/old/parley\"\nargs = [\"mcp\"]\nenabled = true\n\n[mcp_servers.mine]\ncommand = \"mine\"\n",
			"[mcp_servers.mine]\ncommand = \"mine\"\n",
		},
		"cursor": {
			"{\n  \"mcpServers\": {\n    \"mine\": {\"command\": \"mine\"},\n    \"parley\": {\"command\": \"/old/parley\", \"args\": [\"mcp\"]}\n  }\n}\n",
			"{\n  \"mcpServers\": {\n    \"mine\": {\"command\": \"mine\"}\n  }\n}\n",
		},
		"antigravity": {
			"{\"mcpServers\":{\"parley\":{\"command\":\"/old/parley\",\"args\":[\"mcp\"]},\"mine\":{\"command\":\"mine\"}}}",
			"{\"mcpServers\":{\"mine\":{\"command\":\"mine\"}}}",
		},
	}
	for host, f := range fixtures {
		c := mcpConfigFor(home, host)
		if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(c.path, []byte(f[0]), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, host := range []string{"codex", "grok", "cursor", "antigravity"} {
		if err := cmdSetup(t.Context(), []string{host}); err != nil {
			t.Fatalf("setup %s: %v", host, err)
		}
	}

	for host, f := range fixtures {
		c := mcpConfigFor(home, host)
		got, err := os.ReadFile(c.path)
		if err != nil {
			t.Fatal(err)
		}

		// Grok's status line is a table setup adds to the same file;
		// everything before it is the fixture minus parley's server.
		if host == "grok" {
			got = []byte(strings.SplitN(string(got), "\n[ui.status_line]", 2)[0])
			if !strings.HasSuffix(string(got), "\n") {
				got = append(got, '\n')
			}
		}

		if string(got) != f[1] {
			t.Fatalf("%s %s:\ngot  %q\nwant %q", host, c.path, got, f[1])
		}

		// The cut keeps the file's mode. (Grok's file is rewritten again
		// by the status line step, which has its own mode.)
		st, err := os.Stat(c.path)
		if err != nil {
			t.Fatal(err)
		}

		if host != "grok" && st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: mode changed to %v", host, st.Mode())
		}
	}

	for _, rel := range []string{".codex/skills", ".grok/skills", ".cursor/skills", ".gemini/config/skills"} {
		if _, err := os.Stat(filepath.Join(home, rel, "parley", "SKILL.md")); err != nil {
			t.Fatalf("setup did not install the parley skill under %s: %v", rel, err)
		}
	}
}

// Setup on a machine with no host config writes no MCP server anywhere.
func TestSetupRegistersNoMCPServer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeHostCLIs(t)
	for _, host := range []string{"codex", "grok", "cursor", "antigravity"} {
		if err := cmdSetup(t.Context(), []string{host}); err != nil {
			t.Fatalf("setup %s: %v", host, err)
		}
	}

	for _, c := range mcpConfigs(home) {
		b, err := os.ReadFile(c.path)
		if err != nil {
			continue
		}

		if strings.Contains(string(b), "mcp_servers") || strings.Contains(string(b), "mcpServers") {
			t.Fatalf("setup %s wrote an MCP server: %s", c.host, b)
		}
	}
}

// `parley mcp` is gone; an old host entry that still starts it is told how
// to drop it.
func TestMCPCommandSaysHowToDropTheEntry(t *testing.T) {
	if !strings.Contains(errMCPGone.Error(), "parley setup") {
		t.Fatalf("parley mcp does not say how to drop the entry: %v", errMCPGone)
	}
}
