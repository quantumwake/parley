package ext

import (
	"encoding/json"

	"github.com/quantumwake/parley/pkg/event"
)

// The message bodies. Field names are the wire contract (PROTOCOL.md); a
// field added later must be optional so a version-1 peer can ignore it.

// Hello opens the handshake. It carries what an extension needs to pick
// its configuration and nothing secret: the profile name and the
// directory URL are not credentials.
type Hello struct {
	Protocol  int      `json:"protocol"`
	Profile   string   `json:"profile"`
	Directory string   `json:"directory"`
	Host      HostInfo `json:"host"`
}

// HostInfo names the program on the host side, for an extension's logs.
type HostInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// Manifest is the extension's answer to hello: who it is and everything
// it serves. The host routes only what is listed here.
type Manifest struct {
	// Protocol is the version the extension speaks, and must equal
	// Hello.Protocol. It is required: zero (absent) is refused on both
	// transports, so an extension cannot speak a version by accident.
	Protocol int        `json:"protocol"`
	Name     string     `json:"name"`
	Version  string     `json:"version"`
	Kinds    []KindSpec `json:"kinds,omitempty"`
	Verbs    []VerbSpec `json:"verbs,omitempty"`
	Tools    []ToolSpec `json:"tools,omitempty"`
	Hooks    []string   `json:"hooks,omitempty"`
	Ports    []string   `json:"ports,omitempty"`
	// FoldKinds narrows the rows the fold port receives; empty folds every
	// row. A batch is still sent when filtering empties it, so the
	// extension's cursor (FoldRequest.To) stays contiguous.
	FoldKinds []string `json:"fold_kinds,omitempty"`
}

// KindSpec registers a post kind. The extension checks, and may shape,
// the content of each new post of this kind before it is written; reading
// a kind needs no registration (an unknown kind still reads fine).
type KindSpec struct {
	Kind        string `json:"kind"`
	Description string `json:"description,omitempty"`
}

// VerbSpec is a CLI subcommand: `parley <name> args...`.
type VerbSpec struct {
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	Usage   string `json:"usage,omitempty"`
}

// ToolSpec is an MCP tool: its schema is a JSON Schema object.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// Actor is who a call is made for. The core resolves the acting identity
// per call (a project pin, a session pin, PARLEY_IDENTITY), so one parley
// process can act for several identities; every request that depends on
// who is asking carries it.
type Actor struct {
	Session     string `json:"session,omitempty"`
	Identity    string `json:"identity,omitempty"`
	Participant string `json:"participant,omitempty"`
}

// AuthRequest asks for a credential for the profile and actor.
type AuthRequest struct {
	Actor    Actor  `json:"actor"`
	Profile  string `json:"profile"`
	Audience string `json:"audience,omitempty"`
}

// AuthToken is a credential the extension issued. Type is "id_token"
// (an OIDC id token the directory exchanges) or "bearer".
type AuthToken struct {
	Token     string `json:"token"`
	Type      string `json:"type"`
	ExpiresMs int64  `json:"expires_ms,omitempty"`
}

// PresenceEvent says a session's state changed: a hook fired or a wait
// round ran. Fire and forget.
type PresenceEvent struct {
	Actor         Actor    `json:"actor"`
	State         string   `json:"state"`
	Conversations []string `json:"conversations,omitempty"`
	AtMs          int64    `json:"at_ms,omitempty"`
}

// WakeRequest asks the extension's opinion on a batch of posts one reader
// is about to be shown: one round trip per wait round, not per row. The
// reader's own posts are never in it (the core skips them).
type WakeRequest struct {
	Actor        Actor      `json:"actor"`
	Conversation string     `json:"conversation"`
	Posts        []WakePost `json:"posts"`
}

// WakePost is one post and how it stands to the reader.
type WakePost struct {
	Position int64       `json:"position"`
	Row      event.Event `json:"row"`
	// Addressed is the core's "mine": the post names the reader (to or
	// cc), says @everyone, or replies to one of the reader's posts.
	Addressed bool `json:"addressed"`
}

// WakeResult has one opinion per post, in order.
type WakeResult struct {
	Opinions []WakeOpinion `json:"opinions"`
}

// WakeOpinion holds the reader's turn (Hold true), lets it rest (false),
// or leaves the decision to the default (nil). Mark is a short note shown
// on the wake line, such as where a claimed request stands.
type WakeOpinion struct {
	Hold *bool  `json:"hold,omitempty"`
	Mark string `json:"mark,omitempty"`
}

// GateRequest asks what a card leaving stage must satisfy in a channel's
// workflow.
type GateRequest struct {
	Actor        Actor  `json:"actor"`
	Conversation string `json:"conversation"`
	Stage        string `json:"stage"`
}

// MoveGate is what leaving a stage needs. The zero value checks nothing.
// Approvers distinguishes null (no list: nothing checked) from [] (a list
// naming nobody: an approval gate refuses), and the wire keeps that
// difference.
type MoveGate struct {
	Milestone string   `json:"milestone,omitempty"`
	Gate      string   `json:"gate,omitempty"` // none, pass, approval, evidence; empty follows the milestone
	Approvers []string `json:"approvers"`
	Poster    bool     `json:"poster,omitempty"`
	Last      bool     `json:"last,omitempty"`
}

// PersonaRequest asks for the actor's persona.
type PersonaRequest struct {
	Actor Actor `json:"actor"`
}

// Persona is the seat's persona; an empty Name is none.
type Persona struct {
	Name string `json:"name,omitempty"`
	Text string `json:"text,omitempty"`
}

// PeopleQuery searches people the reader may grant access to.
type PeopleQuery struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

// PeopleResult is the people found.
type PeopleResult struct {
	People []Person `json:"people"`
}

// Person is one search hit.
type Person struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
}

// KindCheck asks the extension that registered Row.Kind to check a new
// post before it is written. It gets the whole row (author, addressing,
// thread, content) and the conversation, because a kind's rule can depend
// on any of them.
type KindCheck struct {
	Conversation string      `json:"conversation"`
	Row          event.Event `json:"row"`
}

// KindResult accepts the post. Content, when set, replaces the row's
// content: an extension shapes its own kind's body (from the text and
// options the poster gave) the way the core does for work and objectives
// today. Refuse says no.
type KindResult struct {
	Content json.RawMessage `json:"content,omitempty"`
}

// FoldRequest hands an extension the rows of one conversation in the
// half-open range (From, To], in stream order, so it can keep its own
// state (a work log, a board). The extension owns that state and its
// cursor: From 0 means start over; From beyond what it has folded is a
// gap it reports (FoldResult.Gap) instead of folding.
type FoldRequest struct {
	Actor        Actor     `json:"actor"`
	Conversation string    `json:"conversation"`
	From         int64     `json:"from"`
	To           int64     `json:"to"`
	Rows         []FoldRow `json:"rows"`
}

// FoldRow is one row and its position in the stream.
type FoldRow struct {
	Position int64       `json:"position"`
	Row      event.Event `json:"row"`
}

// FoldResult is the extension's cursor and state after the fold. Through
// is the last position it holds. Gap says rows after Through are missing:
// the caller resends from Through. State is opaque to the core.
type FoldResult struct {
	Through int64           `json:"through"`
	Gap     bool            `json:"gap,omitempty"`
	State   json.RawMessage `json:"state,omitempty"`
}

// VerbRequest runs a CLI verb. Limits, all deliberate in version 1:
// output is buffered and returned whole (no streaming), there is no stdin
// and no terminal, the call has the verb deadline (60 s by default), and
// the response must fit one frame (4 MiB). The extension's environment is
// its own; no variables of the parley process are passed per call.
type VerbRequest struct {
	Actor Actor    `json:"actor"`
	Verb  string   `json:"verb"`
	Args  []string `json:"args,omitempty"`
	Cwd   string   `json:"cwd,omitempty"`
}

// VerbResult is what the verb printed and its exit code.
type VerbResult struct {
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
	Exit   int    `json:"exit"`
}

// ToolCall calls an MCP tool with its JSON arguments, under the verb
// limits.
type ToolCall struct {
	Actor     Actor           `json:"actor"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult is the tool's text, and whether it is an error result.
type ToolResult struct {
	Text    string `json:"text"`
	IsError bool   `json:"is_error,omitempty"`
}

// HookEvent is one host hook. Prompt is set for prompt_submit only, and
// only an extension that declared that hook receives it.
type HookEvent struct {
	Actor         Actor    `json:"actor"`
	Event         string   `json:"event"`
	Conversations []string `json:"conversations,omitempty"`
	Prompt        string   `json:"prompt,omitempty"`
}

// HookResult is what the hook adds: context for the agent
// (session_start, prompt_submit), or a reason to hold the turn (stop).
type HookResult struct {
	Context string `json:"context,omitempty"`
	Hold    bool   `json:"hold,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// CancelParams names the request a $/cancel notification stops.
type CancelParams struct {
	ID json.RawMessage `json:"id"`
}

// LogParams is one line an extension asks the host to log.
type LogParams struct {
	Level   string `json:"level,omitempty"`
	Message string `json:"message"`
}
