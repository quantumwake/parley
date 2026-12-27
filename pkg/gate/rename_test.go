package gate

import (
	"strings"
	"testing"
)

// While the gate of a program is on, no line gives it another name. With the
// gate off, the line runs. X is the program and Y its words.
func TestNoOtherNameForAGatedProgram(t *testing.T) {
	const always = "!" // refused while any gate is on: the gate cannot read it
	for _, line := range []string{
		"alias k=X\nk Y", "alias k='X Y'; k", `alias "k=X"`, "alias a=ls k=X", "alias -g k=X", "alias -s yaml=X", `\alias k=X`, `alias k=\X`,
		"builtin alias k=X", "command alias k=X", "shopt -s expand_aliases; alias k=X", "alias k=/usr/bin/X", "alias k='cd /; X Y'",
		"alias k='npx X'", "alias k='env A=1 X'", "alias -g P='| X'", "eval 'alias k=X'", "bash -c 'alias k=X'", "trap 'alias k=X' EXIT",
		"k() { X Y; }; k", "function k { X Y; }; k", "hash -p /usr/bin/X k", "hash k=/usr/bin/X", "exec -a k X Y",
		"ln -s /usr/bin/X k", "cp /usr/bin/X k", "mv X k", "install /usr/bin/X k", "rsync /usr/bin/X k", "dd if=/usr/bin/X of=k",
		"ln -s $(which X) k", `ln -sf "$(command -v X)" k`, `cp "$(type -p X)" k`, "cp $commands[X] k", "cp =X k",
		`P=/usr/bin/X; cp "$P" k`, `P='X'; cp "/usr/bin/$P" k`, "for p in ls X; do cp /usr/bin/$p k; done",
		"cat /usr/bin/X > k", "cat < /usr/bin/X > k", "cat /usr/bin/X | tee k", `cat "$(which X)" > k`,
		always + `alias k="$N"`, always + "alias k='kub{e,}'", always + "alias e=eval", always + "alias s='sudo '", always + "alias b='bash -c'", always + "alias b=bash", always + "alias t=trap", always + "alias h=hash",
		always + "aliases[k]=X", always + "BASH_ALIASES[k]=X", always + "typeset 'aliases[k]=X'", always + "export 'aliases[k]=X'", always + "declare 'BASH_ALIASES[k]+=X'", always + `typeset "$n[k]=X"`, always + `typeset "al$n[k]=X"`, always + `typeset "aliases[$k]=X"`,
	} {
		for _, prog := range []struct{ name, words string }{{"kubectl", "get pods"}, {"helm", "list"}, {"gh", "pr merge 1 -R a/b"}, {"git", "push origin main"}, {"hub", "sync"}} {
			script, strict := strings.CutPrefix(line, always)
			script = strings.NewReplacer("X", prog.name, "Y", prog.words).Replace(script)
			kube := gateOfTool(prog.name) == KubernetesGate
			for _, s := range []struct {
				g    Gates
				runs bool
			}{
				{Gates{}, false},
				{Gates{GitHubOff: !kube, KubernetesOff: kube}, !strict},
				{Gates{GitHubOff: kube, KubernetesOff: !kube}, false},
				{Gates{Contexts: []string{"dev"}, KubernetesOff: !kube}, false},
				{Gates{GitHubOff: true, KubernetesOff: true}, true},
			} {
				if r := gated1(s.g, script); r.Allow != s.runs {
					t.Errorf("%+v: %q runs %v: %s", s.g, script, r.Allow, r.Reason)
				}
			}
		}
	}
}

// git and gh can start another program. With their own gate off, the gate of
// that program still counts.
func TestGitDoesNotRunAnotherGatedProgram(t *testing.T) {
	for _, line := range []string{
		"git config alias.k '!kubectl get'", "git -c alias.k='!kubectl get pods' k", "git config alias.k '!cd / && helm list'", "gh alias set k '!kubectl get'",
		"git rebase -x 'kubectl get pods' main", "git rebase --exec 'helm list' main", "git rebase --exec='kubectl get' main",
	} {
		if r := gated1(Gates{GitHubOff: true}, line); r.Allow || !strings.Contains(r.Reason, "[gate: kubernetes]") {
			t.Errorf("%s: %+v", line, r)
		}

		if r := gated1(Gates{GitHubOff: true, KubernetesOff: true}, line); !r.Allow {
			t.Errorf("each gate off: %s: %s", line, r.Reason)
		}
	}
}

// Lines that only look like it run.
func TestAnotherNameForAnUngatedProgram(t *testing.T) {
	for _, line := range []string{
		"alias", "alias k", "alias ll='ls -la'", "alias ..='cd ..'", `cp "$A" b`, `mv "$F" out/`, "which kubectl", "command -v kubectl && echo ok",
		"if command -v git >/dev/null; then echo y; fi", "cat README.md > x", "cat charts/helm.yaml > x", "cp docs/kubectl.md x", `V=$(cat VERSION); cp a "$V"`,
		`V=1; cp "$A" b`, "cat a | head -3 > b", "grep kubectl f > out", "export A=1 B=2", "echo 'a[1]=b'", "cat kubectl > x", "which kubectl; cp a b",
	} {
		if r := gated1(Gates{}, line); !r.Allow {
			t.Errorf("%s: %s", line, r.Reason)
		}
	}

	for _, line := range []string{"export arr[0]=1", "export arr[$i]=1", `declare "arr[0]=x"`, "git commit -m 'kubectl: a new flag'", "git commit -m 'use helm = 3'", "gh pr create --title 'helm chart' --body x", "git log --grep kubectl", "git commit -m '!kubectl is broken'"} {
		if r := gated1(Gates{GitHubOff: true}, line); !r.Allow {
			t.Errorf("%s: %s", line, r.Reason)
		}
	}
}

// eval runs a script. One that the gate cannot see is refused while a gate is on.
func TestEvalOfAScriptThatIsNotLiteral(t *testing.T) {
	for _, line := range []string{`eval "kubectl get pods $X"`, `eval "gh pr merge $X"`, `eval "$X"`, `eval gh pr merge "$N"`, "eval echo $X", `bash -c 'eval "$X"'`} {
		for _, g := range []Gates{{}, {GitHubOff: true}, {KubernetesOff: true}, {GitHubOff: true, Contexts: []string{"dev"}}} {
			if r := gated1(g, line); r.Allow {
				t.Errorf("%+v: it runs: %s", g, line)
			}
		}

		if r := gated1(Gates{GitHubOff: true, KubernetesOff: true}, line); !r.Allow {
			t.Errorf("each gate off: %s: %s", line, r.Reason)
		}
	}

	for _, line := range []string{"eval 'echo hi'", "eval ls -la", "watch -n1 tail $F"} {
		if r := gated1(Gates{}, line); !r.Allow {
			t.Errorf("%s: %s", line, r.Reason)
		}
	}
}
