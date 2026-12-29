package main

// bg.go is `parley bg`: agents with no terminal, which a post wakes (pkg/seat
// runs one, pkg/bg joins it to the channels).

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/quantumwake/parley/pkg/bg"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/plugin"
	"github.com/quantumwake/parley/pkg/profile"
	bgseat "github.com/quantumwake/parley/pkg/seat"
)

const (
	bgUsage = "parley bg start --name <name> --channel <channel> | list | stop <name> | resume <name> | send <name> --text <text> | logs <name>"

	bgStartWait = time.Minute
	bgStopWait  = 30 * time.Second
)

var (
	errBgOff    = errors.New("background agents are off. To turn them on: parley enable " + plugin.BackgroundFeature)
	errBgPerson = errors.New("only a person starts or resumes a background agent, and this is an agent session: ask your user to run it in their own terminal")
)

// bgPlan is what the person asked for, and what each later run takes up.
type bgPlan struct {
	Name     string       `json:"name"`
	Session  string       `json:"session"`
	Dir      string       `json:"dir"`
	Repo     string       `json:"repo,omitempty"` // whose worktree Dir is; "" with --here
	Channels []bg.Channel `json:"channels"`
	From     []string     `json:"from"` // the identities that can wake it
	Commands []string     `json:"commands,omitempty"`
	Model    string       `json:"model,omitempty"`
	Profile  string       `json:"profile,omitempty"`
}

func (p bgPlan) channelNames() string {
	names := make([]string, len(p.Channels))
	for i, c := range p.Channels {
		names[i] = c.Name
	}

	return strings.Join(names, ", ")
}

func bgHome() bg.Home { return bg.Home(filepath.Join(profile.Home(), "bg")) }

func cmdBg(ctx context.Context, args []string, w io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: " + bgUsage)
	}

	if args[0] == "start" {
		return bgStart(ctx, args[1:], w)
	}

	if args[0] == "list" && len(args) == 1 {
		return bgList(w)
	}

	if !slices.Contains([]string{"stop", "resume", "send", "logs"}, args[0]) || len(args) < 2 {
		return errors.New("usage: " + bgUsage)
	}

	a, plan, err := bgAgent(args[1])
	if err != nil {
		return err
	}

	// The agent belongs to the profile that it was started with, whatever folder
	// this is run in.
	if plan.Profile != "" {
		plugin.SetProfileFlag(plan.Profile)
		netfence.Set(plugin.CurrentProfile().Policy())
	}

	if args[0] == "send" {
		return bgSend(ctx, plan, args[2:], w)
	}

	if len(args) > 2 {
		return errors.New("usage: " + bgUsage)
	}

	switch args[0] {
	case "stop":
		return bgStop(a, w)
	case "resume":
		return bgResume(ctx, a, w)
	default:
		return bgLogs(a, w)
	}
}

// bgAgent is an agent that was started once.
func bgAgent(name string) (a bg.Agent, plan bgPlan, err error) {
	if a, err = bgHome().Agent(name); err != nil {
		return a, plan, err
	}

	if err := a.Plan().Read(&plan); err != nil {
		return a, plan, err
	}

	if plan.Name == "" {
		return a, plan, fmt.Errorf("there is no background agent %q: parley bg list", name)
	}

	return a, plan, nil
}

func bgMayStart() error {
	if plugin.AgentHost() != "" {
		return errBgPerson
	}

	if runtime.GOOS == "windows" {
		return errors.New("background agents run on macOS and Linux only")
	}

	if !plugin.BackgroundOn(plugin.EnvFromProcess()) {
		return errBgOff
	}

	return nil
}

func bgStart(ctx context.Context, args []string, w io.Writer) error {
	var plan bgPlan
	var channels, from []string
	fs := flag.NewFlagSet("bg start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&plan.Name, "name", "", "")
	fs.StringVar(&plan.Model, "model", "", "")
	here := fs.Bool("here", false, "")
	fs.Func("channel", "", func(s string) error { channels = append(channels, s); return nil })
	fs.Func("from", "", func(s string) error { from = append(from, s); return plugin.WriterName(s) })
	fs.Func("allow", "", func(s string) error { plan.Commands = append(plan.Commands, s); return nil })
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() > 0 || plan.Name == "" || len(channels) == 0 {
		return errors.New("usage: parley bg start --name <name> --channel <channel> [--from <identity>] [--allow <command>] [--here] [--model <model>]")
	}

	if err := bgMayStart(); err != nil {
		return err
	}

	a, err := bgHome().Agent(plan.Name)
	if err != nil {
		return err
	}

	if _, _, err := bgAgent(plan.Name); err == nil {
		return fmt.Errorf("the agent %s is there already: parley bg resume %s", plan.Name, plan.Name)
	}

	env := plugin.EnvFromProcess()
	st, err := plugin.StoreFromEnv(env)
	if err != nil {
		return err
	}

	own := plugin.Author(env)
	if err := plugin.WriterName(own); err != nil {
		return fmt.Errorf("no identity of yours can wake the agent: %w", err)
	}

	plan.From = []string{own}
	for _, name := range from {
		if !slices.Contains(plan.From, name) {
			plan.From = append(plan.From, name)
		}
	}

	for _, name := range channels {
		id, err := plugin.ChannelID(ctx, env, st, name)
		if err != nil {
			return err
		}

		plan.Channels = append(plan.Channels, bg.Channel{ID: id, Name: name})
	}

	if plan.Dir, err = os.Getwd(); err != nil {
		return err
	}

	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return err
	}

	if !*here {
		plan.Repo = plan.Dir
		if err := a.AddWorktree(ctx, plan.Repo); err != nil {
			return fmt.Errorf("%w\nTo let it work in this folder itself, add --here. It can then read all of it, and what it reads can come into the channel", err)
		}

		plan.Dir = a.Work()
	}

	plan.Profile, plan.Session = plugin.CurrentProfile().Name, newUUID()
	if err := a.Plan().Write(plan); err != nil {
		return err
	}

	return bgSpawn(ctx, a, plan, w)
}

func bgResume(ctx context.Context, a bg.Agent, w io.Writer) error {
	if err := bgMayStart(); err != nil {
		return err
	}

	if a.Runs() {
		return fmt.Errorf("%w: %s", bg.ErrRuns, a.Name)
	}

	_, plan, err := bgAgent(a.Name)
	if err != nil {
		return err
	}

	record := bg.Record{File: a.Record()}
	rec, err := record.Load(ctx)
	if err != nil {
		return err
	}

	if rec.State == bgseat.Held {
		fmt.Fprintf(w, "it was held: %s\n", rec.Reason)
		if err := bgseat.Release(ctx, record); err != nil {
			return err
		}
	}

	return bgSpawn(ctx, a, plan, w)
}

// bgSpawn starts the process that holds the agent, and waits until the agent
// is ready.
func bgSpawn(ctx context.Context, a bg.Agent, plan bgPlan, w io.Writer) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}

	log, err := os.OpenFile(a.Log(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	defer func() { _ = log.Close() }()
	begin, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}

	cmd := exec.Command(self, "bg-run", a.Name)
	cmd.Env = bg.Environ(os.Environ())
	if plan.Profile != "" {
		cmd.Env = append(cmd.Env, "PARLEY_PROFILE="+plan.Profile)
	}

	cmd.Dir, cmd.Stdout, cmd.Stderr = a.Dir, log, log
	plugin.Detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}

	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for wait := time.After(bgStartWait); ; {
		if b, err := os.ReadFile(a.Log()); err == nil && int64(len(b)) > begin && bytes.Contains(b[begin:], []byte(bgReady)) {
			fmt.Fprintf(w, "%s is ready. A post to %s in %s wakes it.\n", a.Name, a.Name, plan.channelNames())
			fmt.Fprintf(w, "Who can give it work: %s. That is each session with one of these identities.\n", strings.Join(plan.From, ", "))
			fmt.Fprintf(w, "It can read and change the files in %s\nIts answers go to the channel, so each member can read them.\n", plan.Dir)
			fmt.Fprintf(w, "See what it does: parley bg logs %s. Stop it: parley bg stop %s\n", a.Name, a.Name)
			return nil
		}

		select {
		case err := <-ended:
			return fmt.Errorf("%s did not start (%v):\n%s", a.Name, err, tailOf(a.Log(), begin, 10))
		case <-ctx.Done():
			return errors.Join(ctx.Err(), cmd.Process.Signal(syscall.SIGTERM))
		case <-wait:
			return errors.Join(fmt.Errorf("%s was not ready after %s, and is stopped:\n%s", a.Name, bgStartWait, tailOf(a.Log(), begin, 10)), cmd.Process.Signal(syscall.SIGTERM))
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// bgReady is the line of the log that says that the agent waits for a post.
const bgReady = " " + string(bgseat.Idle) + "\n"

// cmdBgRun holds one agent until it is stopped. parley bg starts it.
func cmdBgRun(ctx context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("bg-run is for parley itself: " + bgUsage)
	}

	// An agent could call this itself. bgSpawn takes out what names the session
	// that it was started from, so its own child is no agent session.
	if err := bgMayStart(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	a, plan, err := bgAgent(args[0])
	if err != nil {
		return err
	}

	release, err := bgHome().Claim(a)
	if err != nil {
		return err
	}

	defer release()
	if err := a.PID().Write(os.Getpid()); err != nil {
		return err
	}

	log := func(line string) { fmt.Printf("%s %s\n", time.Now().Format("2006-01-02 15:04:05"), line) }
	env := plugin.EnvFromProcess()
	st, err := plugin.StoreFromEnv(env)
	if err != nil {
		return err
	}

	// A run that was killed could not say that it stopped.
	record := bg.Record{File: a.Record(), Log: log}
	rec, err := record.Load(ctx)
	if err != nil {
		return err
	}

	if rec.State != bgseat.Held {
		rec.State = bgseat.Stopped
		if err := record.File.Write(rec); err != nil {
			return err
		}
	}

	in := &bg.Inbox{Store: st, Channels: plan.Channels, File: a.Inbox(), Log: log, Bar: plugin.BarFromWork(env, plan.From)}
	if err := in.Open(ctx); err != nil {
		return err
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}

	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}

		claudeDir = filepath.Join(home, ".claude")
	}

	r := &bgseat.Runner{
		Driver: bgseat.Claude{},
		Spec: bgseat.Spec{SessionID: plan.Session, Dir: plan.Dir, Model: plan.Model, Commands: plan.Commands, Brief: bgseat.Brief(plan.Name),
			Parley: self, State: a.State(), Env: os.Environ(), Log: os.Stderr},
		Rules:      bgseat.Rules{Name: plan.Name, Session: plan.Session},
		Inbox:      in,
		Outbox:     bg.Outbox{Store: st, Channels: plan.Channels, File: a.Outbox(), Name: plan.Name, Identity: plugin.Author(env), Session: plan.Session},
		Store:      record,
		Transcript: bg.ClaudeTranscript{Config: claudeDir, Session: plan.Session},
		NewID:      event.NewID, Now: time.Now, Log: log,
	}
	return r.Run(ctx)
}

func bgStop(a bg.Agent, w io.Writer) error {
	if !a.Runs() {
		fmt.Fprintf(w, "%s does not run\n", a.Name)
		return nil
	}

	var pid int
	if err := a.PID().Read(&pid); err != nil {
		return err
	}

	// A run that has just begun has not written its number yet, and the number
	// of the run before can be another process by now.
	if out, err := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output(); pid <= 1 || err != nil ||
		!strings.HasSuffix(strings.TrimSpace(string(out)), " bg-run "+a.Name) {
		return fmt.Errorf("%s is starting: try again", a.Name)
	}

	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}

	if err := p.Signal(syscall.SIGTERM); err != nil {
		return err
	}

	for end := time.Now().Add(bgStopWait); a.Runs(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			return fmt.Errorf("%s (process %d) has not stopped after %s: parley bg logs %s", a.Name, pid, bgStopWait, a.Name)
		}
	}

	fmt.Fprintf(w, "%s is stopped. It keeps its context: parley bg resume %s\n", a.Name, a.Name)
	return nil
}

func bgList(w io.Writer) error {
	all, err := bgHome().Agents()
	if err != nil {
		return err
	}

	shown := 0
	for _, a := range all {
		var plan bgPlan
		var rec bgseat.Record
		if err := errors.Join(a.Plan().Read(&plan), a.Record().Read(&rec)); err != nil {
			fmt.Fprintf(w, "%-16s cannot be read: %v\n", a.Name, err)
			shown++
			continue
		}

		if plan.Name == "" {
			continue // a start that did not come to an agent
		}

		shown++
		state := string(rec.State)
		if running := a.Runs(); !running && (rec.State == bgseat.Idle || rec.State == bgseat.Working || state == "") {
			state = "stopped" // it was killed, so it could not say so
		}

		fmt.Fprintf(w, "%-16s %-8s %s\n%17swoken by: %s\n%17s%s\n", a.Name, state, plan.channelNames(), "", strings.Join(plan.From, ", "), "", plan.Dir)
		if rec.Reason != "" {
			fmt.Fprintf(w, "%17s%.300q\n", "", rec.Reason)
		}
	}

	if shown == 0 {
		fmt.Fprintln(w, "no background agents")
	}

	return nil
}

func bgSend(ctx context.Context, plan bgPlan, args []string, w io.Writer) error {
	fs := flag.NewFlagSet("bg send", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	text := fs.String("text", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || strings.TrimSpace(*text) == "" {
		return errors.New("usage: parley bg send <name> --text <text>")
	}

	return plugin.Post(ctx, actingEnv(), plan.Channels[0].Name, "comment", *text, plan.Name, "", nil, w)
}

func bgLogs(a bg.Agent, w io.Writer) error {
	fmt.Fprint(w, tailOf(a.Log(), 0, 60))
	fmt.Fprintf(w, "(all of it: %s)\n", a.Log())
	return nil
}

// tailOf is the last lines of the log after begin. The harness writes there
// too, so what a terminal would obey is taken out.
func tailOf(path string, begin int64, lines int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error() + "\n"
	}

	all := strings.Split(strings.TrimRight(string(b[min(begin, int64(len(b))):]), "\n"), "\n")
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (r < 0x20 || r >= 0x7f && r < 0xa0) {
			return -1
		}

		return r
	}, strings.Join(all[max(0, len(all)-lines):], "\n")) + "\n"
}

// newUUID is a random session id, in the form that Claude Code takes.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // it never fails
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
