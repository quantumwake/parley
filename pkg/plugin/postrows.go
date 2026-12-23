package plugin

// postrows.go is a conversation's posts as data, for a reader that draws
// them itself (the TUI's stream). `parley read` prints the same rows as
// text (formatPost); this answers the fields that text is made of, so a
// screen can lay a post out without parsing a line meant for an agent.
//
// It is a peek: no cursor moves and nothing is claimed as handled, as the
// TUI's stream has always read (Read with peek). What it answers is seen,
// so, like a peek's print, it is not kept for the next prompt as well.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// PostRow is one post of a conversation, as a screen draws it.
type PostRow struct {
	Pos         int64     // the position `parley read` prints after @
	ID          string    // the event id; what --reply-to names
	Kind        string    // comment, request, claim, move, close, ...
	Speaker     string    // as `parley read` names the author: handle (identity#session)
	Identity    string    // the identity that wrote it
	Participant string    // the handle it spoke under, when it had one
	Session     string    // the client session it came from, when known
	To          string    // its first addressee, "" for everyone
	ReplyTo     string    // the post it answers
	Text        string    // the body, markdown
	Stage       string    // request, claim, move: the board stage
	Outcome     string    // close: resolved | handed_over | dropped
	Subject     string    // claim: what is being worked on
	Via         string    // an agent session wrote it as this identity: "via claude-code session 01J9MYEf"
	At          time.Time // when it was written (client time)

	// Slack is parley's judgement of a post that says it comes from Slack:
	// the zero value for any other post. A screen shows Slack.Mark() and
	// nothing else of the claim; the post's own words are never the mark.
	Slack SlackVerdict
}

// ReadPosts answers the posts of conversation name from position from to
// its head, and the position after the last row scanned (where the next
// read starts). A negative from reads the last tail rows. Rows that are
// not posts (captured blocks, meta rows) are skipped but still counted.
func ReadPosts(ctx context.Context, env Env, name string, from int64, tail int) ([]PostRow, int64, error) {
	read, err := ReadPostPage(ctx, env, name, from, tail)
	return read.Posts, read.Next, err
}

// PostPage is one read of a conversation's posts.
type PostPage struct {
	Posts   []PostRow
	Next    int64 // the position after the last row scanned
	Skipped int   // rows that would not decode; a screen says how many
}

// ReadPostPage is ReadPosts with the count of the rows it could not read.
func ReadPostPage(ctx context.Context, env Env, name string, from int64, tail int) (PostPage, error) {
	page := PostPage{Next: from}
	st, err := StoreFromEnv(env)
	if err != nil {
		return page, err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return page, err
	}

	conv := conversation.Attach(st, id)
	if from < 0 {
		head, err := conv.Head(ctx)
		if err != nil {
			return page, err
		}

		from = max(0, int64(head)-int64(tail))
	}

	var shown []string
	judge := newPostJudge(env)
	page.Next = from
	for e, err := range conv.Scan(ctx, store.Position(from), 0) {
		if errors.Is(err, event.ErrBadRow) {
			page.Next++
			page.Skipped++ // not said on stderr: a screen draws these rows
			continue
		}

		if err != nil {
			return page, err
		}

		pos := page.Next
		page.Next++
		if !e.IsPost() {
			continue
		}

		row := newPostRow(e, pos)
		row.Slack = judge.judge(e)
		page.Posts = append(page.Posts, row)
		shown = append(shown, e.ID)
	}

	unspool(env, shown)
	return page, nil
}

// newPostRow is the row of a post. Every field a screen draws on one line is
// cleaned (cleanField), whatever the work fold says of the post: a client
// chose them. The body stays Markdown.
func newPostRow(e event.Event, pos int64) PostRow {
	row := PostRow{
		Pos: pos, ID: cleanField(e.ID), Kind: cleanField(strings.TrimPrefix(string(e.Kind), "post.")), Speaker: speakerOf(e),
		Identity: cleanField(e.Identity), Participant: cleanField(e.Participant), Session: cleanField(e.SessionID), ReplyTo: cleanField(e.ReplyTo),
		At: time.UnixMilli(e.TSMs), Via: cleanField(viaText(e.Via)),
	}
	if e.To != "" && e.To != "*" && !toEveryone(e.To) {
		row.To = cleanMax(e.To, 0)
	}

	fillContent(&row, e.Content)
	return row
}

// fillContent reads the body fields a screen shows from a post's content.
func fillContent(row *PostRow, content json.RawMessage) {
	var m map[string]any
	if json.Unmarshal(content, &m) != nil {
		return
	}

	row.Text = neutralizeMarks(strings.TrimRight(str(m["text"]), "\n"))
	row.Stage = cleanField(str(m["stage"]))
	row.Outcome = cleanField(str(m["outcome"]))
	row.Subject = cleanField(str(m["subject"]))
}

// Unread answers, for each conversation this reader follows, how many
// rows are past its cursor: what `parley subscriptions` shows as unread,
// keyed by conversation id. A conversation whose head cannot be read is
// left out.
func Unread(ctx context.Context, env Env) map[string]int64 {
	subs := Subscriptions(env)
	if len(subs) == 0 {
		return map[string]int64{}
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return map[string]int64{}
	}

	return unreadIn(ctx, st, subs)
}

// unreadIn is Unread on a store already built.
func unreadIn(ctx context.Context, st store.Store, subs []Subscription) map[string]int64 {
	out := make(map[string]int64, len(subs))
	for _, s := range subs {
		head, err := st.Head(ctx, s.ID)
		if err != nil {
			continue
		}

		out[s.ID] = max(int64(head)-s.Cursor, 0)
	}

	return out
}
