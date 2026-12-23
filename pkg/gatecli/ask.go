package gatecli

// ask.go says when the hook may answer "ask": the CLI then shows its own
// question, and the person at the terminal answers it.
//
// A CLI that does not know "ask" runs the command. So the gate asks only when
// the input of the hook proves a CLI, and a mode of it, that is known to ask.
// The name in the hook command is no proof: Codex loads the hooks of a Claude
// plugin too, and Codex does not ask.

// askModes are the permission modes in which each CLI asks a person.
//
//   - Claude Code: not bypassPermissions, where its documents do not say that
//     the prompt appears, and not dontAsk, which shows none.
//   - Grok: only a person answers the prompt of a hook, in each mode.
var askModes = map[string]map[string]bool{
	"claude": {"default": true, "acceptEdits": true, "plan": true, "auto": true},
	"grok":   {"default": true, "acceptEdits": true, "plan": true, "auto": true, "bypassPermissions": true},
}

// asker is the CLI that sent the input, when it is one that asks; else "".
func (in hookInput) asker(host string) string {
	switch {
	case host != "claude" && host != "grok":
		return ""
	case in.TurnID != "" || in.ConversationID != "" || in.CursorVersion != "":
		return "" // Codex or Cursor
	case in.HookEventNameCamel != "" && in.SessionIDCamel != "":
		return "grok" // it also runs the hooks of a Claude plugin
	case host == "claude" && in.PromptID != "" && in.HookEventName == "PreToolUse":
		return "claude"
	}

	return ""
}

// canAsk says whether a person answers when this hook says "ask".
func (in hookInput) canAsk(host string) bool {
	return askModes[in.asker(host)][firstNonEmpty(in.PermissionMode, in.PermissionModeCamel)]
}

// inDir says whether cwd in the input is where the shell is now, also after a cd
// in an earlier command. A test with Claude Code 2.1.353 shows it, in the main
// session and in a sub-agent. For the other CLIs nothing shows it.
func (in hookInput) inDir(host string) bool {
	return in.Cwd != "" && in.asker(host) == "claude"
}
