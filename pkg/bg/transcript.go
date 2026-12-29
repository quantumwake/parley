package bg

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ClaudeTranscript is the file that Claude Code writes of a session. It has a
// prompt when the turn begins, so it tells whether the agent read a post, also
// when parley itself was killed.
type ClaudeTranscript struct {
	Config  string // Claude Code's folder: ~/.claude, or CLAUDE_CONFIG_DIR
	Session string
}

// Has implements seat.Transcript. Only a prompt counts: the agent can also meet
// the text in a file that it reads.
func (t ClaudeTranscript) Has(_ context.Context, text string) (bool, error) {
	projects := filepath.Join(t.Config, "projects")
	// With no such folder this looks in the wrong place, and "not read" would
	// give the agent the post a second time.
	if _, err := os.Stat(projects); err != nil {
		return false, fmt.Errorf("bg: the sessions of Claude Code: %w", err)
	}

	files, err := filepath.Glob(filepath.Join(projects, "*", t.Session+".jsonl"))
	if err != nil {
		return false, err
	}

	for _, file := range files {
		if has, err := promptIn(file, text); has || err != nil {
			return has, err
		}
	}

	return false, nil
}

func promptIn(file, text string) (bool, error) {
	f, err := os.Open(file)
	if err != nil {
		return false, err
	}

	defer func() { _ = f.Close() }()
	quoted, err := json.Marshal(text)
	if err != nil {
		return false, err
	}

	inJSON := string(quoted[1 : len(quoted)-1])
	for r := bufio.NewReader(f); ; {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}

		if strings.Contains(line, inJSON) && isPrompt(line, text) {
			return true, nil
		}

		if err != nil {
			return false, nil
		}
	}
}

// isPrompt says whether line is a prompt with text in it. A line that was cut
// in the middle counts: the turn had begun.
func isPrompt(line, text string) bool {
	var row struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal([]byte(line), &row) != nil {
		return true
	}

	if row.Type != "user" {
		return false
	}

	var whole string
	if json.Unmarshal(row.Message.Content, &whole) == nil {
		return strings.Contains(whole, text)
	}

	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(row.Message.Content, &parts) // of another shape: no prompt
	for _, p := range parts {
		if p.Type == "text" && strings.Contains(p.Text, text) {
			return true
		}
	}

	return false
}
