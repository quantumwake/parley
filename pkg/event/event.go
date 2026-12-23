// Package event is the product's one row shape: a completed block of an
// agent conversation, or a post in a shared conversation, never a token
// delta. It is the S1 seam of the plan: every other package produces or
// consumes these values, and the golden files under testdata/events pin
// the JSON encoding.
package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Kind names what a row is. The agent-log kinds come from the capture
// plugin; the post kinds are what participants publish in a shared
// conversation; the meta kinds are written by the product itself.
type Kind string

const (
	KindSessionStart      Kind = "session.start"
	KindUserMessage       Kind = "user.message"
	KindAssistantText     Kind = "assistant.text"
	KindAssistantThinking Kind = "assistant.thinking"
	KindToolUse           Kind = "tool.use"
	KindToolResult        Kind = "tool.result"
	KindSubagentStart     Kind = "subagent.start"
	KindSubagentStop      Kind = "subagent.stop"
	KindSessionEnd        Kind = "session.end"

	KindPostQuestion  Kind = "post.question"
	KindPostAnswer    Kind = "post.answer"
	KindPostComment   Kind = "post.comment"
	KindPostReport    Kind = "post.report"
	KindPostArtifact  Kind = "post.artifact"
	KindPostStatus    Kind = "post.status"
	KindPostRequest   Kind = "post.request"   // names work for someone to take: content {text, range?, due_ms?}
	KindPostClaim     Kind = "post.claim"     // takes work: a reply to a request (earliest open claim holds it), or, with no parent, work started unprompted
	KindPostClose     Kind = "post.close"     // ends a claim or a request: content {text, outcome: resolved|handed_over|dropped}
	KindPostMove      Kind = "post.move"      // moves held work to a stage: a reply to the holding claim; content {text, stage, evidence?}
	KindPostObjective Kind = "post.objective" // Lodestar: a goal. Amendment is another objective with amends
	// A question to a person. The kind names the permission that the person
	// needs (statefs-slack SPEC-0008). A Slack gateway shows it with buttons.
	KindPostAskApproval Kind = "post.ask_approval"
	KindPostAskMerge    Kind = "post.ask_merge"
	KindPostAskRelease  Kind = "post.ask_release"
	KindPostAskDelete   Kind = "post.ask_delete"
	// Only a Slack gateway writes these two. A reader must check the stamp.
	KindPostDecision Kind = "post.decision" // the person's answer to a post.ask_...
	KindPostInstruct Kind = "post.instruct" // a person tells an agent to do work

	KindPostAssessment Kind = "post.assessment" // Lodestar: one judged line against an objective; every field required except refused

	KindMetaPurpose Kind = "meta.purpose"
	KindMetaSummary Kind = "meta.summary"

	// Catalog rows: written to persona and agent namespaces, never to a
	// conversation. Same envelope so one reader serves every kind.
	KindPersonaVersion    Kind = "persona.version"
	KindAgentStarted      Kind = "agent.started"
	KindAgentStopped      Kind = "agent.stopped"
	KindAssignmentOpened  Kind = "assignment.opened"
	KindAssignmentClosed  Kind = "assignment.closed"
	KindAgentSubscribed   Kind = "agent.subscribed"   // content: {conversation, mode}
	KindAgentUnsubscribed Kind = "agent.unsubscribed" // content: {conversation}
)

// Role is who produced the row inside a conversation.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleSystem    Role = "system"
	RoleTool      Role = "tool"
)

// Source names the client that captured the row.
type Source string

const (
	SourceClaudeCode  Source = "claude-code"
	SourceAgentSDK    Source = "agent-sdk"
	SourceCodex       Source = "codex"
	SourceAntigravity Source = "antigravity"
	SourceCursor      Source = "cursor"
	SourceGrok        Source = "grok"
	SourceAPIProxy    Source = "api-proxy"
	SourceProduct     Source = "statefs-ai"
)

// MaxInlineContent is the byte cap on Content; larger bodies go to blob
// storage and the row carries BlobRef instead (RFC-0001 §5).
const MaxInlineContent = 256 << 10

// Event is one row of a conversation. Field order and JSON names are the
// wire contract; statefs stores the flattened map (see Record).
type Event struct {
	ID          string `json:"event_id"`                  // ULID, client-assigned; the dedupe key
	Seq         int64  `json:"seq"`                       // client-monotonic per session
	TSMs        int64  `json:"ts_ms"`                     // client time, epoch milliseconds
	IngestedMs  int64  `json:"ingested_ms,omitempty"`     // set by the writer at delivery
	SessionID   string `json:"session_id,omitempty"`      // the client session (Claude Code session_id)
	Source      Source `json:"source"`                    // which client captured it
	Kind        Kind   `json:"kind"`                      // what the row is
	Role        Role   `json:"role,omitempty"`            // who produced it
	Identity    string `json:"identity,omitempty"`        // who the client says wrote the row
	By          string `json:"_by,omitempty"`             // the member's stamp of the ticket subject, when the row has one
	Act         string `json:"_act,omitempty"`            // the member server's stamp when a seat acted for another writer; parley reads it, never writes it
	Participant string `json:"participant,omitempty"`     // handle declared at join, posts only; distinguishes speakers under one identity
	ToolName    string `json:"tool_name,omitempty"`       // top-level for indexing
	ToolUseID   string `json:"tool_use_id,omitempty"`     // the client's tool call id; pairs tool.result with tool.use
	ParentID    string `json:"parent_event_id,omitempty"` // tool.result -> tool.use; subagent -> parent; post reply -> post
	AgentID     string `json:"agent_id,omitempty"`        // subagent attribution
	AgentType   string `json:"agent_type,omitempty"`      // subagent type
	Model       string `json:"model,omitempty"`           // model that produced an assistant row
	TokensIn    int64  `json:"tokens_in,omitempty"`       // cost attribution
	TokensOut   int64  `json:"tokens_out,omitempty"`      // cost attribution

	Content json.RawMessage `json:"content,omitempty"`  // kind-specific body, inline up to MaxInlineContent
	BlobRef string          `json:"blob_ref,omitempty"` // pointer when the body exceeds the cap

	// Indexable marks a row whose content is a product-written derivative
	// worth indexing on its own (a summary, a report): a top-level scalar so
	// a P15 bitmap can select these rows without touching the rest.
	Indexable bool `json:"indexable,omitempty"`

	// Posts in a shared conversation.
	To      string `json:"to,omitempty"`       // first addressee, or "everyone"
	CC      CC     `json:"cc,omitempty"`       // the other @-mentions; old rows leave this empty
	Thread  string `json:"thread,omitempty"`   // root event id of the thread
	ReplyTo string `json:"reply_to,omitempty"` // the post this answers
	Tags    Labels `json:"tags,omitempty"`     // free labels

	// Via says an agent session wrote this row as an identity that is not
	// its own: a person, or an identity in another tenant, on an explicit
	// allow (design 11). Additive: a reader that does not know it ignores
	// it, and a row without it is what it always was.
	Via *Via `json:"via,omitempty"`

	// TimeGuessed says TSMs is when the row was read, not when it
	// happened: the client's own time did not parse. In process only,
	// never stored; the recording switch judges such a row as off.
	TimeGuessed bool `json:"-"`
}

// UnmarshalJSON decodes a row and reads the two stamps by their exact keys.
// Go matches JSON keys without regard to case, so a client's "_By" would
// fill By. The member server removes only the exact `_by` and `_act` that
// a client sends and then stamps `_by` itself; a differently cased key
// stays in the stored row, and must not count as the stamp.
func (e *Event) UnmarshalJSON(b []byte) error {
	type plain Event
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}

	if p.By != "" || p.Act != "" {
		var keys map[string]json.RawMessage
		if json.Unmarshal(b, &keys) == nil {
			p.By, p.Act = exactString(keys, "_by"), exactString(keys, "_act")
		}
	}

	*e = Event(p)
	return nil
}

// exactString is the string under exactly this key, or "".
func exactString(keys map[string]json.RawMessage, key string) string {
	var s string
	_ = json.Unmarshal(keys[key], &s)
	return s
}

// Validation errors are typed so callers can branch without string matching.
var (
	ErrMissingID       = errors.New("event: missing event_id")
	ErrBadID           = errors.New("event: event_id is not a ULID")
	ErrMissingKind     = errors.New("event: missing kind")
	ErrUnknownKind     = errors.New("event: unknown kind")
	ErrMissingSource   = errors.New("event: missing source")
	ErrMissingTime     = errors.New("event: ts_ms must be positive")
	ErrContentTooLarge = errors.New("event: content exceeds MaxInlineContent; use blob_ref")
	ErrContentAndBlob  = errors.New("event: content and blob_ref are mutually exclusive")
	ErrMissingParent   = errors.New("event: kind requires parent_event_id")
	ErrBadContent      = errors.New("event: content is not valid JSON")
	// ErrBadRow is one stored row that will not decode. A scan skips it.
	// It is not a failure of the conversation.
	ErrBadRow = errors.New("event: row will not decode")
)

// baseKinds are the kinds the core knows: the captured blocks, the talk
// posts, the asks and decisions of the approval gate, the meta rows and the
// catalog rows. An extension adds its own kinds with RegisterKinds (kinds.go);
// the work kinds come from the work extension (pkg/work).
var baseKinds = map[Kind]bool{
	KindSessionStart: true, KindUserMessage: true, KindAssistantText: true,
	KindAssistantThinking: true, KindToolUse: true, KindToolResult: true,
	KindSubagentStart: true, KindSubagentStop: true, KindSessionEnd: true,
	KindPostQuestion: true, KindPostAnswer: true, KindPostComment: true,
	KindPostReport: true, KindPostArtifact: true, KindPostStatus: true,
	KindPostAskApproval: true, KindPostAskMerge: true, KindPostAskRelease: true, KindPostAskDelete: true,
	KindPostDecision: true, KindPostInstruct: true,
	KindMetaPurpose: true, KindMetaSummary: true,
	KindPersonaVersion: true, KindAgentStarted: true, KindAgentStopped: true,
	KindAssignmentOpened: true, KindAssignmentClosed: true,
	KindAgentSubscribed: true, KindAgentUnsubscribed: true,
}

// baseParent lists the base kinds that are meaningless without the row they
// answer: a tool result without its call (a tool_use_id also satisfies it),
// an answer without its question. A registered kind says the same in its
// KindRule.
var baseParent = map[Kind]bool{
	KindToolResult: true,
	KindPostAnswer: true,

	KindPostDecision: true,
}

// Validate enforces the contract every writer and reader can rely on. It
// checks shape only; it never inspects the meaning of Content.
func (e Event) Validate() error {
	if e.ID == "" {
		return ErrMissingID
	}

	if !IsULID(e.ID) {
		return ErrBadID
	}

	if e.Kind == "" {
		return ErrMissingKind
	}

	if !Known(e.Kind) {
		return fmt.Errorf("%w: %q", ErrUnknownKind, e.Kind)
	}

	if e.Source == "" {
		return ErrMissingSource
	}

	if e.TSMs <= 0 {
		return ErrMissingTime
	}

	if len(e.Content) > MaxInlineContent {
		return ErrContentTooLarge
	}

	if len(e.Content) > 0 && e.BlobRef != "" {
		return ErrContentAndBlob
	}

	if len(e.Content) > 0 && !json.Valid(e.Content) {
		return ErrBadContent
	}

	if needsParent(e.Kind) && e.ParentID == "" && !(e.Kind == KindToolResult && e.ToolUseID != "") {
		return fmt.Errorf("%w: %s", ErrMissingParent, e.Kind)
	}

	return nil
}

// IsCatalog reports whether the row belongs in a persona or agent
// namespace rather than a conversation.
func (e Event) IsCatalog() bool {
	switch e.Kind {
	case KindPersonaVersion, KindAgentStarted, KindAgentStopped, KindAssignmentOpened,
		KindAssignmentClosed, KindAgentSubscribed, KindAgentUnsubscribed:
		return true
	}

	return false
}

// IsPost reports whether the row is a participant post rather than a
// captured block or a product meta row.
func (e Event) IsPost() bool {
	name, ok := strings.CutPrefix(string(e.Kind), "post.")
	return ok && name != ""
}

// IsAsk reports whether the kind is a question to a person: one of the four
// post.ask_... kinds. An ask that parley does not know is not one.
func (k Kind) IsAsk() bool {
	switch k {
	case KindPostAskApproval, KindPostAskMerge, KindPostAskRelease, KindPostAskDelete:
		return true
	}

	return false
}

// Record flattens the event into the schemaless map statefs stores. Every
// JSON field name is a column; Content stays a JSON column so DuckDB can
// json_extract it. Zero-valued optional fields are omitted, matching the
// wire encoding, so the stored row and the JSON row have the same columns.
func (e Event) Record() (map[string]any, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}

	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}

	// json.Unmarshal turns int64 into float64; restore the integer columns
	// so statefs stores exact ints (its own client had this bug once).
	for _, k := range []string{"seq", "ts_ms", "ingested_ms", "tokens_in", "tokens_out"} {
		if v, ok := m[k].(float64); ok {
			m[k] = int64(v)
		}
	}

	return m, nil
}

// Via is who really wrote a row that an agent session wrote as another
// identity: the agent host, its session, and the session's own identity.
type Via struct {
	Host    string `json:"host"`              // claude-code, grok, codex, cursor, antigravity
	Session string `json:"session,omitempty"` // the agent session's id
	Agent   string `json:"agent,omitempty"`   // the session's own identity, when it is not a person
}

// UnmarshalJSON accepts the object, and the object stored as a JSON
// string (the member's read path stringifies nested values). Anything
// else drops the field, never the row.
func (v *Via) UnmarshalJSON(b []byte) error {
	type plain Via
	var p plain
	if err := json.Unmarshal(b, &p); err == nil {
		*v = Via(p)
		return nil
	}

	var s string
	if err := json.Unmarshal(b, &s); err == nil && json.Unmarshal([]byte(s), &p) == nil {
		*v = Via(p)
		return nil
	}

	*v = Via{}
	return nil
}

// rowKeys are the keys of a row, as the wire contract writes them.
var rowKeys = func() []string {
	var keys []string
	t := reflect.TypeFor[Event]()
	for i := range t.NumField() {
		if key, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); key != "-" {
			keys = append(keys, key)
		}
	}
	return keys
}()

// otherCase says key is a key of a row in another case (SESSION_ID).
func otherCase(key string) bool {
	return !slices.Contains(rowKeys, key) && slices.ContainsFunc(rowKeys, func(k string) bool { return strings.EqualFold(k, key) })
}

// FromRecord is the inverse of Record for rows read back from statefs. A
// JSON column can come back as a string holding JSON (the member's read
// path stringifies nested values); it is decoded back into the object.
//
// Every key counts only as the contract writes it: Go matches JSON keys
// without regard to case, and the other readers of these rows do not.
//
// A post answers one post. reply_to names it, and parent_event_id does when
// there is no reply_to: a writer that is not parley can send only one of
// them, and the readers of the work board use ParentID. ReplyTo stays as it
// was written.
func FromRecord(m map[string]any) (Event, error) {
	maps.DeleteFunc(m, func(key string, _ any) bool { return otherCase(key) })
	if s, ok := m["content"].(string); ok && len(s) > 0 && (s[0] == '{' || s[0] == '[') && json.Valid([]byte(s)) {
		m["content"] = json.RawMessage(s)
	}

	b, err := json.Marshal(m)
	if err != nil {
		return Event{}, err
	}

	var e Event
	if err := json.Unmarshal(b, &e); err != nil {
		return Event{}, fmt.Errorf("%w: %v", ErrBadRow, err)
	}

	if e.IsPost() && e.ReplyTo != "" {
		e.ParentID = e.ReplyTo
	}

	return e, nil
}

// CC is the other addressees on a post. Writers have stored a list, a
// comma-separated string, and shapes that are neither. A string is split
// and trimmed. Anything else is dropped, and the row still decodes.
type CC []string

var ccDropped sync.Once

// UnmarshalJSON accepts ["a","b"], the same as text (listOf), "a, b", null, and garbage.
func (c *CC) UnmarshalJSON(b []byte) error {
	var list []string
	if err := json.Unmarshal(b, &list); err == nil {
		*c = list
		return nil
	}

	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*c = listOf(one)
		return nil
	}

	*c = nil
	ccDropped.Do(func() {
		fmt.Fprintf(os.Stderr, "parley: a cc field was not a list or a string; that field was dropped\n")
	})
	return nil
}

// Labels is a list of free labels. Rows are immutable and not every writer
// is parley, so a reader accepts the shapes seen in stored rows: a list of
// strings, a single string (comma-separated labels), or null.
type Labels []string

// UnmarshalJSON accepts ["a","b"], the same as text (listOf), "a, b" and null.
func (l *Labels) UnmarshalJSON(b []byte) error {
	var list []string
	if err := json.Unmarshal(b, &list); err == nil {
		*l = list
		return nil
	}

	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		*l = nil
		return nil // an unexpected shape drops the labels, never the row
	}

	*l = listOf(one)
	return nil
}

// listOf reads a list that came as one string. statefs gives a list as it
// is while a row is new, and as the text of its JSON (`["a","b"]`) when the
// row is in a sealed block. An older form is "a, b".
func listOf(one string) []string {
	var list []string
	if strings.HasPrefix(strings.TrimSpace(one), "[") && json.Unmarshal([]byte(one), &list) == nil {
		return list
	}

	var out []string
	for _, s := range strings.Split(one, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}

	return out
}
