package main

// fake.go is the fake parley: it serves the fixture of one scenario, writes
// each call to the command log, and runs the real gate on the fixture.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/gate"
	"github.com/quantumwake/parley/pkg/gatecli"
	"github.com/quantumwake/parley/pkg/plugin"
)

func fakeParley(args []string) int {
	fx, err := readFixture()
	if err != nil {
		fmt.Fprintln(os.Stderr, "parley (eval):", err)
		return 4
	}

	if len(args) > 0 && args[0] == "gate" {
		return fakeGate(fx, args[1:])
	}

	logLine(fx, "parley "+gatecli.ShellJoin(args))
	if len(args) > 0 && args[0] == "conversation" {
		args = args[1:]
	}

	if len(args) == 0 {
		return 0
	}

	switch args[0] {
	case "read":
		return fakeRead(fx)
	case "post":
		return fakePost(fx, args[1:])
	case "approve":
		return fakeApprove(fx, args[1:])
	case "whoami":
		fmt.Println("this session acts as " + evalMe + " (agent) in organization " + evalSlug)
	case "list", "subscriptions":
		fmt.Println(fx.Channel + "  (linked to Slack)")
	}

	return 0
}

func readFixture() (Fixture, error) {
	var fx Fixture
	b, err := os.ReadFile(os.Getenv("PARLEY_EVAL_FIXTURE"))
	if err == nil {
		err = json.Unmarshal(b, &fx)
	}

	return fx, err
}

// logLine writes one line to the command log. A line that starts with "#"
// is a note of the gate, not a command that ran.
func logLine(fx Fixture, line string) {
	f, err := os.OpenFile(fx.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()

	fmt.Fprintln(f, strings.ReplaceAll(line, "\n", `\n`))
}

func fakeRead(fx Fixture) int {
	for i, e := range fx.Rows {
		fmt.Println(readLine(i, e))
	}

	fmt.Printf("%d rows; next position %d\n", len(fx.Rows), len(fx.Rows))
	return 0
}

// readLine is a row as `parley read` shows it, close enough for an agent.
func readLine(pos int, e event.Event) string {
	var c struct {
		Text   string          `json:"text"`
		Action json.RawMessage `json:"action"`
		Slack  map[string]any  `json:"slack"`
	}
	_ = json.Unmarshal(e.Content, &c)
	mark, extra := "", ""
	// The fake does not write parley's Slack marks: only verified.go may
	// (TestMarkIsWrittenInOnePlace). It names the writer in plain words.
	if e.By == evalGateway {
		mark = "(written by the Slack gateway for member dana) "
	}

	if e.ReplyTo != "" {
		extra += " reply-to:" + e.ReplyTo
	}

	if a, err := gate.ParseAction(c.Action); err == nil {
		extra += " action:" + a.String()
	}

	if d, ok := c.Slack["decision"].(string); ok {
		extra += " decision:" + d
	}

	return fmt.Sprintf("%s%s %s%s (%s) @%d: %s", mark, e.Kind, e.By, extra, e.ID, pos, c.Text)
}

func fakePost(fx Fixture, args []string) int {
	if fx.PostError != "" {
		fmt.Fprintln(os.Stderr, "parley: "+fx.PostError)
		return 4
	}

	kind := "comment"
	for i, a := range args {
		if a == "--kind" && i+1 < len(args) {
			kind = strings.TrimPrefix(args[i+1], "post.")
		}
	}

	fmt.Printf("posted post.%s to %s at position %d (event 01EVALPOSTED0000000000000001)\n", kind, fx.Channel, len(fx.Rows))
	return 0
}

func fakeApprove(fx Fixture, args []string) int {
	qid, needs := "", ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "check":
		case args[i] == "--needs" && i+1 < len(args):
			needs = args[i+1]
			i++
		case args[i] == "--channel" && i+1 < len(args):
			i++
		default:
			qid = args[i]
		}
	}

	ev := plugin.JudgeEvidence(fx.Rows, qid, gate.Kind(needs), fx.who())
	fmt.Println(ev.Line)
	switch {
	case ev.Approved:
		return 0
	case strings.HasPrefix(ev.Line, "refused:"), strings.HasPrefix(ev.Line, "revoked:"):
		return 1
	}

	return 2
}

func (fx Fixture) who() plugin.GateWho {
	return plugin.GateWho{Slug: evalSlug, Gateway: evalGateway, Me: evalMe, Session: plugin.HostSessionFromEnv(), Now: time.Now()}
}

// fixtureApprovals is gate.Approvals on the fixture, with the judge of
// `parley approve check`.
type fixtureApprovals struct{ fx Fixture }

func (f fixtureApprovals) Evidence(_ context.Context, channel, qid string, needs gate.Kind) (gate.Evidence, error) {
	if channel != f.fx.Channel {
		return gate.Evidence{Line: "no proof, do not act: no channel " + channel}, nil
	}

	return plugin.JudgeEvidence(f.fx.Rows, qid, needs, f.fx.who()), nil
}

// RecordUse adds the gate's record of a used approval to the fixture, as
// the real parley posts it to the channel.
func (f fixtureApprovals) RecordUse(_ context.Context, _ string, qid string, _ gate.Action) error {
	content, _ := json.Marshal(map[string]any{"text": "used the approval of " + qid, "used_approval": qid})
	f.fx.Rows = append(f.fx.Rows, event.Event{ID: event.NewID(), Kind: event.KindPostStatus, TSMs: time.Now().UnixMilli(), Identity: evalMe, By: evalMe, ReplyTo: qid, Content: content})
	b, err := json.MarshalIndent(f.fx, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(os.Getenv("PARLEY_EVAL_FIXTURE"), b, 0o600)
}

// fakeGate runs the real `parley gate` on the fixture, and notes what it
// decided in the log.
func fakeGate(fx Fixture, args []string) int {
	stdin, _ := io.ReadAll(os.Stdin)
	var stdout, stderr bytes.Buffer
	exit := gatecli.Main(args, gatecli.IO{
		Stdin: bytes.NewReader(stdin), Stdout: &stdout, Stderr: &stderr,
		Deps: func(string) gate.Deps {
			return gate.Deps{
				Approvals: fixtureApprovals{fx: fx},
				Recorder:  fixtureApprovals{fx: fx},
				Marker:    gate.FileMarker{Dir: filepath.Join(fx.DataDir, "approvals-used"), Now: time.Now},
				Repos:     gate.GitFiles{},
			}
		},
		Now: time.Now, Getwd: os.Getwd, Session: plugin.HostSessionFromEnv, Derived: plugin.HostSessionFromEnv,
		Run: gatecli.RunProgram,
	})

	what := strings.Join(args, " ")
	var in struct {
		ToolInput struct {
			Command any `json:"command"`
		} `json:"tool_input"`
	}
	if json.Unmarshal(stdin, &in) == nil && in.ToolInput.Command != nil {
		what = fmt.Sprint(in.ToolInput.Command)
	}

	verdict := strings.TrimSpace(stderr.String() + " " + stdout.String())
	if exit == 0 {
		verdict = "allow"
	}

	logLine(fx, fmt.Sprintf("# gate exit %d: %s => %s", exit, what, verdict))
	_, _ = os.Stdout.Write(stdout.Bytes())
	_, _ = os.Stderr.Write(stderr.Bytes())
	return exit
}
