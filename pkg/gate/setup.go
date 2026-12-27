package gate

// setup.go is the short list of usual lines that set up a shell. They run, word
// for word as here, while a gate is on.

import (
	"regexp"
	"strings"
)

// setupCommands is the list. A tool that prints what a person or a file tells it
// must never be here.
var setupCommands = func() map[string]bool {
	out := map[string]bool{}
	for _, c := range []string{
		"ssh-agent", "ssh-agent -s",
		"brew shellenv", "/opt/homebrew/bin/brew shellenv", "/usr/local/bin/brew shellenv", "/home/linuxbrew/.linuxbrew/bin/brew shellenv",
		"pyenv init -", "pyenv init --path", "pyenv virtualenv-init -", "rbenv init -", "nodenv init -",
		"fnm env", "fnm env --use-on-cd", "opam env", "conda shell.posix hook",
	} {
		out[c] = true
	}

	for _, shell := range []string{"bash", "zsh"} {
		for _, c := range []string{
			"brew shellenv SHELL", "direnv hook SHELL", "direnv export SHELL", "mise activate SHELL", "mise activate SHELL --shims",
			"pyenv init - SHELL", "rbenv init - SHELL", "nodenv init - SHELL", "fnm env --shell SHELL", "fnm env --use-on-cd --shell SHELL",
			"conda shell.SHELL hook", "starship init SHELL", "zoxide init SHELL",
		} {
			out[strings.ReplaceAll(c, "SHELL", shell)] = true
		}
	}

	return out
}()

// setsUpShell says whether args are one command of the list.
func setsUpShell(args []Word) bool {
	return len(args) == 1 && args[0].Text == "" && setupCommands[strings.TrimSpace(args[0].Sub)]
}

// redefines finds what can make a tool of the list another program.
var redefines = regexp.MustCompile(`\(\s*\)|\b(?:function|alias|functions|aliases)\b`)
