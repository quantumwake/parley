package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/internal/termui"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/plugin"
)

// call is one program the upgrade ran, with the script it was given read
// at the time (the upgrade deletes it after).
type call struct {
	name   string
	args   []string
	script string
}

// fakeUpgrade is the outside world of `parley upgrade`: a fake install
// script server, a recording runner and a claude that is or is not here.
// Nothing real is downloaded or run.
func fakeUpgrade(t *testing.T, claude, pluginInstalled bool, fail string) (upgradeDeps, *[]call, *atomic.Int32) {
	t.Helper()
	isolatedProfiles(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("User-Agent") != installerUserAgent {
			http.Error(w, "wrong agent "+r.Header.Get("User-Agent"), http.StatusTeapot)
			return
		}
		_, _ = w.Write([]byte("#!/bin/sh\necho fake installer\n"))
	}))
	t.Cleanup(srv.Close)

	var calls []call
	fakeBin := t.TempDir()
	d := upgradeDeps{
		scriptURL: srv.URL + "/install.sh",
		client:    func() *http.Client { return srv.Client() },
		run: func(_ context.Context, name string, args []string, stdout, _ io.Writer) error {
			c := call{name: name, args: args}
			if name == "sh" && len(args) > 0 {
				b, _ := os.ReadFile(args[0])
				c.script = string(b)
			}
			calls = append(calls, c)
			if fail != "" && (name == fail || filepath.Base(name) == fail) {
				return errors.New("exit status 1")
			}
			_, _ = io.WriteString(stdout, "("+filepath.Base(name)+" ran)\n")
			return nil
		},
		lookPath: func(name string) (string, error) {
			if name == "claude" && claude {
				return filepath.Join(fakeBin, "claude"), nil
			}
			return "", errors.New("not found")
		},
		plugin: func() bool { return pluginInstalled },
		goos:   "darwin",
	}

	return d, &calls, &hits
}

func TestUpgradeRunsTheInstallerThenThePlugin(t *testing.T) {
	d, calls, hits := fakeUpgrade(t, true, true, "")
	var out, errs bytes.Buffer
	if err := runUpgrade(context.Background(), []string{"--verbose"}, d, &out, &errs); err != nil {
		t.Fatalf("%v\n%s%s", err, out.String(), errs.String())
	}

	if hits.Load() != 1 || len(*calls) != 2 {
		t.Fatalf("hits %d, calls %+v", hits.Load(), *calls)
	}

	sh, claude := (*calls)[0], (*calls)[1]
	if sh.name != "sh" || len(sh.args) != 2 || sh.args[1] != "--verbose" || !strings.Contains(sh.script, "fake installer") {
		t.Fatalf("installer call %+v", sh)
	}

	if filepath.Base(claude.name) != "claude" || strings.Join(claude.args, " ") != "plugin update parley@parley" {
		t.Fatalf("plugin call %+v", claude)
	}

	if _, err := os.Stat(sh.args[0]); !os.IsNotExist(err) {
		t.Fatalf("the downloaded script was left behind: %v", err)
	}

	got := out.String()
	for _, want := range []string{"✓ downloaded the installer", "✓ installed the newest parley", "✓ updated the Claude Code plugin", "restart the agent sessions"} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	t.Logf("parley upgrade --verbose (fakes):\n%s", got)
}

func TestUpgradeWithoutClaudeSkipsThePlugin(t *testing.T) {
	for _, c := range []struct {
		claude, plugin bool
		want           string
	}{
		{false, false, "Claude Code not found"},
		{true, false, "parley@parley is not installed"},
	} {
		d, calls, _ := fakeUpgrade(t, c.claude, c.plugin, "")
		var out, errs bytes.Buffer
		if err := runUpgrade(context.Background(), nil, d, &out, &errs); err != nil {
			t.Fatal(err)
		}

		if len(*calls) != 1 || (*calls)[0].name != "sh" || len((*calls)[0].args) != 1 || !strings.Contains(out.String(), c.want) {
			t.Fatalf("calls %+v\n%s", *calls, out.String())
		}
	}
}

func TestUpgradeStopsWhenTheInstallerFails(t *testing.T) {
	d, calls, _ := fakeUpgrade(t, true, true, "sh")
	var out, errs bytes.Buffer
	err := runUpgrade(context.Background(), nil, d, &out, &errs)
	if err == nil || len(*calls) != 1 || !strings.Contains(errs.String(), "✗ the installer failed") || !strings.Contains(errs.String(), clientver.InstallCommand) {
		t.Fatalf("err %v, calls %+v\n%s", err, *calls, errs.String())
	}

	// A download that fails runs nothing.
	d, calls, _ = fakeUpgrade(t, true, true, "")
	d.scriptURL += "-missing"
	d.client = func() *http.Client {
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline")
		})}
	}
	errs.Reset()
	if err := runUpgrade(context.Background(), nil, d, &out, &errs); err == nil || len(*calls) != 0 || !strings.Contains(errs.String(), "could not download the installer") {
		t.Fatalf("err %v, calls %+v\n%s", err, *calls, errs.String())
	}
}

// A page that is not the installer (a 404, a 500, a portal's 302 target)
// is never given to sh, nor an empty file.
func TestUpgradeRunsNoPageButTheInstaller(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
	}{{http.StatusNotFound, "#!/bin/sh\necho not found page\n"}, {http.StatusInternalServerError, "oops"}, {http.StatusOK, ""}} {
		d, calls, _ := fakeUpgrade(t, true, true, "")
		d.client = func() *http.Client {
			return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: c.status, Status: http.StatusText(c.status), Body: io.NopCloser(strings.NewReader(c.body)), Header: http.Header{}}, nil
			})}
		}

		var out, errs bytes.Buffer
		if err := runUpgrade(context.Background(), nil, d, &out, &errs); err == nil || len(*calls) != 0 || !strings.Contains(errs.String(), "could not download the installer") {
			t.Errorf("HTTP %d with %q: err %v, calls %+v\n%s", c.status, c.body, err, *calls, errs.String())
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// An agent session may not change the machine: it is told the command
// for the person, and nothing is downloaded or run.
func TestUpgradeIsRefusedInAnAgentSession(t *testing.T) {
	d, calls, hits := fakeUpgrade(t, true, true, "")
	upgradeCmdWorld(t) // a fake release list for --check below: never GitHub, never gh
	t.Setenv("CLAUDECODE", "1")
	var out, errs bytes.Buffer
	err := runUpgrade(context.Background(), nil, d, &out, &errs)
	if !errors.Is(err, plugin.ErrActAsRefused) || len(*calls) != 0 || hits.Load() != 0 {
		t.Fatalf("err %v, calls %+v, hits %d", err, *calls, hits.Load())
	}

	if !strings.Contains(errs.String(), "Ask the user to run this in their own terminal:\n  parley upgrade") {
		t.Fatalf("stderr %q", errs.String())
	}

	// --check changes nothing, so an agent may run it.
	out.Reset()
	if err := runUpgrade(context.Background(), []string{"--check"}, d, &out, &errs); err != nil || !strings.Contains(out.String(), "on this machine") {
		t.Fatalf("--check in an agent session: %v\n%s", err, out.String())
	}
}

func TestUpgradeCheckReportsAndChangesNothing(t *testing.T) {
	_, hits, _ := upgradeCmdWorld(t) // build 0.3.105, latest 0.3.106
	d, calls, dl := fakeUpgrade(t, true, true, "")
	var out, errs bytes.Buffer
	if err := runUpgrade(context.Background(), []string{"--check"}, d, &out, &errs); err != nil {
		t.Fatal(err)
	}

	got := out.String()
	if hits.Load() != 1 || len(*calls) != 0 || dl.Load() != 0 ||
		!strings.Contains(got, "parley 0.3.105 on this machine") || !strings.Contains(got, "latest release: 0.3.106") || !strings.Contains(got, "! parley 0.3.106 is released: run `parley upgrade`") {
		t.Fatalf("release hits %d, calls %+v\n%s", hits.Load(), *calls, got)
	}
	t.Logf("parley upgrade --check (fakes):\n%s", got)

	if err := runUpgrade(context.Background(), []string{"--nope"}, d, &out, &errs); err == nil || !strings.Contains(err.Error(), "usage: parley upgrade") {
		t.Fatalf("an unknown flag: %v", err)
	}
}

func TestTheTooOldMessage(t *testing.T) {
	var b bytes.Buffer
	printTooOld(&b, &clientver.ErrClientTooOld{Version: "0.9.2", Min: "0.10.0"})
	want := "✗ parley 0.9.2 is too old for this directory; it needs 0.10.0 or newer.\n" +
		"  Update parley:   parley upgrade\n" +
		"  or by hand:      " + clientver.InstallCommand + "\n" +
		"                   claude plugin update parley@parley   (then restart the agent sessions)\n"
	if b.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", b.String(), want)
	}
	t.Logf("the too-old message:\n%s", b.String())

	// On a terminal it has colour, and the same words.
	newPrinter = func(w io.Writer) *termui.Printer { return termui.NewStyled(w, true) }
	t.Cleanup(func() { newPrinter = termui.New })
	b.Reset()
	printTooOld(&b, &clientver.ErrClientTooOld{Version: "0.9.2", Min: "0.10.0", Message: "the directory needs 0.10.0"})
	if !strings.Contains(b.String(), "\x1b[") || !strings.Contains(b.String(), "the directory says: the directory needs 0.10.0") {
		t.Fatalf("styled: %q", b.String())
	}
}

// The commands that must keep working while parley is too old: version
// and status report it and exit 0; a command that talks to the directory
// stops before it sends anything.
func TestTooOldStopsDirectoryCommandsOnly(t *testing.T) {
	isolatedProfiles(t)
	prevVersion, prevClient := version, plugin.ClientVersion
	version, plugin.ClientVersion = "0.9.2\n", "0.9.2"
	clientver.Reset()
	t.Cleanup(func() {
		version, plugin.ClientVersion = prevVersion, prevClient
		clientver.Reset()
	})

	var hits atomic.Int32
	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/api/v1/version" {
			_, _ = w.Write([]byte(`{"version":"v0.6.0","min_clients":{"parley":"0.10.0"}}`))
			return
		}
		w.WriteHeader(http.StatusUpgradeRequired)
	}))
	t.Cleanup(dir.Close)
	t.Setenv("STATEFS_DIRECTORY", dir.URL)
	t.Setenv("STATEFS_AI_DATA", t.TempDir())

	// `parley version` learns the floor from the version route and says
	// what to do; it does not fail.
	_, errOut := captureOutput(t, func() error { return cmdVersion(context.Background(), nil) })
	if !strings.Contains(errOut, "parley 0.9.2 is older than the 0.10.0 this statefs requires; update it with `parley upgrade`") {
		t.Fatalf("version: %q", errOut)
	}

	// Now known: a directory command stops before sending anything.
	env := plugin.EnvFromProcess()
	f, err := identityfile.Generate("ana")
	if err != nil {
		t.Fatal(err)
	}

	if err := identityfile.Write(env.IdentityPath, f); err != nil {
		t.Fatal(err)
	}

	before := hits.Load()
	err = cmdWhoami(context.Background(), nil)
	if e, ok := clientver.AsTooOld(err); !ok || !e.Local || hits.Load() != before {
		t.Fatalf("whoami: %v; requests %d -> %d", err, before, hits.Load())
	}

	// status reports it and goes on.
	out, _ := captureOutput(t, func() error { statusUpgrade(context.Background(), env, os.Stdout); return nil })
	if !strings.Contains(out, "upgrade:    parley 0.9.2 is too old for this directory; it needs 0.10.0 or newer: run `parley upgrade`") {
		t.Fatalf("status: %q", out)
	}

	// help is local.
	if err := cmdHelp([]string{"upgrade"}, io.Discard); err != nil {
		t.Fatal(err)
	}
}
