// testcount runs the tests and fails when a test the build defines never
// ran. A test that ends the test process, by exec or os.Exit, leaves the
// rest of its package unrun while `go test` still reports ok: once a
// test did that, 89 of pkg/plugin's 361 tests never ran in CI and nobody
// saw it.
//
//	go run ./internal/testcount [go test flags] [packages]
//
// It asks `go test -list` which tests each package compiles, runs
// `go test -json` with the same flags, and fails if any package fails or
// any listed test has no run event.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

var testName = regexp.MustCompile(`^(Test|Fuzz)[A-Za-z0-9_]*$`)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		args = []string{"./..."}
	}
	flags, pkgs := split(args)

	want, err := listTests(flags, pkgs)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testcount: list:", err)
		os.Exit(2)
	}

	cmd := exec.Command("go", append(append([]string{"test", "-json"}, flags...), pkgs...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "testcount:", err)
		os.Exit(2)
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "testcount:", err)
		os.Exit(2)
	}
	r := tally(out, os.Stdout)
	runErr := cmd.Wait()

	if code := report(want, r, os.Stdout); code != 0 || runErr != nil {
		if code == 0 {
			code = 1
		}
		os.Exit(code)
	}
}

// split separates go test flags from package patterns: a package is an
// argument that does not start with "-" and is not a flag's value.
func split(args []string) (flags, pkgs []string) {
	takesValue := map[string]bool{"-run": true, "-skip": true, "-tags": true, "-timeout": true, "-count": true, "-parallel": true, "-p": true}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if takesValue[a] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pkgs = append(pkgs, a)
	}
	if len(pkgs) == 0 {
		pkgs = []string{"./..."}
	}
	return flags, pkgs
}

// listTests answers, per package import path, the tests its test binary
// defines for this build (build tags included).
func listTests(flags, pkgs []string) (map[string][]string, error) {
	var keep []string
	for i := 0; i < len(flags); i++ {
		if flags[i] == "-tags" && i+1 < len(flags) {
			keep = append(keep, flags[i], flags[i+1])
			i++
		}
	}
	cmd := exec.Command("go", append(append(append([]string{"test"}, keep...), "-list", "^(Test|Fuzz)"), pkgs...)...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return parseList(&buf), nil
}

// parseList reads `go test -list` output: the names a package defines,
// then a line naming the package.
func parseList(r io.Reader) map[string][]string {
	want := map[string][]string{}
	var names []string
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if testName.MatchString(line) {
			names = append(names, line)
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "ok" || f[0] == "?" || f[0] == "FAIL") {
			if len(names) > 0 {
				want[f[1]] = names
			}
			names = nil
		}
	}
	return want
}

type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

type result struct {
	ran    map[string]map[string]bool // package -> top-level tests with a run event
	failed map[string]bool            // packages that failed
	output map[string][]string        // package/test -> its output, for failures
	bad    []string                   // failed tests, as package.test
}

// tally reads go test -json, prints each package's ok or FAIL line and each
// failed test's output, and answers what ran.
func tally(r io.Reader, w io.Writer) result {
	res := result{ran: map[string]map[string]bool{}, failed: map[string]bool{}, output: map[string][]string{}}
	dec := json.NewDecoder(r)
	for {
		var e event
		if err := dec.Decode(&e); err != nil {
			break
		}
		top := e.Test != "" && !strings.Contains(e.Test, "/")
		key := e.Package + "." + e.Test
		switch {
		case e.Action == "run" && top:
			if res.ran[e.Package] == nil {
				res.ran[e.Package] = map[string]bool{}
			}
			res.ran[e.Package][e.Test] = true
		case e.Action == "output" && e.Test != "":
			root, _, _ := strings.Cut(e.Test, "/")
			k := e.Package + "." + root
			res.output[k] = append(res.output[k], e.Output)
		case e.Action == "fail" && top:
			res.bad = append(res.bad, key)
			for _, line := range res.output[key] {
				fmt.Fprint(w, line)
			}
		case e.Action == "output" && e.Test == "" && (strings.HasPrefix(e.Output, "ok ") || strings.HasPrefix(e.Output, "FAIL") || strings.HasPrefix(e.Output, "?")):
			fmt.Fprint(w, e.Output)
		case e.Action == "fail" && e.Test == "":
			res.failed[e.Package] = true
		}
	}
	return res
}

// report prints what did not run and answers the exit code.
func report(want map[string][]string, res result, w io.Writer) int {
	code := 0
	pkgs := make([]string, 0, len(want))
	for p := range want {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	total, ran := 0, 0
	for _, p := range pkgs {
		var missing []string
		for _, name := range want[p] {
			total++
			if res.ran[p][name] {
				ran++
			} else {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			code = 1
			fmt.Fprintf(w, "testcount: %s ran %d of %d tests; never ran: %s\n", p, len(want[p])-len(missing), len(want[p]), strings.Join(missing, ", "))
		}
	}
	if len(res.bad) > 0 || len(res.failed) > 0 {
		code = 1
	}
	fmt.Fprintf(w, "testcount: %d of %d tests ran\n", ran, total)
	return code
}
