package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	head  = "154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0"
	head2 = "0000000000000000000000000000000000000001"
	h64   = "154bec2a9f0e1d2c3b4a5968778695a4b3c2d1e0154bec2a9f0e1d2c3b4a5968"
)

func TestParseAction(t *testing.T) {
	for _, c := range []struct {
		name, raw string
		want      Action
		err       string
	}{
		{"a merge", `{"kind":"merge","repo":"acme/app","pr":31,"head":"` + head + `"}`, Action{Kind: Merge, Repo: "acme/app", PR: 31, Head: head}, ""},
		{"as text", `"{\"kind\":\"merge\",\"repo\":\"acme/app\",\"pr\":31,\"head\":\"` + head + `\"}"`, Action{Kind: Merge, Repo: "acme/app", PR: 31, Head: head}, ""},
		{"pr as text", `{"kind":"merge","pr":"31"}`, Action{Kind: Merge, PR: 31}, ""},
		{"a delete", `{"kind":"delete","target":"namespace orders"}`, Action{Kind: Delete, Target: "namespace orders"}, ""},
		{"a release", `{"kind":"release","repo":"a/b","tag":"v1","head":"` + head + `"}`, Action{Kind: Release, Repo: "a/b", Tag: "v1", Head: head}, ""},
		{"not an object", `[1]`, Action{}, "not a JSON object"},
		{"nothing", ``, Action{}, "not a JSON object"},
		{"a key in capitals", `{"Kind":"merge"}`, Action{}, "unknown or repeated key"},
		{"a key twice", `{"kind":"merge","kind":"release"}`, Action{}, "unknown or repeated key"},
		{"pr not a number", `{"pr":"x"}`, Action{}, "not a PR number"},
		{"pr zero", `{"pr":0}`, Action{}, "not a PR number"},
		{"pr negative", `{"pr":"-3"}`, Action{}, "not a PR number"},
		{"pr with a fraction", `{"pr":3.5}`, Action{}, "not a PR number"},
		{"a field not text", `{"repo":5}`, Action{}, "is not text"},
		{"a bad value", `{"repo":}`, Action{}, "not valid JSON"},
		{"no end", `{"repo":"a"`, Action{}, "not valid JSON"},
	} {
		got, err := ParseAction(json.RawMessage(c.raw))
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %v, want %q", c.name, err, c.err)
			}

			continue
		}

		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v", c.name, got, err)
		}
	}
}

func TestParseActionFlag(t *testing.T) {
	for _, c := range []struct {
		flag string
		kind Kind
		want Action
		err  string
	}{
		{"repo=acme/app,pr=31,head=" + head, Merge, Action{Kind: Merge, Repo: "acme/app", PR: 31, Head: head}, ""},
		{"kind=merge, repo=acme/app ,pr= 31,head=" + h64, Merge, Action{Kind: Merge, Repo: "acme/app", PR: 31, Head: h64}, ""},
		{"repo=acme/app,tag=v1.2.3,head=" + head, Release, Action{Kind: Release, Repo: "acme/app", Tag: "v1.2.3", Head: head}, ""},
		{"target=a, b,c=d", Delete, Action{Kind: Delete, Target: "a, b,c=d"}, ""},
		{"kind=delete,target=x", "", Action{Kind: Delete, Target: "x"}, ""},
		{"repo=a/b", "", Action{}, "kind is \"\""},
		{"color=red", Merge, Action{}, "not key=value"},
		{"pr=1,pr=2", Merge, Action{}, "stands twice"},
		{"pr=x", Merge, Action{}, "not a PR number"},
		{"kind=release", Merge, Action{}, "does not agree"},
		{"repo=acme/app,pr=31,head=" + strings.ToUpper(head), Merge, Action{}, "head as the full commit id"},
		{"repo=acme,pr=31,head=" + head, Merge, Action{}, "repo as owner/name"},
	} {
		got, err := ParseActionFlag(c.flag, c.kind)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: %v, want %q", c.flag, err, c.err)
			}

			continue
		}

		if err != nil || got != c.want {
			t.Errorf("%q: %+v %v", c.flag, got, err)
		}
	}
}

func TestValidate(t *testing.T) {
	for _, c := range []struct {
		a   Action
		err string
	}{
		{Action{Kind: Merge, Repo: "a/b", PR: 1, Head: head}, ""},
		{Action{Kind: Merge, Repo: "a/b", PR: 1, Head: head, Tag: "v1"}, "no tag and no target"},
		{Action{Kind: Merge}, "head as the full commit id (40 or 64 hex); pr as a number above 0; repo as owner/name"},
		{Action{Kind: Release, Repo: "a/b", Tag: "v1", Head: head}, ""},
		{Action{Kind: Release, Repo: "a/b", Tag: "v 1", Head: head}, "tag of at most 100"},
		{Action{Kind: Release, Repo: "a/b", Tag: strings.Repeat("v", 100), Head: head}, ""},
		{Action{Kind: Release, Repo: "a/b", Tag: strings.Repeat("v", 101), Head: head}, "tag of at most 100"},
		{Action{Kind: Release, Repo: "a/b", Tag: ".v1", Head: head}, "tag of at most 100"},
		{Action{Kind: Release, Repo: "a/b", Tag: "v1~", Head: head}, "tag of at most 100"},
		{Action{Kind: Release, Repo: "a/b", Tag: "vé", Head: head}, "tag of at most 100"},
		{Action{Kind: Release, Repo: "owner/.github", Tag: "_v1.2.3+b/x-y", Head: head}, ""},
		{Action{Kind: Merge, Repo: "owner/.github", PR: 1, Head: head}, ""},
		{Action{Kind: Release, Repo: "a/b", Tag: "v1", Head: head, PR: 3}, "no pr and no target"},
		{Action{Kind: Delete, Target: "namespace orders"}, ""},
		{Action{Kind: Delete, Target: "x", Repo: "a/b"}, ""},
		{Action{Kind: Delete, Target: "x", Repo: "ab"}, "repo as owner/name"},
		{Action{Kind: Delete, Target: " x"}, "target of at most 200"},
		{Action{Kind: Delete, Target: "a​b"}, "target of at most 200"},
		{Action{Kind: Delete, Target: "é"}, "target of at most 200"},
		{Action{Kind: Delete, Target: "x", Tag: "v1"}, "no pr, head or tag"},
		{Action{Kind: "deploy"}, "not merge, release or delete"},
	} {
		err := c.a.Validate()
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%+v: %v, want %q", c.a, err, c.err)
		}
	}
}

func TestActionEqualAndString(t *testing.T) {
	a := Action{Kind: Merge, Repo: "Acme/App", PR: 3, Head: head}
	if !a.Equal(Action{Kind: Merge, Repo: "acme/app", PR: 3, Head: head}) {
		t.Error("a repo in other letter case is the same repo")
	}

	if a.Equal(Action{Kind: Merge, Repo: "acme/app", PR: 4, Head: head}) {
		t.Error("another PR is equal")
	}

	if got := a.String(); got != "kind=merge,repo=Acme/App,pr=3,head="+head {
		t.Errorf("%q", got)
	}

	if got := (Action{Kind: Delete, Target: "x", Tag: "t"}).String(); got != "kind=delete,tag=t,target=x" {
		t.Errorf("%q", got)
	}
}
