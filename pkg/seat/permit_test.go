package seat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWhatAnAgentMayDo(t *testing.T) {
	base := t.TempDir()
	dir, other := filepath.Join(base, "work"), filepath.Join(base, "other")
	for _, d := range []string{dir, other, filepath.Join(dir, "src"), filepath.Join(dir, ".git"), filepath.Join(base, "work2")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for link, to := range map[string]string{"out": other, "in": filepath.Join(dir, "src"), "hooks": filepath.Join(dir, ".git"), "nowhere": filepath.Join(base, "new.txt"), ".cursor": filepath.Join(dir, "src")} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}

	p := Permit{Dir: dir, Commands: []string{"make test", "git commit -m wip"}}
	for _, c := range []struct {
		tool, field, value string
		may                bool
	}{
		{"Bash", "command", "make test", true},
		{"Bash", "command", "make test; touch x", false},
		{"Bash", "command", "make test && touch x", false},
		{"Bash", "command", "make test\ntouch x", false},
		{"Bash", "command", "make test ", false},
		{"Bash", "command", "make tests", false},
		{"Bash", "command", "make", false},
		{"Bash", "command", "touch x", false},
		{"Bash", "command", "", false},
		{"Bash", "cmd", "make test", false},

		{"Write", "file_path", dir + "/a.txt", true},
		{"Write", "file_path", dir + "/new/deep/a.txt", true},
		{"Write", "file_path", "src/a.txt", true},
		{"Write", "file_path", dir + "/in/a.txt", true},
		{"Edit", "file_path", dir + "/.github/workflows/ci.yml", true},
		{"Edit", "file_path", dir + "/.gitignore", true},
		{"Write", "file_path", dir + "/..a", true},
		{"Write", "file_path", other + "/a.txt", false},
		{"Write", "file_path", dir + "/../other/a.txt", false},
		{"Write", "file_path", "../other/a.txt", false},
		{"Write", "file_path", base + "/work2/a.txt", false},
		{"Write", "file_path", dir + "/out/a.txt", false},
		{"Write", "file_path", dir + "/out/new/a.txt", false},
		{"Write", "file_path", dir + "/nowhere", false},
		{"Write", "file_path", "/etc/hosts", false},
		{"Write", "file_path", "", false},
		{"Write", "path", dir + "/a.txt", false},
		{"NotebookEdit", "notebook_path", other + "/a.ipynb", false},
		{"NotebookEdit", "notebook_path", dir + "/a.ipynb", true},

		{"Write", "file_path", dir + "/.git/hooks/pre-commit", false},
		{"Write", "file_path", dir + "/.GIT/config", false},
		{"Write", "file_path", dir + "/hooks/config", false},
		{"Write", "file_path", dir + "/.git", false},
		{"Write", "file_path", dir + "/.cursor/hooks.json", false}, // a link to src
		{"Write", "file_path", dir + "/src/.claude/settings.json", false},
		{"Edit", "file_path", dir + "/.claude/settings.local.json", false},
		{"Write", "file_path", dir + "/.mcp.json", false},
		{"Write", "file_path", dir + "/.grok/config.toml", false},
		{"Write", "file_path", dir + "/.parley-profile", false},
		{"Write", "file_path", dir + "/.parley-features", false},
		{"Write", "file_path", dir + "/x/../.parley-identity", false},

		{"Read", "file_path", dir + "/a.txt", true},
		{"Read", "file_path", dir + "/.git/config", true},
		{"Read", "file_path", "/etc/passwd", false},
		{"Read", "file_path", dir + "/out/a.txt", false},
		{"Read", "file_path", "", false},
		{"Glob", "pattern", "**/*.go", true},
		{"Glob", "pattern", "../*", false},
		{"Glob", "pattern", "src/../../other/*", false},
		{"Glob", "pattern", "/etc/*", false},
		{"Glob", "path", other, false},
		{"Grep", "pattern", "func main", true},
		{"Grep", "path", dir + "/src", true},
		{"Grep", "path", "/", false},
		{"Grep", "glob", "../*", false},

		{"WebFetch", "url", "https://example.com", false},
		{"Task", "prompt", "do it", false},
		{"mcp__x__run", "command", "make test", false},
		{"", "", "", false},
	} {
		in, _ := json.Marshal(map[string]string{c.field: c.value})
		if why := p.Refuses(c.tool, in); (why == "") != c.may {
			t.Errorf("%s %s=%q: %q", c.tool, c.field, c.value, why)
		}
	}

	for in, may := range map[string]bool{
		`{"command":"make test","run_in_background":true}`:  false,
		`{"command":"make test","run_in_background":false}`: true,
		`{"command":["make test"]}`:                         false,
		`not json`:                                          false,
		`null`:                                              false,
	} {
		if why := p.Refuses("Bash", json.RawMessage(in)); (why == "") != may {
			t.Errorf("%s: %q", in, why)
		}
	}

	if why := (Permit{Dir: filepath.Join(base, "gone")}).Refuses("Read", json.RawMessage(`{"file_path":"a"}`)); why == "" {
		t.Error("a folder that is not there")
	}
}

func TestTheCheckOfOneCall(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	b, _ := json.Marshal(Permit{Dir: dir, Commands: []string{"make test"}})
	if err := os.WriteFile(filepath.Join(state, permitFile), b, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		args  string
		input string
		gate  int
		want  int
		asked bool
	}{
		{state, `{"tool_name":"Bash","tool_input":{"command":"make test"}}`, 0, 0, true},
		{state, `{"tool_name":"Bash","tool_input":{"command":"make test"}}`, 2, 2, true},
		{state, `{"tool_name":"Bash","tool_input":{"command":"ls"}}`, 0, 2, false},
		{state, `{"tool_name":"Write","tool_input":{"file_path":"a"}}`, 2, 0, false},
		{state, `{`, 0, 2, false},
		{state, ``, 0, 2, false},
		{state, `{}`, 0, 2, false},
		{dir, `{"tool_name":"Write","tool_input":{"file_path":"a"}}`, 0, 2, false}, // no permit there
		{dir, `{"tool_name":"Glob","tool_input":{"pattern":"*"}}`, 0, 2, false},
		{"", `{"tool_name":"Write","tool_input":{"file_path":"a"}}`, 0, 2, false},
	} {
		var said strings.Builder
		asked := false
		got := CheckMain(strings.Fields(c.args), strings.NewReader(c.input), &said, func(in []byte) int {
			asked = string(in) == c.input
			return c.gate
		})
		if got != c.want || asked != c.asked || (got == 2 && !asked && !strings.Contains(said.String(), "parley refuses this")) {
			t.Errorf("%s: exit %d, the gate asked %v, %q", c.input, got, asked, said.String())
		}
	}

	if CheckMain([]string{state, "ready"}, nil, &strings.Builder{}, nil) != 0 {
		t.Error("ready")
	}

	if _, err := os.Stat(filepath.Join(state, readyFile)); err != nil {
		t.Error(err)
	}

	if err := os.WriteFile(filepath.Join(state, permitFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if CheckMain([]string{state}, strings.NewReader(`{"tool_name":"Glob","tool_input":{"pattern":"*"}}`), &strings.Builder{}, nil) != 2 {
		t.Error("a permit with no folder")
	}
}
