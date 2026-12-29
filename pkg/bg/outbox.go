package bg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/store"
)

// maxAnswer is how much of an answer is posted. JSON can write a byte as six,
// and a row holds event.MaxInlineContent.
const maxAnswer = 40 << 10

// sendTries is how often one message is sent before the agent fails.
const sendTries = 5

// Outbox posts for one agent. It implements seat.Outbox.
//
// A channel can take a row twice, and an append that fails may have written
// it. So the outbox notes where the channel ended before the first try, and
// each later try looks from there on for the message.
type Outbox struct {
	Store    store.Store
	Channels []Channel
	File     File
	Name     string // the agent's participant name
	Identity string
	Session  string

	wait time.Duration // between two tries; tests shorten it
}

type try struct {
	ID   string `json:"id"`
	From int64  `json:"from"`
}

// Post implements seat.Outbox.
func (o Outbox) Post(ctx context.Context, m seat.Message) error {
	i := slices.IndexFunc(o.Channels, func(c Channel) bool { return c.Name == m.Channel })
	if i < 0 {
		return fmt.Errorf("bg: the agent does not follow the channel %q", m.Channel)
	}

	e, err := o.event(m)
	if err != nil {
		return err
	}

	conv := conversation.Attach(o.Store, o.Channels[i].ID)
	for n := 1; ; n++ {
		if err = o.send(ctx, conv, e); err == nil {
			return nil
		}

		if n == sendTries || errors.Is(err, store.ErrInvalidEvent) || errors.Is(err, store.ErrTooLarge) {
			return fmt.Errorf("bg: post to %s: %w", m.Channel, err)
		}

		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(time.Duration(n) * or(o.wait, 2*time.Second)):
		}
	}
}

func (o Outbox) send(ctx context.Context, conv *conversation.Conversation, e event.Event) error {
	var last try
	if err := o.File.Read(&last); err != nil {
		return err
	}

	if last.ID == e.ID {
		for row, err := range conv.Scan(ctx, store.Position(last.From), 0) {
			if row.ID == e.ID {
				return nil
			}

			if err != nil && !errors.Is(err, event.ErrBadRow) {
				return err
			}
		}
	} else {
		head, err := conv.Head(ctx)
		if err != nil {
			return err
		}

		if err := o.File.Write(try{ID: e.ID, From: int64(head)}); err != nil {
			return err
		}
	}

	_, err := conv.Append(ctx, false, e)
	return err
}

// event is the row of m. It has no address, also when its text names someone.
func (o Outbox) event(m seat.Message) (event.Event, error) {
	kind := event.KindPostStatus
	if m.Kind == seat.Answer {
		kind = event.KindPostAnswer
	}

	if len(m.Text) > maxAnswer {
		m.Text = strings.ToValidUTF8(m.Text[:maxAnswer], "") + "\n[parley cut the rest of this answer]"
	}

	content, err := json.Marshal(map[string]string{"text": m.Text})
	if err != nil {
		return event.Event{}, err
	}

	e := event.Event{
		ID: m.ID, TSMs: time.Now().UnixMilli(), Source: event.SourceClaudeCode, Kind: kind, SessionID: o.Session,
		Identity: o.Identity, Participant: o.Name, ReplyTo: m.ReplyTo, ParentID: m.ReplyTo, Thread: m.ReplyTo, Content: content,
	}
	if e.Thread == "" {
		e.Thread = e.ID
	}

	return e, e.Validate()
}
