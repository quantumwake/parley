package seat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// State is what an agent is doing, for a person who looks.
type State string

const (
	Working State = "working"
	Idle    State = "idle"
	Stopped State = "stopped" // by parley or a person
	Failed  State = "failed"  // its harness ended, or did not start
	Held    State = "held"    // woken too often; a person must resume it
)

// ErrHeld: posts woke the agent too often, so it is stopped until a person
// resumes it.
var ErrHeld = errors.New("seat: the agent is held")

// handledKept is how many posts a Record remembers as done. An inbox gives a
// post again only when parley was stopped before it could mark it.
const handledKept = 200

// Record is what parley must still know of an agent after it was stopped.
type Record struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Session string `json:"session"`
	Dir     string `json:"dir"`
	Begun   bool   `json:"begun"` // the harness has the session: resume it
	State   State  `json:"state"`
	Reason  string `json:"reason,omitempty"`

	Wakes []time.Time `json:"wakes,omitempty"`
	// Working is the post whose turn has begun and is not known to have ended.
	Working *Post `json:"working,omitempty"`
	// Out is what is still to be posted. Handled are the posts that are done.
	Out []Message `json:"out,omitempty"`
	// Trouble is why the last turn that failed did, for a person on this
	// machine. The channel is told only that it failed.
	Trouble string   `json:"trouble,omitempty"`
	Handled []string `json:"handled,omitempty"`
}

// Message is a post that parley makes for the agent. It answers a post and has
// no address: a reply is for the writer of the post it answers, and the name
// in that post is only what its writer says. So it wakes no other agent.
type Message struct {
	ID      string `json:"id"` // of the new post; the channel keeps one of each
	ReplyTo string `json:"reply_to,omitempty"`
	Channel string `json:"channel,omitempty"`
	Kind    string `json:"kind"`
	Text    string `json:"text"`
}

// The kinds of a Message.
const (
	Answer  = "answer"  // the agent's own words
	Refused = "refused" // parley: a tool needed a person
	Trouble = "trouble" // parley: a turn failed
	OnHold  = "on hold" // parley: the agent is held
)

// Inbox gives the posts of the channels that the agent follows, in order.
type Inbox interface {
	// Next waits for a post. It gives the same one until Done has it, also to
	// another Runner after a stop. After Done it never gives that one again.
	Next(ctx context.Context) (Post, error)
	Done(ctx context.Context, id string) error
}

// Outbox posts for the agent. A Message that it already posted, which its ID
// tells, is posted no second time.
type Outbox interface {
	Post(ctx context.Context, m Message) error
}

// Store keeps the Record. Save has it on the disk when it comes back. One
// Runner at a time has an agent: the caller holds a lock for it.
type Store interface {
	Load(ctx context.Context) (Record, error)
	Save(ctx context.Context, r Record) error
}

// Transcript is the recorded session.
type Transcript interface {
	// Has says whether the agent was given a prompt with text in it.
	Has(ctx context.Context, text string) (bool, error)
}

// Runner owns one agent: it runs while Run does.
type Runner struct {
	Driver     Driver
	Spec       Spec
	Rules      Rules
	Inbox      Inbox
	Outbox     Outbox
	Store      Store
	Transcript Transcript
	NewID      func() string // of a Message
	Now        func() time.Time
	Log        func(line string) // on this machine; nil drops it

	rec   Record
	agent Run
}

// Run starts the agent, or resumes it, and wakes it for each post that is for
// it. It comes back when ctx ends, when the harness fails, or with ErrHeld.
// The agent's process never outlives it, also when it panics.
func (r *Runner) Run(ctx context.Context) error {
	if r.Rules.Name == "" || r.Driver == nil || r.Inbox == nil || r.Outbox == nil || r.Store == nil || r.Transcript == nil || r.NewID == nil || r.Now == nil {
		return errors.New("seat: the runner needs the name of its agent, and each of its parts")
	}

	rec, err := r.Store.Load(ctx)
	if err != nil {
		return err
	}

	r.rec = rec
	if r.rec.State == Held {
		// parley may have been stopped before it told the channel.
		return errors.Join(fmt.Errorf("%w: %s", ErrHeld, r.rec.Reason), r.flush(ctx))
	}

	return r.own(ctx)
}

// own runs the agent, and ends it on every way out.
func (r *Runner) own(ctx context.Context) (err error) {
	err = errors.New("seat: the runner broke") // what a panic leaves
	defer func() {
		if r.agent != nil {
			err = errors.Join(err, r.agent.Stop())
		}

		err = r.end(ctx, err)
	}()
	return r.run(ctx)
}

// Release lets a held agent run again. Only a person asks for it.
func Release(ctx context.Context, s Store) error {
	rec, err := s.Load(ctx)
	if err != nil {
		return err
	}

	rec.State, rec.Reason, rec.Wakes = Stopped, "", nil
	rec.Out = slices.DeleteFunc(rec.Out, func(m Message) bool { return m.Kind == OnHold }) // no longer true
	return s.Save(ctx, rec)
}

// end records why Run comes back.
func (r *Runner) end(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrHeld):
	case ctx.Err() != nil:
		r.rec.State, r.rec.Reason = Stopped, ""
		err = nil
	case err != nil:
		r.rec.State, r.rec.Reason = Failed, err.Error()
	}

	// Also when ctx ended: that is the usual way out.
	return errors.Join(err, r.Store.Save(context.WithoutCancel(ctx), r.rec))
}

func (r *Runner) run(ctx context.Context) error {
	if err := r.open(ctx); err != nil {
		return err
	}

	if err := r.flush(ctx); err != nil {
		return err
	}

	if err := r.takeUp(ctx); err != nil {
		return err
	}

	for {
		if err := r.save(ctx, Idle); err != nil {
			return err
		}

		post, err := r.next(ctx)
		if err != nil {
			return err
		}

		if err := r.wake(ctx, post, ""); err != nil {
			return err
		}
	}
}

func (r *Runner) open(ctx context.Context) error {
	if err := r.Driver.CheckGate(ctx, r.Spec); err != nil {
		return err
	}

	start := r.Driver.Start
	if r.rec.Begun {
		start, r.Spec.SessionID = r.Driver.Resume, r.rec.Session
	}

	agent, err := start(ctx, r.Spec)
	if err != nil {
		return err
	}

	r.agent = agent
	r.rec.Begun, r.rec.Session, r.rec.Reason = true, agent.SessionID(), ""
	r.Rules.Session = r.rec.Session
	return r.save(ctx, Idle)
}

func (r *Runner) save(ctx context.Context, s State) error {
	r.rec.State = s
	return r.Store.Save(ctx, r.rec)
}

// takeUp settles the post that parley was stopped on. The transcript tells
// whether the agent had read it. If so it finishes that turn and does not get
// the post again. If not, the inbox still has the post.
func (r *Runner) takeUp(ctx context.Context) error {
	if r.rec.Working == nil {
		return nil
	}

	post := *r.rec.Working
	read, err := r.Transcript.Has(ctx, framed(post.ID))
	if err != nil {
		return fmt.Errorf("seat: did the agent read the post %s: %w", post.ID, err)
	}

	if !read {
		r.rec.Working = nil
		return nil
	}

	return r.wake(ctx, post, interrupted(post.ID))
}

// next is the next post that wakes the agent. The others are done with.
func (r *Runner) next(ctx context.Context) (Post, error) {
	for {
		post, err := r.nextOrEnd(ctx)
		if err != nil {
			return Post{}, err
		}

		if !slices.Contains(r.rec.Handled, post.ID) {
			wakes, why := r.Rules.Wakes(post)
			if wakes {
				return post, nil
			}

			if why != notAddressed && r.Log != nil {
				r.Log(fmt.Sprintf("the post %.64q is addressed to %s and does not wake it: %s", post.ID, r.Rules.Name, why))
			}
		}

		if err := r.Inbox.Done(ctx, post.ID); err != nil {
			return Post{}, err
		}
	}
}

// nextOrEnd is the next post, or why the agent ended while it was idle.
func (r *Runner) nextOrEnd(ctx context.Context) (Post, error) {
	waiting, cancel := context.WithCancelCause(ctx)
	seen := make(chan struct{})
	defer func() { cancel(nil); <-seen }()
	go func() {
		defer close(seen)
		select {
		case <-r.agent.Done():
			cancel(ErrEnded)
		case <-waiting.Done():
		}
	}()
	post, err := r.Inbox.Next(waiting)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(waiting), ErrEnded) {
		if err = r.agent.Err(); err == nil {
			err = ErrEnded
		}
	}

	return post, err
}

// wake gives the agent post, as prompt or in its frame, and posts what comes
// of it.
func (r *Runner) wake(ctx context.Context, post Post, prompt string) error {
	if prompt == "" {
		var err error
		if prompt, err = frame(post); err != nil {
			return err
		}
	}

	now := r.Now()
	r.rec.Wakes = recent(r.rec.Wakes, now)
	if n := r.Rules.limit(); len(r.rec.Wakes) >= n {
		return r.hold(ctx, post, fmt.Sprintf("posts woke it %d times in an hour", n))
	}

	// On the disk before the agent has it, or a stop now would lose what
	// takeUp needs.
	r.rec.Wakes = append(r.rec.Wakes, now)
	r.rec.Working = &post
	if err := r.save(ctx, Working); err != nil {
		return err
	}

	turn, err := r.agent.Prompt(ctx, prompt)
	if err != nil {
		return err // Working stays: takeUp settles it
	}

	r.settle(post, turn)
	if err := r.Store.Save(ctx, r.rec); err != nil {
		return err
	}

	if err := r.Inbox.Done(ctx, post.ID); err != nil {
		return err
	}

	return r.flush(ctx)
}

// settle records a turn that ended: post is done, and its answer is to be
// posted. One Save has both.
func (r *Runner) settle(post Post, turn Turn) {
	r.rec.Working = nil
	r.rec.Handled = append(r.rec.Handled, post.ID)
	if n := len(r.rec.Handled) - handledKept; n > 0 {
		r.rec.Handled = r.rec.Handled[n:]
	}

	if text := strings.TrimSpace(turn.Text); text != "" && text != NoReply {
		r.say(post, Answer, text)
	}

	if len(turn.Refused) > 0 {
		r.say(post, Refused, "parley refused this agent a tool that needs a person: "+toolNames(turn.Refused))
	}

	if turn.Failure != "" {
		r.rec.Trouble = turn.Failure
		r.say(post, Trouble, "the turn of this agent failed. The reason is on its machine.")
	}
}

func (r *Runner) say(post Post, kind, text string) {
	r.rec.Out = append(r.rec.Out, Message{ID: r.NewID(), ReplyTo: post.ID, Channel: post.Channel, Kind: kind, Text: text})
}

// toolName is a name and nothing more: a harness may give a command line.
var toolName = regexp.MustCompile(`^[A-Za-z][0-9A-Za-z_-]{0,63}$`)

func toolNames(tools []string) string {
	var names []string
	for _, t := range tools {
		if !toolName.MatchString(t) {
			t = "a tool"
		}

		if !slices.Contains(names, t) {
			names = append(names, t)
		}
	}

	return strings.Join(names, ", ")
}

// flush posts what the record still has.
func (r *Runner) flush(ctx context.Context) error {
	for len(r.rec.Out) > 0 {
		if err := r.Outbox.Post(ctx, r.rec.Out[0]); err != nil {
			return err
		}

		r.rec.Out = r.rec.Out[1:]
		if err := r.Store.Save(ctx, r.rec); err != nil {
			return err
		}
	}

	return nil
}

// hold stops the agent until a person releases it. The post stays in the
// inbox, and the channel is told.
func (r *Runner) hold(ctx context.Context, post Post, why string) error {
	r.rec.Reason = why
	r.say(post, OnHold, fmt.Sprintf("this agent is held: %s. A person must resume it.", why))
	if err := r.save(ctx, Held); err != nil {
		r.rec.Out = r.rec.Out[:len(r.rec.Out)-1] // the next run holds it, and says so
		return err
	}

	return errors.Join(fmt.Errorf("%w: %s", ErrHeld, why), r.flush(ctx))
}
