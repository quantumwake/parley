package capture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync/atomic"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/spool"
	"github.com/quantumwake/parley/pkg/store"
)

// Pusher delivers one session's spool to its conversation: opens the
// namespace on the first event, assigns seq from spool order, applies
// redaction, batches through the conversation writer, acks the spool,
// and writes session.end with sync durability.
type Pusher struct {
	Store       store.Store
	Session     spool.Session
	Agent       string           // agent name for the display name and scope
	Persona     string           // optional
	Name        string           // conversation name; default: first prompt or the session id
	Redact      []*regexp.Regexp // applied to text-like content before delivery
	Poll        time.Duration    // how often to look for new spool lines (default 250 ms)
	OnDelivered func(seq int64, e event.Event, pos store.Position)
	OnOpen      func(displayName, id string) // called once the conversation namespace is known
	// BeforeEnd runs once per spooled session.end, before it is delivered:
	// the daemon uses it to wait for the transcript to go quiet so the
	// model's final blocks (written after the SessionEnd hook) still land
	// before session.end. Late rows are drained after it returns.
	BeforeEnd func(ctx context.Context)
	// OnBadLine is told of each spool line the push could not parse and
	// stepped past, once per line, after it is quarantined (qerr is the
	// quarantine write's error, if any).
	OnBadLine func(bad *spool.BadLine, qerr error)

	quarantined map[int64]bool // bad lines already quarantined, by offset
	conv        *conversation.Conversation
	writer      *conversation.Writer
	nextSeq     int64
	end         *event.Event
	endNext     int64
	ended       atomic.Bool // also set from the writer's flush goroutine
	title       string
	// sawWork / work remember the first tool or assistant row while the
	// conversation is still unopened. A prompt titles the namespace; if
	// none arrives, the row opens it untitled once untitledHold has passed.
	sawWork time.Time
	work    event.Event
}

// untitledHold is how long tool and assistant rows sit with no prompt
// before the conversation opens without a title. Cursor and Grok spool
// those rows and never a user message, so waiting for a prompt records
// nothing. A prompt in the same drain still titles the namespace.
var untitledHold = 2 * time.Second

// Run follows the spool until a session.end has been delivered with
// nothing spooled after it, or ctx is done. A session.end followed by a
// session.start (a resume) is delivered in place and the push continues.
// It is safe to restart: it resumes from the ack offset, seq continues
// from the conversation's head, and the writer's dedupe window covers a
// batch that landed but was not acked.
func (p *Pusher) Run(ctx context.Context) error {
	if p.Poll <= 0 {
		p.Poll = 250 * time.Millisecond
	}

	off := p.Session.AckOffset()
	for {
		ended, next, err := p.drain(ctx, off)
		if err != nil {
			return err
		}

		off = next
		if ended {
			return nil
		}

		select {
		case <-ctx.Done():
			_, _, _ = p.drain(context.Background(), off)
			return ctx.Err()
		case <-time.After(p.Poll):
		}
	}
}

// Once delivers everything currently spooled and returns (tests, replay).
func (p *Pusher) Once(ctx context.Context) error {
	_, _, err := p.drain(ctx, p.Session.AckOffset())
	return err
}

func (p *Pusher) drain(ctx context.Context, off int64) (ended bool, next int64, err error) {
	next = off
	waited := false // BeforeEnd ran for the pending session.end
	for {
		advanced := false
		reads := p.Session.Read(next)
		if !p.grown(next) {
			reads = func(func(spool.Entry, error) bool) {} // nothing new: skip opening the spool
		}

		for entry, rerr := range reads {
			if rerr != nil {
				// One line that does not parse must not hold back every
				// line after it: quarantine it and step past. Unopened, the
				// held rows still re-run from the ack offset, so next stays.
				var bad *spool.BadLine
				if !errors.As(rerr, &bad) {
					return false, next, rerr
				}

				p.quarantine(bad)
				if p.conv != nil {
					advanced = true
					next = bad.Next
				}

				continue
			}

			if p.conv == nil {
				// Open on the first prompt so the title is part of the
				// namespace's birth labels (a read/write credential cannot
				// relabel after birth). Rows before it (session.start) are
				// held: not acked, not sequenced; they land first once the
				// namespace exists. A session that ends without a prompt
				// opens untitled on session.end. Tool and assistant rows
				// with no prompt at all (Cursor, Grok) open untitled once
				// they have sat for untitledHold; session.start alone does
				// not, so a prompt that is still coming keeps the title.
				k := entry.Event.Kind
				if k == event.KindUserMessage || k == event.KindSessionEnd {
					p.title = naming.TitleFromPrompt(promptText(entry.Event))
					if err := p.open(ctx, entry.Event); err != nil {
						return false, off, err
					}

					// Re-run from the ack offset so the held rows land first, in order.
					return p.drain(ctx, off)
				}

				if p.work.Kind == "" && recordsWithoutPrompt(k) {
					p.sawWork = time.Now()
					p.work = entry.Event
				}

				continue
			}

			if p.end != nil && entry.Event.Kind == event.KindSessionStart {
				// A resumed session reuses its id and spool: the pending
				// session.end closes the earlier run before the new run's
				// rows, and the push keeps going.
				if err := p.deliverEnd(ctx, next); err != nil {
					return false, next, err
				}

				waited = false
			}

			advanced = true
			next = entry.Next
			e := p.prepare(entry.Event)

			if e.Kind == event.KindSessionEnd {
				// Defer: everything spooled after this line still goes first.
				p.end, p.endNext = &e, entry.Next
				continue
			}

			if err := p.writer.Add(ctx, e); err != nil {
				return false, next, err
			}
		}

		if p.conv == nil {
			if p.work.Kind != "" && time.Since(p.sawWork) >= untitledHold {
				if err := p.open(ctx, p.work); err != nil {
					return false, off, err
				}

				return p.drain(ctx, off)
			}

			break
		}

		if p.end == nil {
			break
		}

		// A session.end is pending: let late writers finish, then drain
		// again until nothing new arrives.
		if p.BeforeEnd != nil && !waited {
			p.BeforeEnd(ctx)
			waited = true
			continue
		}

		if !advanced {
			break
		}
	}

	if p.end != nil {
		next = max(next, p.endNext)
		if err := p.deliverEnd(ctx, next); err != nil {
			return false, next, err
		}

		return true, next, nil
	}

	if p.writer != nil && p.writer.Pending() > 0 {
		if err := p.writer.Flush(ctx); err != nil {
			return false, next, err
		}
	}

	if next != off {
		if err := p.Session.Ack(next); err != nil {
			return false, next, err
		}
	}

	return false, next, nil
}

// grown says the spool holds bytes past off, or cannot be checked, which
// Read reports.
func (p *Pusher) grown(off int64) bool {
	st, err := os.Stat(p.Session.Path())
	return err != nil || st.Size() > off
}

// quarantine copies a bad line to the spool's sidecar once and says so.
func (p *Pusher) quarantine(bad *spool.BadLine) {
	if p.quarantined[bad.Start] {
		return
	}

	if p.quarantined == nil {
		p.quarantined = map[int64]bool{}
	}

	p.quarantined[bad.Start] = true
	added, qerr := p.Session.Quarantine(bad)
	if p.OnBadLine != nil && (added || qerr != nil) { // one an earlier run recorded was said then
		p.OnBadLine(bad, qerr)
	}
}

// recordsWithoutPrompt is a row that proves the session is underway
// even though no user message was spooled. session.start is not one:
// it arrives at process start, before anyone has typed.
func recordsWithoutPrompt(k event.Kind) bool {
	switch k {
	case event.KindToolUse, event.KindToolResult, event.KindAssistantText, event.KindAssistantThinking,
		event.KindSubagentStart, event.KindSubagentStop:
		return true
	default:
		return false
	}
}

// deliverEnd flushes what is buffered, appends the pending session.end
// with sync durability as the next seq, and acks through it (next is the
// offset of everything drained so far).
func (p *Pusher) deliverEnd(ctx context.Context, next int64) error {
	if p.writer.Pending() > 0 {
		if err := p.writer.Flush(ctx); err != nil {
			return err
		}
	}

	e := *p.end
	e.Seq = p.nextSeq + 1
	pos, err := p.conv.Append(ctx, true, e)
	if err != nil && err != store.ErrDurabilityNotConfirmed {
		return err
	}

	p.nextSeq = e.Seq
	p.deliver(e, pos)
	if err := p.Session.Ack(max(next, p.endNext)); err != nil {
		return err
	}

	p.end = nil
	return nil
}

// prepare stamps delivery order and ingest time and applies redaction.
// seq counts delivered rows, so a deferred session.end is always last.
func (p *Pusher) prepare(e event.Event) event.Event {
	if e.Kind != event.KindSessionEnd {
		p.nextSeq++
		e.Seq = p.nextSeq
	}

	e.IngestedMs = time.Now().UnixMilli()
	// A body over the inline cap would fail validation and stall the
	// session's capture on retry; keep its head and tail instead.
	return event.Fit(p.redact(e))
}

func (p *Pusher) open(ctx context.Context, first event.Event) error {
	name := p.Name
	if name == "" {
		name = p.Session.ID
	}

	started := time.UnixMilli(first.TSMs)
	for entry := range p.Session.Read(0) { // the earliest spooled row is when the session began
		if entry.Event.TSMs > 0 && entry.Event.TSMs < started.UnixMilli() {
			started = time.UnixMilli(entry.Event.TSMs)
		}

		break
	}
	scope := naming.Conversation{Session: p.Session.ID, Agent: p.Agent, Persona: p.Persona, Started: started, Title: p.title}.Scope()
	display := naming.AgentLogName(p.Agent, name, p.Session.ID, started)
	conv, err := conversation.Open(ctx, p.Store, display, scope)
	if err != nil {
		return fmt.Errorf("push: open conversation: %w", err)
	}

	// A session resumed from before namespaces carried a class gets its
	// class now (best effort, once per process; never fails the push).
	naming.EnsureClass(ctx, p.Store, conv.Namespace())

	// seq counts delivered rows, so a pusher opening a conversation that
	// already holds rows (a resumed session, a restarted daemon) continues
	// from its head instead of repeating 1, 2, 3.
	head := conv.Namespace().Head
	if head < 0 {
		if head, err = conv.Head(ctx); err != nil {
			return fmt.Errorf("push: head: %w", err)
		}
	}

	p.nextSeq = int64(head)
	p.conv = conv
	if p.OnOpen != nil {
		p.OnOpen(display, conv.ID())
	}

	p.writer = conversation.NewWriter(conv, 10_000)
	p.writer.OnFlush = func(first store.Position, batch []event.Event, err error) {
		if err != nil {
			return
		}

		for i, e := range batch {
			p.deliver(e, first+store.Position(i))
		}
	}

	return nil
}

func (p *Pusher) deliver(e event.Event, pos store.Position) {
	p.ended.Store(e.Kind == event.KindSessionEnd)
	if p.OnDelivered != nil {
		p.OnDelivered(e.Seq, e, pos)
	}
}

// redact applies the patterns to the JSON text of Content. Patterns are
// the user's (secrets, tokens); the replacement is a fixed marker.
func (p *Pusher) redact(e event.Event) event.Event {
	if len(p.Redact) == 0 || len(e.Content) == 0 {
		return e
	}

	c := string(e.Content)
	for _, re := range p.Redact {
		c = re.ReplaceAllString(c, "[redacted]")
	}

	e.Content = []byte(c)
	return e
}

// Ended reports whether the last row delivered was a session.end: false
// once a resumed run's rows follow it.
func (p *Pusher) Ended() bool { return p.ended.Load() }

// Conversation is the opened conversation (nil before the first event).
func (p *Pusher) Conversation() *conversation.Conversation { return p.conv }

// Event and Position re-export the types the callbacks use so callers do
// not import store and event just to write a log line.
type (
	Event    = event.Event
	Position = store.Position
)

// promptText pulls the text of a user.message row.
func promptText(e event.Event) string {
	var m struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(e.Content, &m)
	return m.Text
}
