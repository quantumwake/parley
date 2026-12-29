package bg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/seat"
	"github.com/quantumwake/parley/pkg/store"
)

const (
	// pollEvery is how often an idle agent's channels are read.
	pollEvery = 2 * time.Second
	// giveUpAfter is how long no channel may answer before the agent fails.
	giveUpAfter = 10 * time.Minute
)

// Channel is a channel that an agent follows.
type Channel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Inbox reads the channels of one agent. It implements seat.Inbox.
type Inbox struct {
	Store    store.Store
	Channels []Channel
	File     File
	Log      func(line string) // nil drops it
	// Bar says why the writer of a row may give no work, "" when they may.
	Bar func(event.Event) string

	poll, patience time.Duration // tests shorten them
	at             *inboxState
}

type inboxState struct {
	// Next is, by the id of a channel, the position of the first row that is
	// not done.
	Next map[string]int64 `json:"next"`
	// Given is the post that Next gave and that is not done.
	Given *given `json:"given,omitempty"`
}

type given struct {
	Post seat.Post `json:"post"`
	ID   string    `json:"channel"`
	Pos  int64     `json:"pos"`
}

// Open loads where the agent is. It starts a new channel at its end: an agent
// does not answer what was said before it came.
func (in *Inbox) Open(ctx context.Context) error {
	at := &inboxState{}
	if err := in.File.Read(at); err != nil {
		return err
	}

	if at.Next == nil {
		at.Next = map[string]int64{}
	}

	for _, ch := range in.Channels {
		if _, known := at.Next[ch.ID]; known {
			continue
		}

		head, err := conversation.Attach(in.Store, ch.ID).Head(ctx)
		if err != nil {
			return fmt.Errorf("bg: the channel %s: %w", ch.Name, err)
		}

		at.Next[ch.ID] = int64(head)
	}

	if err := in.File.Write(at); err != nil {
		return err
	}

	in.at = at
	return nil
}

// Next implements seat.Inbox. A post with no address stays out: it wakes no
// background agent. A channel that does not answer is tried again.
func (in *Inbox) Next(ctx context.Context) (seat.Post, error) {
	if in.at == nil {
		return seat.Post{}, errors.New("bg: the inbox is not open")
	}

	if g := in.at.Given; g != nil {
		return g.Post, nil
	}

	answered := time.Now()
	for {
		var failed error
		for _, ch := range in.Channels {
			post, found, err := in.look(ctx, ch)
			if found {
				return post, err
			}

			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("bg: the channel %s: %w", ch.Name, err))
				continue
			}

			answered = time.Now()
		}

		if err := ctx.Err(); err != nil {
			return seat.Post{}, err
		}

		if failed != nil {
			if time.Since(answered) > or(in.patience, giveUpAfter) {
				return seat.Post{}, failed
			}

			if in.Log != nil {
				in.Log(failed.Error())
			}
		}

		select {
		case <-ctx.Done():
			return seat.Post{}, ctx.Err()
		case <-time.After(or(in.poll, pollEvery)):
		}
	}
}

// look finds the next post of ch that has an address. found is also true when
// the post is there and cannot be recorded.
func (in *Inbox) look(ctx context.Context, ch Channel) (post seat.Post, found bool, err error) {
	from := in.at.Next[ch.ID]
	pos := from
	for e, err := range conversation.Attach(in.Store, ch.ID).Scan(ctx, store.Position(from), 0) {
		if err != nil && !errors.Is(err, event.ErrBadRow) {
			return post, false, errors.Join(err, in.pass(ch, from, pos))
		}

		if err == nil && e.IsPost() && (e.To != "" || len(e.CC) > 0) {
			post = postOf(e, ch)
			if in.Bar != nil {
				post.Barred = in.Bar(e)
			}

			in.at.Next[ch.ID] = pos
			in.at.Given = &given{Post: post, ID: ch.ID, Pos: pos}
			return post, true, in.File.Write(in.at)
		}

		pos++
	}

	return post, false, in.pass(ch, from, pos)
}

// pass goes over rows that are for nobody.
func (in *Inbox) pass(ch Channel, from, to int64) error {
	if from == to {
		return nil
	}

	in.at.Next[ch.ID] = to
	return in.File.Write(in.at)
}

// Done implements seat.Inbox. An id that was not given is done already.
func (in *Inbox) Done(_ context.Context, id string) error {
	if in.at == nil {
		return errors.New("bg: the inbox is not open")
	}

	g := in.at.Given
	if g == nil || g.Post.ID != id {
		return nil
	}

	in.at.Next[g.ID], in.at.Given = g.Pos+1, nil
	return in.File.Write(in.at)
}

// postOf is the post of a row. Its addresses are those that it has: a reply to
// the agent has none, so it does not count as one. Its identity is the stamp of
// the member server, which takes a write only from one who may write there. The
// identity that the row itself names is only a claim, and is not used.
func postOf(e event.Event, ch Channel) seat.Post {
	by := strings.TrimSpace(e.By)
	var content struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(e.Content, &content) // a body that is not one has no text
	return seat.Post{
		ID: e.ID, Channel: ch.Name, Kind: strings.TrimPrefix(string(e.Kind), "post."), Text: content.Text,
		From: e.Participant, Identity: by, Session: e.SessionID, To: append([]string{e.To}, e.CC...), Member: by != "",
	}
}

func or(d, usual time.Duration) time.Duration {
	if d > 0 {
		return d
	}

	return usual
}
