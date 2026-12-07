package ext

import (
	"encoding/json"
	"errors"
	"fmt"
)

// ProtocolVersion is the one protocol version this build speaks. The
// handshake must agree on it exactly: a host and an extension built for
// different versions refuse each other with a message saying which side to
// upgrade, rather than half-working.
const ProtocolVersion = 1

// Methods on the wire. Requests carry an id and get exactly one response;
// notifications carry none and get nothing back.
const (
	MethodHello        = "hello"         // request, host → extension: the handshake
	MethodAuthToken    = "auth.token"    // request: a credential for the profile
	MethodPresence     = "presence"      // notification: a session's state changed
	MethodWake         = "wake.opinion"  // request: hold the turn or not, per post
	MethodWorkflowGate = "workflow.gate" // request: what leaving a stage needs
	MethodPersona      = "persona.get"   // request: the seat's persona
	MethodPeople       = "people.search" // request: people matching a query
	MethodKindValidate = "kind.validate" // request: check a registered kind's content
	MethodFold         = "fold"          // request: reduce rows into extension state
	MethodVerbRun      = "verb.run"      // request: run a CLI verb
	MethodToolCall     = "tool.call"     // request: call an MCP tool
	MethodHook         = "hook"          // request (session_start, prompt_submit, stop) or notification (wait_round)
	MethodCancel       = "$/cancel"      // notification, host → extension: stop working on request id
	MethodLog          = "log"           // notification, extension → host: a line for the host's log
)

// Port names an extension may list in Manifest.Ports. Kinds, verbs, tools
// and hooks are declared by their own manifest lists instead.
const (
	PortAuthToken = "auth.token"
	PortPresence  = "presence"
	PortWake      = "wake"
	PortWorkflow  = "workflow"
	PortPersona   = "persona"
	PortPeople    = "people"
	PortFold      = "fold"
)

// Hook events an extension may list in Manifest.Hooks.
const (
	HookSessionStart = "session_start"
	HookPromptSubmit = "prompt_submit"
	HookStop         = "stop"
	HookWaitRound    = "wait_round" // delivered as a notification: it never holds the wait loop
)

var knownPorts = map[string]bool{
	PortAuthToken: true, PortPresence: true, PortWake: true, PortWorkflow: true,
	PortPersona: true, PortPeople: true, PortFold: true,
}

var knownHooks = map[string]bool{
	HookSessionStart: true, HookPromptSubmit: true, HookStop: true, HookWaitRound: true,
}

// Error codes. The -32700..-32600 range is JSON-RPC 2.0's own; the
// -32000..-32099 range is the protocol's.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603

	CodeExtension  = -32000 // the extension's handler failed
	CodeProtocol   = -32001 // the handshake's protocol version is not one this side speaks
	CodeUndeclared = -32002 // the method, verb, tool, kind or hook was not declared
	CodeRefused    = -32003 // a deliberate no: content that fails a kind's check
	CodeCancelled  = -32004 // the host cancelled the request
	CodeNoHello    = -32005 // a request arrived before hello
	CodeTooLarge   = -32006 // the message would not fit one frame (MaxFrame, both directions)
)

// MaxFrame is the largest frame either side sends or accepts: 4 MiB. A
// sender checks before writing and fails only that message (a request
// gets CodeTooLarge, a notification is dropped and counted); a receiver
// that meets a longer line ends the peer, because a line that long can
// only come from a peer that ignores the protocol.
const MaxFrame = 4 << 20

// Error is a protocol error: the JSON-RPC error object, and the error value
// an in-process extension returns to say the same thing. Two Errors match
// under errors.Is when their codes match, so a caller can test
// errors.Is(err, ErrRefused) whichever transport the error crossed.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s (code %d)", e.Message, e.Code)
}

// Is matches another *Error by code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}

	return t.Code == e.Code
}

// Sentinels for errors.Is. Their messages are generic; the errors actually
// returned carry the specific one.
var (
	ErrMethodNotFound = &Error{Code: CodeMethodNotFound, Message: "method not found"}
	ErrUndeclared     = &Error{Code: CodeUndeclared, Message: "not declared by the extension"}
	ErrRefused        = &Error{Code: CodeRefused, Message: "refused"}
	ErrProtocol       = &Error{Code: CodeProtocol, Message: "protocol version not supported"}
	ErrCancelled      = &Error{Code: CodeCancelled, Message: "cancelled"}
	ErrTooLarge       = &Error{Code: CodeTooLarge, Message: "message exceeds the frame cap"}
)

// Host-side conditions that never cross the wire.
var (
	// ErrDown is an extension that has stopped: it exited, panicked, or
	// wrote a frame the host could not read. It stays down.
	ErrDown = errors.New("extension is not running")
	// ErrTimeout is a call that missed its deadline.
	ErrTimeout = errors.New("extension call timed out")
)

// Refuse is the error a kind check returns to say no; msg is shown to the
// person or agent whose post was refused.
func Refuse(msg string) error {
	return &Error{Code: CodeRefused, Message: msg}
}

// Undeclared is the error for a name the extension does not serve.
func Undeclared(what, name string) error {
	return &Error{Code: CodeUndeclared, Message: fmt.Sprintf("%s %q is not declared", what, name)}
}

// AsError is err as a protocol error: itself when it already is one, a
// cancellation for a context error, otherwise CodeExtension with err's
// text. Both transports pass handler errors through it, so the same failure
// reads the same whichever way it travelled.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}

	var pe *Error
	if errors.As(err, &pe) {
		return pe
	}

	if isContextErr(err) {
		return &Error{Code: CodeCancelled, Message: err.Error()}
	}

	return &Error{Code: CodeExtension, Message: err.Error()}
}
