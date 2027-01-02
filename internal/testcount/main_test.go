package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitKeepsAFlagWithItsValue(t *testing.T) {
	for _, c := range []struct{ args, flags, pkgs string }{
		{"", "", "./..."},
		{"-race", "-race", "./..."},
		{"-race -tags e2e ./pkg/a ./pkg/b", "-race -tags e2e", "./pkg/a ./pkg/b"},
		{"-coverprofile=c.out -run ^TestX$ ./...", "-coverprofile=c.out -run ^TestX$", "./..."},
		{"-timeout", "-timeout", "./..."},
	} {
		flags, pkgs := split(strings.Fields(c.args))
		if strings.Join(flags, " ") != c.flags || strings.Join(pkgs, " ") != c.pkgs {
			t.Errorf("split(%q) = %q, %q; want %q, %q", c.args, flags, pkgs, c.flags, c.pkgs)
		}
	}
}

func TestParseListGivesEachPackageItsOwnTests(t *testing.T) {
	got := parseList(strings.NewReader("TestA\nFuzzB\nok  \tm/one\t0.1s\n?   \tm/none\t[no test files]\nBenchmarkX\nTestC\nok  \tm/two\t0.1s\n"))
	want := map[string][]string{"m/one": {"TestA", "FuzzB"}, "m/two": {"TestC"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The case that this program is for: go test says ok, and a test that the
// package has did not run.
func TestATestThatNeverRanIsAFailure(t *testing.T) {
	const ok = `{"Action":"run","Package":"m/one","Test":"TestA"}
{"Action":"run","Package":"m/one","Test":"TestA/sub"}
{"Action":"pass","Package":"m/one","Test":"TestA"}
{"Action":"output","Package":"m/one","Output":"ok  \tm/one\t0.1s\n"}
{"Action":"pass","Package":"m/one"}
`
	const failed = `{"Action":"run","Package":"m/one","Test":"TestA"}
{"Action":"output","Package":"m/one","Test":"TestA/sub","Output":"the reason\n"}
{"Action":"fail","Package":"m/one","Test":"TestA"}
{"Action":"fail","Package":"m/one"}
`
	for name, c := range map[string]struct {
		events string
		tests  []string
		code   int
		says   string
	}{
		"each test ran":               {ok, []string{"TestA"}, 0, "1 of 1 tests ran"},
		"one test never ran":          {ok, []string{"TestA", "TestB"}, 1, "m/one ran 1 of 2 tests; never ran: TestB"},
		"a subtest is not a test":     {ok, []string{"TestA", "TestA/sub"}, 1, "never ran: TestA/sub"},
		"the package gave no event":   {"", []string{"TestA"}, 1, "never ran: TestA"},
		"a failed test, with its why": {failed, []string{"TestA"}, 1, "the reason"},
		"a package that did not build": {`{"Action":"fail","Package":"m/one"}`, nil, 1,
			"0 of 0 tests ran"},
	} {
		var out bytes.Buffer
		code := report(map[string][]string{"m/one": c.tests}, tally(strings.NewReader(c.events), &out), &out)
		if code != c.code || !strings.Contains(out.String(), c.says) {
			t.Errorf("%s: code %d, want %d, and %q in:\n%s", name, code, c.code, c.says, out.String())
		}
	}
}

// With a real module: the names come from the build, so a test behind a
// build tag counts only with the tag.
func TestListTestsReadsTheBuild(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":     "module m\n\ngo 1.25\n",
		"a_test.go":  "package m\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
		"b_test.go":  "//go:build extra\n\npackage m\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"c/c.go":     "package c\n",
		"c/README.x": "",
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Chdir(dir)
	t.Setenv("GOFLAGS", "")
	for flags, want := range map[string][]string{"": {"TestA"}, "-race -tags extra": {"TestA", "TestB"}} {
		got, err := listTests(strings.Fields(flags), []string{"./..."})
		if err != nil || !reflect.DeepEqual(got, map[string][]string{"m": want}) {
			t.Errorf("listTests(%q) = %v, %v; want %v", flags, got, err, want)
		}
	}
}
