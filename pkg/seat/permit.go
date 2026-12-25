package seat

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Permit is what an agent may do with nobody there. parley checks each tool
// call against it, before the call: what a harness allows by itself is looser,
// and what its model declines is no rule.
type Permit struct {
	Dir string `json:"dir"` // the agent's folder
	// Commands may run, each exactly as it is written here.
	Commands []string `json:"commands,omitempty"`
}

// The tools that an agent has, and the field of each that names a file. A tool
// that is not here is refused.
var (
	readTools  = map[string]string{"Read": "file_path", "Glob": "path", "Grep": "path"}
	writeTools = map[string]string{"Write": "file_path", "Edit": "file_path", "NotebookEdit": "notebook_path"}
)

const commandTool = "Bash"

// settingsNames are read as settings, by git, by parley, or by a harness when
// it starts again. An agent that could write one could widen what it may do,
// or have a person run its commands.
var settingsNames = []string{".git", ".gitmodules", ".claude", ".mcp.json", ".grok", ".codex", ".cursor", ".gemini", ".agents", ".kas", ".husky", ".envrc", ".vscode", ".idea"}

// Refuses is why the tool call may not happen, or "".
func (p Permit) Refuses(tool string, input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return "parley cannot read its input"
	}

	if tool == commandTool {
		return p.refusesCommand(in)
	}

	if field, ok := readTools[tool]; ok {
		if _, given := in[field]; !given && field == "path" {
			return refusesPattern(in) // it searches the agent's folder
		}

		if why := refusesPattern(in); why != "" {
			return why
		}

		_, why := p.inside(in[field])
		return why
	}

	field, ok := writeTools[tool]
	if !ok {
		return "it is not a tool of a background agent"
	}

	names, why := p.inside(in[field])
	if why != "" {
		return why
	}

	for _, name := range names {
		if isSettings(name) {
			return fmt.Sprintf("%s is read as settings", name)
		}
	}

	return ""
}

func (p Permit) refusesCommand(in map[string]any) string {
	command, ok := in["command"].(string)
	if !ok || !slices.Contains(p.Commands, command) {
		return "the user did not permit this command, exactly as it is"
	}

	if later, given := in["run_in_background"]; given && later != false {
		return "a command may not outlive its turn"
	}

	return ""
}

// refusesPattern is for a search: its pattern can climb out of the folder.
func refusesPattern(in map[string]any) string {
	for _, field := range []string{"pattern", "glob"} {
		s, _ := in[field].(string)
		if field == "pattern" && in["output_mode"] != nil {
			continue // of text, not of file names
		}

		if filepath.IsAbs(s) || slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..") {
			return "it looks outside the agent's folder"
		}
	}

	return ""
}

// inside gives the names on the way from the agent's folder to path, as it is
// written and as its links lead, or why path is not in the folder.
func (p Permit) inside(path any) ([]string, string) {
	written, ok := path.(string)
	if !ok || written == "" {
		return nil, "it names no file"
	}

	if !filepath.IsAbs(written) {
		written = filepath.Join(p.Dir, written)
	}

	root, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		return nil, "parley cannot find the agent's folder"
	}

	real, err := resolve(written)
	if err != nil {
		return nil, "parley cannot tell where it leads"
	}

	names, ok := below(root, real)
	if !ok {
		return nil, "it is outside the agent's folder"
	}

	for _, dir := range []string{p.Dir, root} {
		if more, ok := below(dir, filepath.Clean(written)); ok {
			names = append(names, more...)
		}
	}

	return names, ""
}

// resolve is path with its links followed. The end of it may not exist yet.
func resolve(path string) (string, error) {
	path = filepath.Clean(path)
	real, err := filepath.EvalSymlinks(path)
	if err == nil {
		return real, nil
	}

	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	// A link to what is not there: a write would make it, there.
	if _, err := os.Lstat(path); err == nil {
		return "", fmt.Errorf("%s leads nowhere", path)
	}

	parent := filepath.Dir(path)
	if parent == path {
		return "", err
	}

	if parent, err = resolve(parent); err != nil {
		return "", err
	}

	return filepath.Join(parent, filepath.Base(path)), nil
}

// below splits path into its names under root.
func below(root, path string) ([]string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, false
	}

	return strings.Split(rel, string(filepath.Separator)), true
}

func isSettings(name string) bool {
	name = strings.ToLower(name) // a disk can take .GIT for .git
	return strings.HasPrefix(name, ".parley") || slices.Contains(settingsNames, name)
}
