package main

// mcpclean.go takes parley's MCP server back out of each host's config.
//
// Until 2026-12-04 `parley setup` registered `parley mcp` with Codex,
// Cursor, Grok and Antigravity. Every host now learns the CLI from the
// parley skill instead (one path for agents: the skill), and the
// binary no longer serves MCP, so an entry an earlier setup wrote would
// only fail to start. Setup and uninstall remove it.
//
// Only an entry that is clearly parley's is removed: named parley, whose
// command is a file called parley (or parley.exe) and whose arguments are
// exactly ["mcp"]. Everything else in the file stays byte for byte: the
// entry is cut out of the text, never re-encoded with the rest.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// mcpConfig is one host file that an earlier setup may have written a
// parley MCP server into.
type mcpConfig struct {
	host string
	path string
	toml bool // [mcp_servers.parley] in TOML; else mcpServers.parley in JSON
}

// mcpConfigs are the files `parley setup` wrote MCP servers into: Codex
// (`codex mcp add`, or the TOML table when that failed), Grok (`grok mcp
// add --scope user` writes ~/.grok/config.toml), Cursor and Antigravity
// (JSON files parley wrote itself).
func mcpConfigs(home string) []mcpConfig {
	return []mcpConfig{
		{host: "codex", path: filepath.Join(home, ".codex", "config.toml"), toml: true},
		{host: "grok", path: filepath.Join(home, ".grok", "config.toml"), toml: true},
		{host: "cursor", path: filepath.Join(home, ".cursor", "mcp.json")},
		{host: "antigravity", path: filepath.Join(home, ".gemini", "config", "mcp_config.json")},
	}
}

// mcpConfigFor is the one file host keeps its servers in.
func mcpConfigFor(home, host string) mcpConfig {
	for _, c := range mcpConfigs(home) {
		if c.host == host {
			return c
		}
	}

	return mcpConfig{}
}

// isParleyMCPServer is true for the server `parley setup` registered: a
// command whose file is parley and the one argument mcp. A server some
// other tool or a person named parley is not ours.
func isParleyMCPServer(command string, args []string) bool {
	if len(args) != 1 || args[0] != "mcp" {
		return false
	}

	base := strings.ToLower(path.Base(strings.ReplaceAll(command, `\`, "/")))
	return base == "parley" || base == "parley.exe"
}

// removeParleyMCP removes parley's server from c's file. It reports
// whether it removed one. A missing file, or a file with no parley server
// of ours, is left untouched.
func removeParleyMCP(c mcpConfig) (bool, error) {
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	out, removed, err := cutParleyMCP(b, c.toml)
	if err != nil || !removed {
		return false, err
	}

	return true, writeKeepingMode(c.path, out)
}

// hasParleyMCP is removeParleyMCP without the write, for uninstall's plan.
func hasParleyMCP(c mcpConfig) (bool, error) {
	b, err := os.ReadFile(c.path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	_, removed, err := cutParleyMCP(b, c.toml)
	return removed, err
}

func cutParleyMCP(b []byte, toml bool) ([]byte, bool, error) {
	if toml {
		out, removed := cutParleyTOML(string(b))
		return []byte(out), removed, nil
	}

	return cutParleyJSON(b)
}

func writeKeepingMode(p string, b []byte) error {
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil {
		mode = st.Mode().Perm()
	}

	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}

	return os.Rename(tmp, p)
}

const parleyTOMLHeader = "mcp_servers.parley"

// cutParleyTOML removes [mcp_servers.parley] and any [mcp_servers.parley.*]
// subtable (env, tool_timeouts) when the table's command and args are
// parley's. The bytes before and after each cut are kept as they were.
func cutParleyTOML(s string) (string, bool) {
	start := tomlTableStart(s, parleyTOMLHeader)
	if start < 0 {
		return s, false
	}

	table := s[start:tomlTableEnd(s, start)]
	if !isParleyMCPServer(tomlCommandValue(table, "command"), tomlStringList(tomlCommandRaw(table, "args"))) {
		return s, false
	}

	for {
		start = parleyTableStart(s)
		if start < 0 {
			return s, true
		}

		end := tomlTableEnd(s, start)
		if end == len(s) {
			// The last table: drop the blank line that set it apart too.
			s = strings.TrimRight(s[:start], "\n")
			if s != "" {
				s += "\n"
			}

			continue
		}

		s = s[:start] + s[end:]
	}
}

// parleyTableStart finds [mcp_servers.parley] or a [mcp_servers.parley.*]
// subtable at the start of a line.
func parleyTableStart(s string) int {
	for _, header := range []string{"[" + parleyTOMLHeader + "]", "[" + parleyTOMLHeader + "."} {
		if strings.HasPrefix(s, header) {
			return 0
		}

		if i := strings.Index(s, "\n"+header); i >= 0 {
			return i + 1
		}
	}

	return -1
}

// tomlCommandRaw is the raw text after `key =` in table, "" when absent.
func tomlCommandRaw(table, key string) string {
	for _, line := range strings.Split(table, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, key) {
			continue
		}

		rest := strings.TrimSpace(line[len(key):])
		if strings.HasPrefix(rest, "=") {
			return strings.TrimSpace(rest[1:])
		}
	}

	return ""
}

// tomlStringList reads a one-line array of strings, ["mcp"]. Anything
// else is nil, which no parley server matches.
func tomlStringList(raw string) []string {
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return nil
	}

	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return []string{}
	}

	var out []string
	for _, part := range strings.Split(inner, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		v, err := strconv.Unquote(part)
		if err != nil {
			v = strings.Trim(part, `'`)
		}

		out = append(out, v)
	}

	return out
}

// cutParleyJSON removes mcpServers.parley from a JSON object when it is
// parley's server. The member is cut out of the text with the comma that
// joined it to its neighbour, so the other servers keep their bytes.
func cutParleyJSON(b []byte) ([]byte, bool, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return b, false, nil
	}

	var file struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		return b, false, err
	}

	s, ok := file.Servers["parley"]
	if !ok || !isParleyMCPServer(s.Command, s.Args) {
		return b, false, nil
	}

	start, end, err := jsonMemberSpan(b, "mcpServers", "parley")
	if err != nil {
		return b, false, err
	}

	out := append(append([]byte{}, b[:start]...), b[end:]...)
	if !json.Valid(out) {
		return b, false, errors.New("removing mcpServers.parley would leave invalid JSON; left unchanged")
	}

	return out, true, nil
}

// jsonMemberSpan is the byte range to delete so that outer.inner is gone:
// the member with the comma before it, or, for the first member, with the
// comma after it, or everything inside the braces when it is alone.
func jsonMemberSpan(b []byte, outer, inner string) (int, int, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := expectDelim(dec, '{'); err != nil {
		return 0, 0, err
	}

	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, 0, err
		}

		if key != outer {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return 0, 0, err
			}

			continue
		}

		if err := expectDelim(dec, '{'); err != nil {
			return 0, 0, err
		}

		return innerMemberSpan(dec, b, inner)
	}

	return 0, 0, errors.New(outer + " not found")
}

func innerMemberSpan(dec *json.Decoder, b []byte, inner string) (int, int, error) {
	open := int(dec.InputOffset())
	prevEnd, first := open, true
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, 0, err
		}

		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return 0, 0, err
		}

		end := int(dec.InputOffset())
		if key == inner && !first {
			return prevEnd, end, nil
		}

		if key == inner {
			return firstMemberSpan(b, open, end)
		}

		prevEnd, first = end, false
	}

	return 0, 0, errors.New(inner + " not found")
}

// firstMemberSpan cuts the first member through the comma after it, or,
// when no member follows, everything up to the closing brace.
func firstMemberSpan(b []byte, open, end int) (int, int, error) {
	j := end
	for j < len(b) && isJSONSpace(b[j]) {
		j++
	}

	if j < len(b) && b[j] == ',' {
		return open, j + 1, nil
	}

	if j < len(b) && b[j] == '}' {
		return open, j, nil
	}

	return 0, 0, errors.New("malformed object")
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func expectDelim(dec *json.Decoder, want json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}

	if tok != want {
		return errors.New("not a JSON object")
	}

	return nil
}
