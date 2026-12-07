package ext

import (
	"context"
	"errors"
	"fmt"
)

// Extension is one extension, whichever side of a process boundary it
// lives on. An in-process extension implements it directly; the stdio
// client implements it by forwarding each method over the wire; the sdk
// serves any implementation over stdio. So the same Go type can be
// compiled into a parley build or shipped as its own executable.
//
// Hello is called exactly once, first. Every other method is called only
// for what the returned Manifest declared, and may be called concurrently.
// Presence and the wait_round hook are notifications: their results are
// discarded and they must not block for long.
//
// Embed Unimplemented to serve a subset.
type Extension interface {
	Hello(ctx context.Context, h Hello) (Manifest, error)
	AuthToken(ctx context.Context, r AuthRequest) (AuthToken, error)
	Presence(ctx context.Context, p PresenceEvent)
	WakeOpinion(ctx context.Context, r WakeRequest) (WakeResult, error)
	WorkflowGate(ctx context.Context, r GateRequest) (MoveGate, error)
	Persona(ctx context.Context, r PersonaRequest) (Persona, error)
	SearchPeople(ctx context.Context, q PeopleQuery) (PeopleResult, error)
	ValidateKind(ctx context.Context, c KindCheck) (KindResult, error)
	Fold(ctx context.Context, r FoldRequest) (FoldResult, error)
	RunVerb(ctx context.Context, r VerbRequest) (VerbResult, error)
	CallTool(ctx context.Context, c ToolCall) (ToolResult, error)
	Hook(ctx context.Context, e HookEvent) (HookResult, error)
	Close() error
}

// Unimplemented answers every method with CodeMethodNotFound. Embed it in
// an extension and override what the manifest declares.
type Unimplemented struct{}

func notFound(method string) error {
	return &Error{Code: CodeMethodNotFound, Message: fmt.Sprintf("method %q not implemented", method)}
}

func (Unimplemented) Hello(context.Context, Hello) (Manifest, error) {
	return Manifest{}, notFound(MethodHello)
}

func (Unimplemented) AuthToken(context.Context, AuthRequest) (AuthToken, error) {
	return AuthToken{}, notFound(MethodAuthToken)
}

func (Unimplemented) Presence(context.Context, PresenceEvent) {}

func (Unimplemented) WakeOpinion(context.Context, WakeRequest) (WakeResult, error) {
	return WakeResult{}, notFound(MethodWake)
}

func (Unimplemented) WorkflowGate(context.Context, GateRequest) (MoveGate, error) {
	return MoveGate{}, notFound(MethodWorkflowGate)
}

func (Unimplemented) Persona(context.Context, PersonaRequest) (Persona, error) {
	return Persona{}, notFound(MethodPersona)
}

func (Unimplemented) SearchPeople(context.Context, PeopleQuery) (PeopleResult, error) {
	return PeopleResult{}, notFound(MethodPeople)
}

func (Unimplemented) ValidateKind(context.Context, KindCheck) (KindResult, error) {
	return KindResult{}, notFound(MethodKindValidate)
}

func (Unimplemented) Fold(context.Context, FoldRequest) (FoldResult, error) {
	return FoldResult{}, notFound(MethodFold)
}

func (Unimplemented) RunVerb(context.Context, VerbRequest) (VerbResult, error) {
	return VerbResult{}, notFound(MethodVerbRun)
}

func (Unimplemented) CallTool(context.Context, ToolCall) (ToolResult, error) {
	return ToolResult{}, notFound(MethodToolCall)
}

func (Unimplemented) Hook(context.Context, HookEvent) (HookResult, error) {
	return HookResult{}, notFound(MethodHook)
}

func (Unimplemented) Close() error { return nil }

// Logger is how an extension writes a line to the host's log, whichever
// transport it runs over: in process the host puts one in each call's
// context; over stdio the sdk puts one that sends a log notification.
type Logger func(level, msg string)

type loggerKey struct{}

// WithLogger returns ctx carrying l.
func WithLogger(ctx context.Context, l Logger) context.Context {
	return context.WithValue(ctx, loggerKey{}, l)
}

// Log writes one line to the host's log through the Logger in ctx, or
// nowhere when ctx has none. Never to the user's terminal.
func Log(ctx context.Context, level, msg string) {
	l, ok := ctx.Value(loggerKey{}).(Logger)
	if !ok || l == nil {
		return
	}

	l(level, msg)
}

func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
