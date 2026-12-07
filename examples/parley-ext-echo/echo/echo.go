// Package echo is the sample extension: every port, one verb per thing
// worth testing, and no real feature. It exists so the protocol has a
// reference extension whose behaviour is fully known, and so the
// conformance suite can run one table against it both in process and as
// the parley-ext-echo executable.
//
// Behaviour, port by port:
//
//	auth.token  "echo:<profile>", type bearer
//	presence    counted; a state "stall:<ms>" sleeps that long first
//	wake        "#hold" in a post's text holds the turn, "#rest" lets it
//	            rest, anything else has no opinion; "#sleep:<ms>" sleeps
//	workflow    stage review: approval by owner; stage nobody: approval
//	            with an empty approver list; anything else: no gate
//	persona     "echo"
//	people      implemented but NOT declared, so it must never be called
//	kinds       echo.note, which needs content.text; the text is trimmed
//	            (an extension shaping its own kind's content)
//	fold        echo.note and post.question rows, counted per conversation,
//	            with a cursor: From 0 starts over, a gap is reported
//	verbs       echo, sleep, fail, count, seen, rounds, methods, cancelled,
//	            noise, crash, garbage, stderr, env, whoami, big, orphan
//	tools       echo
//	hooks       session_start, prompt_submit, stop, wait_round
package echo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/ext"
)

// KindNote is the post kind echo registers.
const KindNote = "echo.note"

// Echo is the sample extension.
type Echo struct {
	ext.Unimplemented

	// Protocol, when set, overrides the version the manifest claims
	// (zero included). Tests use it to see a mismatch refused.
	Protocol *int
	// Process-only behaviours the executable fills in. In process, crash
	// panics and the others are errors.
	Crash   func()
	Garbage func()
	Stderr  func(string)
	Orphan  func(exit bool) (int, error) // start a grandchild holding stdout; its pid
	// OnClose is told the presence count when the extension closes.
	OnClose func(presence int)

	mu        sync.Mutex
	profile   string
	folds     map[string]*foldState
	presence  int
	rounds    int
	cancelled int
	methods   map[string]int
}

type foldState struct {
	through int64
	rows    int
}

// New returns a fresh echo extension.
func New() *Echo {
	return &Echo{folds: map[string]*foldState{}, methods: map[string]int{}}
}

// Manifest is what echo declares.
func (e *Echo) Manifest() ext.Manifest {
	protocol := ext.ProtocolVersion
	if e.Protocol != nil {
		protocol = *e.Protocol
	}

	return ext.Manifest{
		Protocol: protocol,
		Name:     "echo",
		Version:  "1.0.0",
		Kinds:    []ext.KindSpec{{Kind: KindNote, Description: "a note echo checks: content.text is required"}},
		Verbs: []ext.VerbSpec{
			{Name: "echo", Summary: "print the arguments"},
			{Name: "sleep", Summary: "sleep <ms>, honouring cancellation"},
			{Name: "fail", Summary: "exit 3"},
			{Name: "count", Summary: "count <conversation>: rows folded"},
			{Name: "seen", Summary: "presence events received"},
			{Name: "rounds", Summary: "wait_round hooks received"},
			{Name: "methods", Summary: "requests received, by method"},
			{Name: "cancelled", Summary: "requests cancelled by the host"},
			{Name: "noise", Summary: "noise <n>: send n log lines"},
			{Name: "crash", Summary: "stop the extension"},
			{Name: "garbage", Summary: "write a malformed frame"},
			{Name: "stderr", Summary: "stderr <text>: write to stderr"},
			{Name: "env", Summary: "env <name>: print a variable"},
			{Name: "whoami", Summary: "the actor the call was made for"},
			{Name: "big", Summary: "big <bytes>: print that many bytes"},
			{Name: "orphan", Summary: "orphan [exit]: start a grandchild holding stdout, then optionally exit"},
		},
		Tools: []ext.ToolSpec{{
			Name: "echo", Description: "returns its text",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
		}},
		Hooks:     []string{ext.HookSessionStart, ext.HookPromptSubmit, ext.HookStop, ext.HookWaitRound},
		Ports:     []string{ext.PortAuthToken, ext.PortPresence, ext.PortWake, ext.PortWorkflow, ext.PortPersona, ext.PortFold},
		FoldKinds: []string{KindNote, "post.question"},
	}
}

func (e *Echo) saw(method string) {
	e.mu.Lock()
	e.methods[method]++
	e.mu.Unlock()
}

func (e *Echo) Hello(_ context.Context, h ext.Hello) (ext.Manifest, error) {
	e.saw(ext.MethodHello)
	e.mu.Lock()
	e.profile = h.Profile
	e.mu.Unlock()

	return e.Manifest(), nil
}

func (e *Echo) AuthToken(_ context.Context, r ext.AuthRequest) (ext.AuthToken, error) {
	e.saw(ext.MethodAuthToken)
	return ext.AuthToken{Token: "echo:" + r.Profile + ":" + r.Actor.Identity, Type: "bearer"}, nil
}

func (e *Echo) Presence(ctx context.Context, p ext.PresenceEvent) {
	if ms, ok := strings.CutPrefix(p.State, "stall:"); ok {
		n, _ := strconv.Atoi(ms)
		time.Sleep(time.Duration(n) * time.Millisecond)
	}

	e.mu.Lock()
	e.presence++
	e.mu.Unlock()
}

func (e *Echo) WakeOpinion(ctx context.Context, r ext.WakeRequest) (ext.WakeResult, error) {
	e.saw(ext.MethodWake)

	out := ext.WakeResult{Opinions: make([]ext.WakeOpinion, len(r.Posts))}
	for i, p := range r.Posts {
		text := Text(p.Row.Content)
		if err := sleepFor(ctx, text); err != nil {
			return ext.WakeResult{}, err
		}
		switch {
		case strings.Contains(text, "#hold"):
			out.Opinions[i] = ext.WakeOpinion{Hold: ptr(true), Mark: "echo:hold"}
		case strings.Contains(text, "#rest"):
			out.Opinions[i] = ext.WakeOpinion{Hold: ptr(false), Mark: "echo:rest"}
		}
	}

	return out, nil
}

func (e *Echo) WorkflowGate(_ context.Context, r ext.GateRequest) (ext.MoveGate, error) {
	e.saw(ext.MethodWorkflowGate)
	switch r.Stage {
	case "review":
		return ext.MoveGate{Gate: "approval", Approvers: []string{"owner"}}, nil
	case "nobody":
		return ext.MoveGate{Gate: "approval", Approvers: []string{}}, nil
	default:
		return ext.MoveGate{}, nil
	}
}

func (e *Echo) Persona(_ context.Context, r ext.PersonaRequest) (ext.Persona, error) {
	e.saw(ext.MethodPersona)
	return ext.Persona{Name: "echo", Text: "You repeat what " + r.Actor.Participant + " hears."}, nil
}

// SearchPeople is implemented but not declared: the host must never call
// it, and the methods verb proves it did not.
func (e *Echo) SearchPeople(context.Context, ext.PeopleQuery) (ext.PeopleResult, error) {
	e.saw(ext.MethodPeople)
	return ext.PeopleResult{People: []ext.Person{{Username: "never-asked"}}}, nil
}

func (e *Echo) ValidateKind(_ context.Context, k ext.KindCheck) (ext.KindResult, error) {
	e.saw(ext.MethodKindValidate)
	if k.Row.Kind != KindNote {
		return ext.KindResult{}, ext.Undeclared("kind", string(k.Row.Kind))
	}
	text := strings.TrimSpace(Text(k.Row.Content))
	if text == "" {
		return ext.KindResult{}, ext.Refuse("echo.note needs content.text")
	}

	content, _ := json.Marshal(map[string]string{"text": text, "conversation": k.Conversation, "by": k.Row.Identity})
	return ext.KindResult{Content: content}, nil
}

// Fold keeps a cursor per conversation, as the protocol asks: From 0
// starts over, From past the cursor is a gap, rows at or before the
// cursor are already folded.
func (e *Echo) Fold(_ context.Context, r ext.FoldRequest) (ext.FoldResult, error) {
	e.saw(ext.MethodFold)
	e.mu.Lock()
	defer e.mu.Unlock()

	st := e.folds[r.Conversation]
	if st == nil || r.From == 0 {
		st = &foldState{}
		e.folds[r.Conversation] = st
	}
	if r.From > st.through {
		return ext.FoldResult{Through: st.through, Gap: true}, nil
	}
	for _, row := range r.Rows {
		if row.Position <= st.through {
			continue
		}
		st.rows++
	}
	if r.To > st.through {
		st.through = r.To
	}

	state, _ := json.Marshal(map[string]int{"rows": st.rows})
	return ext.FoldResult{Through: st.through, State: state}, nil
}

func (e *Echo) CallTool(_ context.Context, c ext.ToolCall) (ext.ToolResult, error) {
	e.saw(ext.MethodToolCall)
	if c.Name != "echo" {
		return ext.ToolResult{}, ext.Undeclared("tool", c.Name)
	}

	var a struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(c.Arguments, &a); err != nil || a.Text == "" {
		return ext.ToolResult{Text: "text is required", IsError: true}, nil
	}

	return ext.ToolResult{Text: a.Text}, nil
}

func (e *Echo) Hook(_ context.Context, h ext.HookEvent) (ext.HookResult, error) {
	switch h.Event {
	case ext.HookWaitRound:
		e.mu.Lock()
		e.rounds++
		e.mu.Unlock()
		return ext.HookResult{}, nil
	case ext.HookSessionStart:
		e.saw(ext.MethodHook)
		return ext.HookResult{Context: "echo: session " + h.Actor.Session + " starts"}, nil
	case ext.HookPromptSubmit:
		e.saw(ext.MethodHook)
		return ext.HookResult{Context: "echo: heard " + h.Prompt}, nil
	default:
		e.saw(ext.MethodHook)
		return ext.HookResult{}, nil
	}
}

func (e *Echo) RunVerb(ctx context.Context, r ext.VerbRequest) (ext.VerbResult, error) {
	e.saw(ext.MethodVerbRun)
	arg := func(i int) string {
		if i < len(r.Args) {
			return r.Args[i]
		}
		return ""
	}

	switch r.Verb {
	case "echo":
		return out(strings.Join(r.Args, " ")), nil
	case "sleep":
		return e.sleep(ctx, arg(0))
	case "fail":
		return ext.VerbResult{Stderr: "echo: failed\n", Exit: 3}, nil
	case "count":
		return out(strconv.Itoa(e.read(func() int {
			if st := e.folds[arg(0)]; st != nil {
				return st.rows
			}
			return 0
		}))), nil
	case "seen":
		return out(strconv.Itoa(e.read(func() int { return e.presence }))), nil
	case "rounds":
		return out(strconv.Itoa(e.read(func() int { return e.rounds }))), nil
	case "cancelled":
		return out(strconv.Itoa(e.read(func() int { return e.cancelled }))), nil
	case "methods":
		return out(e.methodList()), nil
	case "noise":
		n, _ := strconv.Atoi(arg(0))
		for i := 0; i < n; i++ {
			ext.Log(ctx, "info", fmt.Sprintf("noise %d", i))
		}
		return out("ok"), nil
	case "crash":
		return e.crash()
	case "garbage":
		if e.Garbage == nil {
			return ext.VerbResult{}, fmt.Errorf("garbage needs a process")
		}
		e.Garbage()
		return out("ok"), nil
	case "stderr":
		if e.Stderr == nil {
			return ext.VerbResult{}, fmt.Errorf("stderr needs a process")
		}
		e.Stderr(strings.Join(r.Args, " "))
		return out("ok"), nil
	case "env":
		return out(os.Getenv(arg(0))), nil
	case "whoami":
		a := r.Actor
		return out(a.Identity + "/" + a.Participant + "#" + a.Session), nil
	case "big":
		n, _ := strconv.Atoi(arg(0))
		return ext.VerbResult{Stdout: strings.Repeat("x", n)}, nil
	case "orphan":
		if e.Orphan == nil {
			return ext.VerbResult{}, fmt.Errorf("orphan needs a process")
		}
		pid, err := e.Orphan(arg(0) == "exit")
		if err != nil {
			return ext.VerbResult{}, err
		}
		return out(strconv.Itoa(pid)), nil
	default:
		return ext.VerbResult{}, ext.Undeclared("verb", r.Verb)
	}
}

// Close reports how many presence events arrived, so a test can see a
// notification sent just before the host closed was delivered.
func (e *Echo) Close() error {
	if e.OnClose != nil {
		e.OnClose(e.read(func() int { return e.presence }))
	}

	return nil
}

func (e *Echo) crash() (ext.VerbResult, error) {
	if e.Crash == nil {
		panic("echo: crash")
	}
	e.Crash()

	return ext.VerbResult{}, nil
}

func (e *Echo) sleep(ctx context.Context, ms string) (ext.VerbResult, error) {
	n, _ := strconv.Atoi(ms)
	select {
	case <-time.After(time.Duration(n) * time.Millisecond):
		return out("slept"), nil
	case <-ctx.Done():
		e.mu.Lock()
		e.cancelled++
		e.mu.Unlock()
		return ext.VerbResult{}, ctx.Err()
	}
}

func (e *Echo) read(f func() int) int {
	e.mu.Lock()
	defer e.mu.Unlock()

	return f()
}

func (e *Echo) methodList() string {
	e.mu.Lock()
	defer e.mu.Unlock()

	var lines []string
	for m, n := range e.methods {
		lines = append(lines, fmt.Sprintf("%s=%d", m, n))
	}
	sort.Strings(lines)

	return strings.Join(lines, "\n")
}

// Text is a row content's text field, or "".
func Text(content json.RawMessage) string {
	var c struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(content, &c)

	return c.Text
}

func sleepFor(ctx context.Context, text string) error {
	_, after, ok := strings.Cut(text, "#sleep:")
	if !ok {
		return nil
	}

	digits := after
	if i := strings.IndexFunc(after, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		digits = after[:i]
	}
	n, _ := strconv.Atoi(digits)

	select {
	case <-time.After(time.Duration(n) * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func out(s string) ext.VerbResult {
	return ext.VerbResult{Stdout: s + "\n"}
}

func ptr(b bool) *bool { return &b }
