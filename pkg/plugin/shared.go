package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/conversation"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/store"
	adapter "github.com/quantumwake/parley/pkg/store/statefs"
)

// Shared conversations (story 2): create, list, join (subscribe), post,
// read, and the turn-boundary injection the UserPromptSubmit hook does.
// Discovery is the directory's tenant-wide listing (the deployed directory
// stamps only the tenant claim, so every member sees every conversation);
// access is the ticket rule (owner, tenant admin, or a grant). Subscriptions
// and cursors are client-owned files under the data dir, per session
// (session.go).

// Subscription is one file under <data>/subscriptions/.
type Subscription struct {
	Name       string `json:"name"`
	ID         string `json:"id"`
	Mode       string `json:"mode"`        // full | digest
	DigestPick string `json:"digest_pick"` // all | first | <persona>
	Cursor     int64  `json:"cursor"`      // next position to read
	// Watermark, on the machine record only, is the furthest any session
	// here has read: where a new session starts, so it is not replayed
	// what others handled long ago. Cursor there is the terminal's
	// position (handled.go), which a session that skipped ahead or
	// dropped a post does not move.
	Watermark int64 `json:"watermark,omitempty"`
	JoinedMs  int64 `json:"joined_ms"`
	// Participant is the handle this agent speaks under in this
	// conversation, declared with `join --as`. It distinguishes speakers
	// that share one identity (several sessions, one key). Display and
	// addressing only: nothing attests it.
	Participant string `json:"participant,omitempty"`
	// Label is the conversation's name when it was renamed after this
	// follow began. The files stay keyed by Name, so the cursors and the
	// session records keep their key; Label is display only.
	Label string `json:"label,omitempty"`
}

// Shown is the name to print for this follow: the one it was last reached
// by, which differs from Name once the conversation is renamed.
func (s Subscription) Shown() string {
	if s.Label != "" {
		return shownChannel(s.Label)
	}

	return shownChannel(s.Name)
}

// MaxSubscriptions is the per-agent cap (plan 3.9).
const MaxSubscriptions = 20

func subsDir(env Env) string { return filepath.Join(env.DataDir, "subscriptions") }

func subFile(env Env, name string) string {
	return filepath.Join(subsDir(env), strings.NewReplacer("/", "%2F", "#", "%23", " ", "%20").Replace(name))
}

// Subscriptions lists the local subscriptions, oldest first.
// In a session, only subscriptions this session has joined are returned.
// Without a session (plain terminal), all machine subscriptions are returned.
func Subscriptions(env Env) []Subscription {
	entries, err := os.ReadDir(subsDir(env))
	if err != nil {
		return nil
	}

	var out []Subscription
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}

		b, err := os.ReadFile(filepath.Join(subsDir(env), e.Name()))
		if err != nil {
			continue
		}

		var s Subscription
		if json.Unmarshal(b, &s) == nil && s.ID != "" {
			// In an agent session, check if this session has joined this
			// subscription. A viewer follows what the machine follows.
			if env.Session != "" && !isViewer(env) {
				if st, ok := readSession(env, s.Name); !ok || !st.Joined {
					continue
				}
			}
			out = append(out, overlaySession(env, s))
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].JoinedMs < out[j].JoinedMs })

	// A conversation joined again under its new name, before joins looked
	// for the follow by id, has two records. The oldest is the follow; the
	// other would deliver every post a second time.
	seen := map[string]bool{}
	kept := out[:0]
	for _, s := range out {
		if seen[s.ID] {
			continue
		}
		seen[s.ID] = true
		kept = append(kept, s)
	}

	return kept
}

// followed is the follow of conversation id on this machine, under
// whichever name it was joined.
func followed(env Env, id string) (Subscription, bool) {
	machine := env
	machine.Session = ""
	for _, s := range Subscriptions(machine) {
		if s.ID == id {
			return s, true
		}
	}

	return Subscription{}, false
}

// followedAs is the follow last reached by name: joined under it, or
// relabelled to it after a rename. It reads only local files.
func followedAs(env Env, name string) (Subscription, bool) {
	machine := env
	machine.Session = ""
	for _, s := range Subscriptions(machine) {
		if strings.EqualFold(s.Name, name) || strings.EqualFold(s.Label, name) {
			return s, true
		}
	}

	return Subscription{}, false
}

// relabel records name on the follow s when the conversation was reached
// by a name it was not joined under: it was renamed. An id is not a name,
// and the name it was joined under clears the label.
func relabel(env Env, s Subscription, name string) {
	name = strings.TrimSpace(name)
	if name == "" || looksLikeID(name) || strings.EqualFold(name, s.Label) {
		return
	}

	m, ok := readMachine(env, s.Name)
	if !ok {
		return
	}

	m.Label = name
	if strings.EqualFold(name, m.Name) {
		m.Label = ""
	}
	if m.Label == s.Label {
		return
	}

	if err := writeJSONFile(subFile(env, s.Name), m); err != nil {
		logLine(env, "relabel", err.Error())
	}
}

// CreateShared opens a shared conversation owned by the caller's identity.
func CreateShared(ctx context.Context, env Env, name, description string, tags []string, w io.Writer) error {
	env, err := GuardWrite(ctx, env, WriteIntent{Action: "create", Channel: name})
	if err != nil {
		return err
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	ns, err := st.Open(ctx, name, naming.Shared{Name: name, Description: description, Tags: tags}.Scope())
	if err != nil {
		return err
	}

	// An existing channel from before namespaces carried a class gets its
	// class (best effort; the directory refuses anyone but its owner).
	naming.EnsureClass(ctx, st, ns)

	NamesPut(env, ns.DisplayName, ns.ID)

	// Follow what you just made. Owning a conversation you do not follow
	// has no use: the creator invites people into it and then hears
	// nothing, which is how a new channel once nearly went unread on the
	// day it was made.
	followed := "you follow it"
	if err := Join(ctx, env, ns.DisplayName, "full", "all", "", io.Discard); err != nil {
		followed = "could not follow it (" + err.Error() + "); run `parley join " + ns.DisplayName + "`"
	}

	fmt.Fprintf(w, "created %s (%s); %s\nothers in the tenant can list it; share it with `parley grant <name> --user <identity> --access read,write` (you own it)\n%s\n", ns.DisplayName, ns.ID, followed, shellAdvice(env))
	return nil
}

// ListShared prints shared conversations in the tenant: one directory
// query. The access column comes from ownership against this identity's
// membership (owner, admin, tenant-wide); a namespace owned by someone
// else shows "grant?" because a bearer cannot list its own grants yet
// (a statefs request); `join` finds out for one conversation by reading it.
// SharedRow is one shared conversation for list and the TUI.
type SharedRow struct {
	Name, ID, Access, Subscribed, Description string
	Tags                                      string
}

func ListSharedRows(ctx context.Context, env Env, tag, q string) ([]SharedRow, error) {
	st, err := StoreFromEnv(env)
	if err != nil {
		return nil, err
	}

	filter := store.Scope{"kind": "conversation", "mode": string(naming.ModeShared)}
	if tag != "" {
		filter["tags"] = []string{tag}
	}

	metas, err := st.Find(ctx, filter, 200)
	if err != nil {
		return nil, err
	}

	me := MyClaims(ctx, env)
	subs := map[string]Subscription{}
	for _, s := range Subscriptions(env) {
		subs[s.ID] = s
	}

	var rows []SharedRow
	var legacy []store.Namespace
	for _, m := range metas {
		if q != "" && !strings.Contains(strings.ToLower(m.DisplayName+" "+str(m.Scope["description"])), strings.ToLower(q)) {
			continue
		}

		access := "grant?"
		switch {
		case m.Owner == "":
			access = "tenant"
		case me.Membership != "" && m.Owner == me.Membership:
			access = "owner"
		case me.IsAdmin:
			access = "admin"
		}

		if access == "owner" && naming.NeedsClass(m) {
			legacy = append(legacy, m)
		}

		sub := "-"
		if s, ok := subs[m.ID]; ok {
			sub = s.Mode
		}

		rows = append(rows, SharedRow{Name: plainLine(m.DisplayName), ID: m.ID, Access: access, Subscribed: sub, Description: plainLine(str(m.Scope["description"])), Tags: plainLine(fmt.Sprint(m.Scope["tags"]))})
	}

	classifyOwned(ctx, st, me, legacy)
	return rows, nil
}

func ListShared(ctx context.Context, env Env, tag, q string, w io.Writer) error {
	rows, err := ListSharedRows(ctx, env, tag, q)
	if err != nil {
		return err
	}

	fmt.Fprintf(w, "%-28s %-10s %-10s  %s\n", "name", "access", "subscribed", "description [tags]")
	for _, r := range rows {
		fmt.Fprintf(w, "%-28s %-10s %-10s  %s %s\n", plainLine(r.Name), r.Access, r.Subscribed, plainLine(r.Description), plainLine(r.Tags))
	}
	return nil
}

// Join subscribes this agent to a shared conversation after proving it can
// read it. mode is full or digest. In a session, join marks the subscription
// as joined and preserves any existing cursor; without a session, it behaves
// as before (machine-wide join).
func Join(ctx context.Context, env Env, name, mode, pick, as string, w io.Writer) error {
	if as != "" {
		if err := ValidHandle(as); err != nil {
			return err
		}
	}

	if mode == "" {
		mode = "full"
	}

	if pick == "" {
		pick = "all"
	}

	env, err := GuardWrite(ctx, env, WriteIntent{Action: "join", Channel: name})
	if err != nil {
		return err
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return err
	}

	// A conversation already followed under its old name is joined under
	// that record, not a second one beside it.
	shown := name
	if s, ok := followed(env, id); ok && !strings.EqualFold(s.Name, name) {
		relabel(env, s, name)
		name = s.Name
	}

	_, following := readMachine(env, name)
	if !following && len(Subscriptions(env)) >= MaxSubscriptions {
		return fmt.Errorf("join: this agent already follows %d conversations (the cap); leave one first", MaxSubscriptions)
	}

	head, err := st.Head(ctx, id)
	if errors.Is(err, store.ErrRefused) {
		return fmt.Errorf("join: no read access to %q; ask a tenant admin for a grant", name)
	}

	if err != nil {
		return err
	}

	cursor := int64(head)
	// Joining a conversation this machine already follows keeps the
	// reader where it is: a session at its own cursor, or where a new
	// session starts when it has none yet (newSessionCursor); the terminal at
	// the machine's. The terminal's backlog stays its own either way: a
	// session ahead of it does not move it (saveHandled). Only for the
	// same conversation: a name joined again for another one starts at its
	// head.
	if m, ok := readMachine(env, name); ok && m.ID == id {
		cursor = m.Cursor
		switch {
		case isViewer(env):
			cursor = viewerStart(env, m)
		case env.Session != "":
			cursor = newSessionCursor(m)
		}

		if st, ok := readSession(env, name); ok && env.Session != "" {
			cursor = st.Cursor
		}
	}

	// With a roster, a name for a conversation follows the roster too, in a
	// session, a terminal tab or a script, and changes no identity: `parley
	// participant` does that (roster.go).
	if as != "" {
		if c, err := checkRosterName(env, as); err != nil {
			return err
		} else if c.To != nil {
			return fmt.Errorf("%q acts as %s in the roster, and this session acts as %s: choose the name with `parley participant %s` first", as, c.To, refOf(env), as)
		}
	}

	chosen := as
	if as == "" {
		// A join that names no handle speaks under the session's, so a
		// seat does not go back to being a laptop name by forgetting a
		// flag (participant.go).
		as = Participant(env)
	}

	s := Subscription{Name: name, ID: id, Mode: mode, DigestPick: pick, Cursor: cursor, JoinedMs: time.Now().UnixMilli(), Participant: as}
	if m, ok := readMachine(env, name); ok {
		s.Label = m.Label
	}
	if err := placeSub(env, s); err != nil {
		return err
	}

	named := nameFromJoin(env, chosen)
	who := ""
	if as != "" {
		who = fmt.Sprintf(" as %q", as)
	}

	fmt.Fprintf(w, "subscribed to %s (%s)%s in %s mode from position %d\n", shown, id, who, mode, cursor)
	if named {
		fmt.Fprintf(w, "this session's name is %q now\n", as)
	}

	fmt.Fprintln(w, shellAdvice(env))
	return nil
}

// Leave unsubscribes from a conversation. In an agent session, only this
// session's membership is cleared (cursor is preserved). From a terminal
// or a script (a viewer, or no session), the machine record and all
// session records are removed: follows are the machine's.
func Leave(env Env, name string, w io.Writer) error {
	env, err := GuardWrite(context.Background(), env, WriteIntent{Action: "leave", Channel: name})
	if err != nil {
		return err
	}

	shown := name
	// A renamed conversation is left by its new name too: the files stay
	// under the name it was joined by.
	if _, ok := readMachine(env, name); !ok {
		if s, ok := followedAs(env, name); ok {
			name = s.Name
		}
	}

	if env.Session != "" && !isViewer(env) {
		// In a session, clear the joined flag but preserve the cursor.
		st, ok := readSession(env, name)
		if !ok {
			return fmt.Errorf("leave: not subscribed to %q", shown)
		}
		st.Joined = false
		if err := writeJSONFile(sessionFile(env, name), st); err != nil {
			return err
		}
		fmt.Fprintf(w, "left %s\n", shown)
		return nil
	}

	// Without a session, remove the machine record and all session records.
	if err := os.Remove(subFile(env, name)); err != nil {
		return fmt.Errorf("leave: not subscribed to %q", shown)
	}

	removeSessions(env, name)
	_ = os.Remove(handledFile(env, name))

	fmt.Fprintf(w, "left %s\n", shown)
	return nil
}

// Post appends one post to a shared conversation as this identity.
func Post(ctx context.Context, env Env, name, kind, text, to, replyTo string, tags []string, w io.Writer, opts ...PostOption) error {
	var o postOptions
	for _, opt := range opts {
		opt(&o)
	}
	to, cc := SplitRecipients([]string{to}, text)

	if err := checkPersonKinds(event.Kind("post."+strings.TrimPrefix(kind, "post.")), env.Session); err != nil {
		return fmt.Errorf("post %s: %w", strings.TrimPrefix(kind, "post."), err)
	}

	action, err := postAction(event.Kind("post."+strings.TrimPrefix(kind, "post.")), o.action)
	if err != nil {
		return fmt.Errorf("post %s: %w", strings.TrimPrefix(kind, "post."), err)
	}

	env, err = GuardWrite(ctx, env, WriteIntent{Action: "post", Channel: name, Kind: strings.TrimPrefix(kind, "post.")})
	if err != nil {
		return err
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return err
	}

	// A name an older parley made from the folder is no name, and a change
	// of identity is noted, before the post reads the session's name: after
	// a change, the old name is not this identity's (actingchange.go).
	dropFolderName(env)
	postNotice(ctx, env)
	k := event.Kind("post." + strings.TrimPrefix(kind, "post."))
	e := event.Event{
		ID: event.NewID(), TSMs: time.Now().UnixMilli(), Source: event.SourceClaudeCode, Kind: k,
		SessionID: env.Session, Identity: authorOf(env), Participant: ParticipantFor(env, id), To: to, CC: event.CC(cc), ReplyTo: replyTo, Tags: tags,
		Via: env.Via,
	}
	if memberStamp != nil {
		e.By = strings.TrimSpace(memberStamp(env))
	}

	// A post with no name from an agent session is refused (actingchange.go).
	if err := needName(env, e.Participant); err != nil {
		return fmt.Errorf("post %s: %w", strings.TrimPrefix(string(k), "post."), err)
	}
	if replyTo != "" {
		e.ParentID, e.Thread = replyTo, replyTo
	} else {
		e.Thread = e.ID
	}

	content := map[string]any{"text": text}
	if action != nil {
		content["action"] = action
	}

	if o.usedApproval != "" && k == event.KindPostStatus {
		content["used_approval"] = o.usedApproval
	}

	if k == event.KindPostClose {
		content["outcome"] = o.outcome
	}

	if o.forHolder != "" {
		if k != event.KindPostClose {
			return fmt.Errorf("post %s: --for belongs on a close", strings.TrimPrefix(string(k), "post."))
		}

		content["for"] = o.forHolder
		if ev := strings.TrimSpace(o.evidence); ev != "" {
			content["evidence"] = ev
		}
	}

	subject := strings.TrimSpace(o.subject)
	if subject != "" && k == event.KindPostClaim && replyTo == "" {
		content["subject"] = subject
	}
	if obj := strings.TrimSpace(o.objective); obj != "" && (k == event.KindPostRequest || k == event.KindPostClaim) {
		content["objective"] = obj
	}
	stage, project := strings.TrimSpace(o.stage), strings.TrimSpace(o.project)
	if stage != "" {
		content["stage"] = stage
	}
	if project != "" {
		content["project"] = project
	}
	if ev := strings.TrimSpace(o.evidence); ev != "" && k == event.KindPostMove {
		content["evidence"] = ev
	}
	if isLodestar(k) {
		body, err := checkLodestar(k, text, o)
		if err != nil {
			return fmt.Errorf("post %s: %w", strings.TrimPrefix(string(k), "post."), err)
		}
		content = body
	}

	fields, err := initiativeFields(k, o.outcome, o)
	if err != nil {
		return fmt.Errorf("post %s: %w", strings.TrimPrefix(string(k), "post."), err)
	}
	for key, v := range fields {
		content[key] = v
	}

	// A request on a stage that names nobody goes to the agents placed on
	// that stage (routing by stage). statefs.ai never
	// rewrites a post, so the poster addresses it. A post that names anyone
	// has a To: SplitRecipients puts the first name there and only the rest
	// in CC.
	var routed []string
	if k == event.KindPostRequest && e.To == "" && stage != "" {
		if routed = stageRecipients(ctx, env, id, stage, e.Identity, e.Participant); len(routed) > 0 {
			e.To, e.CC = routed[0], event.CC(routed[1:])
		}
	}

	body, _ := json.Marshal(content)
	e.Content = body

	// Work posts are checked first, so a refusal says what to do instead
	// of a bare validation error.
	var work *workLog
	if isWork(k) || o.outcome != "" || subject != "" || stage != "" || project != "" {
		if work, err = foldWork(ctx, env, st, id, name); err != nil {
			return err
		}

		var gate moveGate
		// The gate is on the stage the work is leaving. The stage named on
		// the move is where it is going, and entering that is free. No
		// current stage means there is nothing to leave.
		if k == event.KindPostMove && stage != "" {
			if item := work.Items[work.Claims[replyTo]]; item != nil && item.Stage != "" {
				gate = workflowGate(ctx, env, id, item.Stage)
				gate.Evidence = strings.TrimSpace(o.evidence)
			}
		}

		var err error
		if o.forHolder != "" {
			err = checkCloseFor(work, e, replyTo, o.outcome)
		} else {
			err = checkWorkAs(work, k, e, replyTo, o.outcome, subject, stage, project, gate)
		}

		if err != nil {
			return fmt.Errorf("post %s: %w", strings.TrimPrefix(string(k), "post."), err)
		}
	}

	if err := e.Validate(); err != nil {
		return err
	}

	pos, err := conversation.Attach(st, id).Append(ctx, false, e)
	if err != nil {
		return kindRefusal(err, k, name)
	}

	fmt.Fprintf(w, "posted %s to %s at position %d (event %s)\n", k, name, pos, e.ID)
	if len(routed) > 0 {
		fmt.Fprintf(w, "routed to stage %s: %s\n", stage, plainLine(strings.Join(routed, ", ")))
	}

	// Two claims can pass the check at once, and a claim on a subject is
	// never refused by it; the earlier one holds. Say so to the one that lost.
	if k == event.KindPostClaim {
		if after, err := foldWork(ctx, env, st, id, name); err == nil {
			if note := claimOutcome(after, e.ID); note != "" {
				fmt.Fprintln(w, note)
			}
		}
	}

	return nil
}

// Read prints the rows of a shared conversation from a position (default:
// the subscription cursor) and advances the cursor unless peek. With wait
// > 0 it blocks, polling the head every two seconds, until a row that this
// session did not write exists or the wait is over, so an agent can wait
// for the others inside its own turn without waking on its own post.
func Read(ctx context.Context, env Env, name string, from int64, peek bool, wait time.Duration, w io.Writer) error {
	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return err
	}

	if !peek {
		seatViewer(env) // a viewer reads from a cursor of its own
		if err := printKept(env, w); err != nil {
			return err
		}
	}

	var sub *Subscription
	for _, s := range Subscriptions(env) {
		if s.ID == id {
			c := s
			sub = &c
		}
	}
	if sub != nil {
		relabel(env, *sub, name)
	}

	defaulted := from < 0
	if from < 0 {
		from = 0
		if sub != nil {
			from = sub.Cursor
		}
	}

	conv := conversation.Attach(st, id)
	if wait > 0 {
		me := authorOf(env)
		deadline := time.Now().Add(wait)
		checked := from
		for {
			head, err := conv.Head(ctx)
			if err != nil {
				return err
			}

			others := false
			for e, err := range conv.Scan(ctx, store.Position(checked), head) {
				if err != nil {
					return err
				}

				checked++
				others = others || !fromMe(env, me, e)
			}

			if others || time.Now().After(deadline) {
				break
			}

			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}

	var rows []nsRow
	last := from
	for e, err := range conv.Scan(ctx, store.Position(from), 0) {
		if err != nil {
			return err
		}

		last++
		rows = append(rows, nsRow{e: e, pos: last})
	}

	if peek || sub == nil {
		return printRead(env, w, name, rows, last, true, "")
	}

	// Rows before an explicit --from past the cursor are not read here, so
	// nothing may be counted as handled from it: it reads as a peek.
	if !defaulted && from > sub.Cursor {
		return printRead(env, w, name, rows, last, true, fmt.Sprintf("--from %d is past this reader's cursor %d; `parley read %s` reads from the cursor", from, sub.Cursor, name))
	}

	return handleRead(env, w, *sub, name, rows, last, defaulted)
}

// handleRead is a read that moves the cursor: the rows past it are handled
// by this reader, so it takes them the way a delivery does (handled.go).
// Under the handled lock it drops, when reading from the cursor, what was
// handled here since it read; claims what it takes; keeps a held copy of
// it; and moves the cursor. Then it lets the lock go and prints, even when
// the cursor could not be saved, and forgets the copy once the print has
// landed. A print that fails leaves the copy to the next reader of this
// seat. A read that cannot have the lock in time prints as a peek and
// moves nothing.
func handleRead(env Env, w io.Writer, sub Subscription, name string, rows []nsRow, last int64, defaulted bool) error {
	unlockSeat, ok := lockDelivery(env)
	if !ok {
		return printRead(env, w, name, rows, last, true, "another delivery for this session is running")
	}
	defer unlockSeat()

	release, ok := lockHandled(context.Background(), env)
	if !ok {
		return printRead(env, w, name, rows, last, true, "another reader here was deciding")
	}
	defer release()

	cur, _ := ownCursor(env, sub.Name)
	claimed := othersClaimed(env, sub)
	var seats []localSeat
	if env.Session == "" {
		seats = localSeats(env)
	}

	me := authorOf(env)
	handled := func(r nsRow) bool { return r.pos <= cur || claimed.has(r.pos) }
	var show []nsRow
	var take []pendingPost
	var left []leftPost
	for _, r := range rows {
		if defaulted && handled(r) {
			continue // handled here since this read began: not shown again
		}

		show = append(show, r)
		if handled(r) || fromMe(env, me, r.e) {
			continue
		}

		if env.Session == "" {
			if to, leave := terminalLeaves(env, sub, r.e, r.pos, seats); leave {
				left = append(left, leftPost{Pos: r.pos, Sid: to}) // shown, but its session's
				continue
			}
		}

		take = append(take, pendingPost{sub: sub, e: r.e, pos: r.pos})
	}

	if err := claimHandled(env, take); err != nil {
		release()
		return errors.Join(printRead(env, w, name, rows, last, true, "nothing was taken"), err)
	}

	if err := recordLeft(env, sub, left, nil); err != nil {
		unclaimHandled(env, take)
		release()
		return errors.Join(printRead(env, w, name, rows, last, true, "nothing was taken"), err)
	}

	held, prefix, err := holdRead(env, take)
	if err != nil {
		release()
		return errors.Join(printRead(env, w, name, rows, last, true, "the posts could not be held"), cursorSaveError(sub.Name, err))
	}

	saveErr := advanceRead(env, sub, last, cur)
	release()
	if written, err := printRows(env, w, name, show); err != nil {
		if held != "" {
			keepUnwritten(env, name, held, prefix, take, show[:written])
		}

		return err
	}

	finishRead(w, len(show), last)

	if held != "" {
		_ = os.Remove(held)
	}

	return saveErr
}

// holdRead keeps a copy of what a read takes until its print lands, as a
// held file of its own (handled.go), never in the capped context spool: a
// session's is shown at its next turn (drainDelivery), the terminal's
// printed by its next wait (takeWake). It answers the file and its prefix.
func holdRead(env Env, take []pendingPost) (string, string, error) {
	if len(take) == 0 {
		return "", "", nil
	}

	prefix := heldReadPrefix
	body := heldBody(env, deliveryLines(env, take), "")
	if printsLikeTerminal(env) {
		prefix, body = heldWakePrefix, []byte(formatWake(env, take))
	}

	path, err := writeHeld(heldDir(env), prefix, heldSuffix(env), body)
	return path, prefix, err
}

// heldDir is where this seat's held copies go: the terminal's beside its
// wake files, a session's beside its delivering.jsonl.
func heldDir(env Env) string {
	if printsLikeTerminal(env) {
		return waitDir(env)
	}

	return filepath.Join(sessionsDir(env), env.Session)
}

func heldSuffix(env Env) string {
	if printsLikeTerminal(env) {
		return ""
	}

	return ".jsonl"
}

// heldBody is a held copy's contents: for a session, its lines as a
// delivery file holds them (JSON strings); for the terminal, terminal text.
func heldBody(env Env, lines []string, terminal string) []byte {
	if printsLikeTerminal(env) {
		return []byte(terminal)
	}

	var b []byte
	for _, l := range lines {
		j, _ := json.Marshal(l)
		b = append(append(b, j...), '\n')
	}

	return b
}

// advanceRead moves the reader's cursor to last, under the handled lock:
// a session's own, and the machine watermark as far as saveHandled allows;
// the terminal's, which is the machine cursor.
func advanceRead(env Env, sub Subscription, last, cur int64) error {
	if last <= cur {
		return nil
	}

	if env.Session == "" {
		if err := advanceMachine(env, sub.Name, last); err != nil {
			return cursorSaveError(sub.Name, err)
		}

		return nil
	}

	sub.Cursor = last
	if err := saveHandled(env, sub, cur, nil); err != nil {
		return cursorSaveError(sub.Name, err)
	}

	return nil
}

// printRead prints rows the way `parley read` always has, then forgets the
// kept copies of what it printed. note, when set, says why a read that
// would have moved the cursor did not.
func printRead(env Env, w io.Writer, name string, rows []nsRow, last int64, peek bool, note string) error {
	if _, err := printRows(env, w, name, rows); err != nil {
		return err
	}

	switch {
	case note != "":
		fmt.Fprintf(w, "%d rows (cursor unchanged: %s; read again); next position %d\n", len(rows), note, last)
	case peek:
		fmt.Fprintf(w, "%d rows (peek: cursor unchanged); next position %d\n", len(rows), last)
	default:
		finishRead(w, len(rows), last)
	}

	return nil
}

func finishRead(w io.Writer, n int, last int64) {
	fmt.Fprintf(w, "%d new rows; next position %d\n", n, last)
}

// printRows prints rows and answers how many were written whole. What it
// printed is now seen, so it is not kept for the next prompt as well,
// whether or not the cursor moves (a peek shows it too).
func printRows(env Env, w io.Writer, name string, rows []nsRow) (int, error) {
	var shown []string
	defer func() { unspool(env, shown) }()
	judge := newPostJudge(env)
	auth, now := newMarkAuth(env), judgeNow()
	for i, r := range rows {
		if _, err := fmt.Fprintln(w, auth.checkMarks(renderPostLine(postLine{Form: formBare, Channel: name, Judge: judge, Event: r.e, Pos: r.pos}), now)); err != nil {
			return i, err
		}

		shown = append(shown, r.e.ID)
	}

	return len(rows), nil
}

// keepUnwritten replaces a read's held copy, after its print was cut
// (`parley read … | head`), with what it had not written yet, and lets it
// go to the next reader. More than one turn's worth becomes one line that
// says where the read was cut and how to see the rest: the cursor is past
// those posts, and they are this reader's, one peek away.
func keepUnwritten(env Env, name, held, prefix string, take []pendingPost, written []nsRow) {
	done := make(map[int64]bool, len(written))
	for _, r := range written {
		done[r.pos] = true
	}

	var rest []pendingPost
	for _, it := range take {
		if !done[it.pos] {
			rest = append(rest, it)
		}
	}

	_ = os.Remove(held)
	if len(rest) == 0 {
		return
	}

	var body []byte
	switch {
	case len(rest) > InjectMaxMessages:
		at := rest[0].pos - 1
		line := fmt.Sprintf("[%s] parley read was cut at @%d: `parley read %s --from %d --peek` shows the %d posts from there", rest[0].sub.Shown(), at, cleanField(name), at, len(rest))
		body = heldBody(env, []string{"- " + line}, line+"\n")
	case printsLikeTerminal(env):
		body = []byte(formatWake(env, rest))
	default:
		body = heldBody(env, deliveryLines(env, rest), "")
	}

	if path, err := writeHeld(heldDir(env), prefix, heldSuffix(env), body); err == nil {
		letHeldGo(path, prefix)
	}
}

// InjectBudget bounds what one turn receives across subscriptions (plan 3.10).
const (
	InjectMaxMessages  = 20
	InjectMaxBytes     = 8 << 10
	InjectMaxPostBytes = 2 << 10 // one post's body in the digest; the rest is one `parley read` away
)

// pendingPost is one row a session has not been shown yet.
type pendingPost struct {
	sub  Subscription
	e    event.Event
	pos  int64  // position after the row
	mine bool   // addressed to this reader
	hold bool   // worth holding this session's turn for (see holdsTurn)
	work string // for a work post, where its item stands now
}

// judge fills in what the conversation's fold says about the post: where
// its work stands, and whether to hold the turn for it. A repeat of an
// earlier post's event id is shown for what it is, and never acted on.
func (it *pendingPost) judge(l *workLog) {
	if first, ok := l.repeatOf(it.e, it.pos-1); ok {
		it.work, it.hold = fmt.Sprintf(" [ignored: it repeats the event id of @%d]", first), false
		return
	}

	it.work, it.hold = workMark(l, it.e), holdsTurn(it.e, it.mine, l)
}

// holdsTurn says whether a post should stop this session from going idle,
// as against merely being shown to it. Every post is delivered either way;
// this decides which ones are the reader's to act on.
//
// A post addressed to someone else never holds a turn: a channel of agents
// all being told to "handle" a question meant for one of them is how they
// all answer it. What is left — addressed to this reader, or addressed to
// nobody — holds only when it asks for something: a question or a request.
// Talk (answer, comment, report, status, artifact) is read, not answered.
// A question already claimed or answered is talk by the time it arrives.
// A close that gives a request or a question back asks again (givenBack).
//
// A post wakes a seat only when that seat is a recipient, or the post
// says @everyone, whoever wrote it. A post with no @ at all wakes only
// for a question or a request, or the author of the post it replies to
// (mine, see repliesToMine).
func holdsTurn(e event.Event, mine bool, l *workLog) bool {
	if len(recipients(e)) > 0 {
		for _, to := range recipients(e) {
			if toEveryone(to) {
				return true
			}
		}

		return mine
	}

	if mine {
		return true
	}

	if l.givenBack(e) {
		return true
	}

	if e.Kind != event.KindPostQuestion && e.Kind != event.KindPostRequest {
		return false
	}

	if l != nil {
		if item := l.Items[e.ID]; item != nil && item.State != WorkOpen {
			return false
		}
	}

	return true
}

// pending collects the rows past each subscription's cursor that this
// session should see, honoring mode, and advances and saves the cursors,
// including over its own posts.
//
// Delivery is exclusive per session: a background wait, the Stop hook and
// prompt injection can run at the same moment, and each must read the
// cursor the last one saved, or two of them deliver the same row.
func pending(ctx context.Context, env Env, st store.Store, subs []Subscription) []pendingPost {
	items, _, _ := pendingRound(ctx, env, st, subs)
	return items
}

// pendingRound is pending for callers that must know how the round went:
// ran is false when another delivery held the lock, and failed maps each
// conversation that could not be read to its error. A read error never
// passes for a quiet conversation; the rows read before it still count.
//
// What it takes it also keeps in a held file (heldTurnPrefix) until its
// caller has written the posts out: pendingRound leaves that file for the
// next turn, as a hook the host killed would; injectTurn answers it so its
// caller can forget it once the output is written (forgetHeld).
func pendingRound(ctx context.Context, env Env, st store.Store, subs []Subscription) (items []pendingPost, ran bool, failed map[string]error) {
	items, ran, failed, _ = pendingRoundHeld(ctx, env, st, subs)
	return items, ran, failed
}

func pendingRoundHeld(ctx context.Context, env Env, st store.Store, subs []Subscription) (items []pendingPost, ran bool, failed map[string]error, held string) {
	unlock, ok := lockDelivery(env)
	if !ok {
		return nil, false, nil, "" // another delivery for this session holds it; the next round sees what it saved
	}
	defer unlock()

	me := authorOf(env)
	failed = map[string]error{}

	// Work marks share one deadline across the round, so several busy
	// conversations cannot add up past a hook's timeout.
	markCtx, cancelMarks := context.WithTimeout(ctx, workFoldTimeout)
	defer cancelMarks()

	// Each conversation is its own round trip. Reading them one after
	// another is what made UserPromptSubmit take about a second per
	// follow. The delivery lock is already held, so the parallel reads
	// cannot interleave with another delivery of this session.
	parts := make([][]pendingPost, len(subs))
	ends := make([]int64, len(subs))
	drops := make([][]int64, len(subs))
	errs := make([]error, len(subs))
	var wg sync.WaitGroup
	sem := make(chan struct{}, pendingParallel)
	for i := range subs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			parts[i], ends[i], drops[i], errs[i] = readSubPending(ctx, markCtx, env, st, subs[i], me)
		}(i)
	}
	wg.Wait()

	// The reads ran outside the handled lock; what is taken, and the
	// cursors, are decided under it, once for the round (handled.go). Not
	// had in time: nothing is taken and nothing moves, and the next round
	// reads the same rows.
	release, ok := lockHandled(ctx, env)
	if !ok {
		return nil, false, nil, ""
	}

	var seats []localSeat
	if env.Session == "" {
		seats = localSeats(env)
	}

	// Claim first, then keep the copy, then move the cursors.
	taken := make([]bool, len(subs))
	var all []pendingPost
	for i := range subs {
		var err error
		parts[i], err = selectPending(env, subs[i], parts[i], seats)
		if err != nil {
			if errs[i] == nil {
				errs[i] = err
			}

			continue
		}

		taken[i] = true
		all = append(all, parts[i]...)
	}

	if len(all) > 0 && env.Session != "" {
		path, err := writeHeld(heldDir(env), heldTurnPrefix, ".jsonl", heldBody(env, deliveryLines(env, all), ""))
		if err != nil {
			// No copy, so no cursor moves: the posts are shown, and come
			// again until this session's directory can be written.
			for i, s := range subs {
				if taken[i] && errs[i] == nil {
					errs[i] = cursorSaveError(s.Name, err)
				}

				taken[i] = false
			}
		}

		held = path
	}

	for i := range subs {
		if !taken[i] {
			continue
		}

		if err := savePending(env, subs[i], ends[i], drops[i]); err != nil && errs[i] == nil {
			errs[i] = err
		}
	}
	release()

	for i, s := range subs {
		if errs[i] != nil {
			failed[s.Name] = errs[i]
		}
		items = append(items, parts[i]...)
	}

	sort.SliceStable(items, func(i, j int) bool { return items[i].mine && !items[j].mine })
	return items, true, failed, held
}

// pendingParallel is how many followed conversations one delivery may read
// at once. Four is enough that a session following a handful overlaps the
// round trips, and small enough that a session following dozens does not
// open dozens of member connections together.
const pendingParallel = 4

// readSubPending reads one conversation past its cursor, and answers the
// rows this reader should see, the cursor that would pass them, and the
// rows it read and drops (a digest's chatter; handled.go). It saves
// nothing: takePending does, under the handled lock.
func readSubPending(ctx, markCtx context.Context, env Env, st store.Store, s Subscription, me string) ([]pendingPost, int64, []int64, error) {
	if cur, ok := ownCursor(env, s.Name); ok {
		s.Cursor = cur
	}

	var items []pendingPost
	var drops []int64
	var scanErr error
	pos := s.Cursor
	hasWork := false
	for e, err := range conversation.Attach(st, s.ID).Scan(ctx, store.Position(s.Cursor), 0) {
		if err != nil {
			if errors.Is(err, event.ErrBadRow) {
				pos++
				fmt.Fprintf(os.Stderr, "parley: skipped a row that will not decode in %s at %d: %v\n", s.Name, pos, err)
				continue
			}

			scanErr = err
			break
		}

		pos++
		mine := addressesAny(e, me, s.Participant, env.Session)
		if s.Mode == "digest" && !digestKeeps(e, mine) && !foldDecides(e) {
			drops = append(drops, pos)
			continue
		}

		if fromMe(env, me, e) {
			continue
		}

		items = append(items, pendingPost{sub: s, e: e, pos: pos, mine: mine})
		hasWork = hasWork || needsFold(e)
	}

	var fold *workLog
	if hasWork && markCtx.Err() == nil {
		if l, err := readWork(markCtx, env, st, s.ID); err == nil {
			fold = l
		}
	}

	items, drops = keepReplies(items, drops, fold, s, env.Session)
	for i := range items {
		items[i].judge(fold)
	}

	return items, pos, drops, scanErr
}

// selectPending decides, under the handled lock, what of one
// conversation's read this reader takes (handled.go): not what its cursor
// has passed since the read, not what the other side here claimed, and for
// the terminal not a post addressed to a session here. It claims what it
// takes, and a terminal writes down what it left; on an error it takes
// nothing. savePending then moves the cursor, once the copy is kept.
func selectPending(env Env, s Subscription, items []pendingPost, seats []localSeat) ([]pendingPost, error) {
	cur := s.Cursor
	if c, ok := ownCursor(env, s.Name); ok {
		cur = c
	}

	claimed := othersClaimed(env, s)
	var out []pendingPost
	var left []leftPost
	for _, it := range items {
		if it.pos <= cur {
			continue
		}

		if held, by := claimed.holds(it.pos); held {
			if by != "" {
				left = append(left, leftPost{Pos: it.pos, Sid: by})
			}

			continue
		}

		if env.Session == "" {
			if to, leave := terminalLeaves(env, s, it.e, it.pos, seats); leave {
				left = append(left, leftPost{Pos: it.pos, Sid: to})
				continue
			}
		}

		out = append(out, it)
	}

	if err := claimHandled(env, out); err != nil {
		logLine(env, "claim", err.Error())
		return nil, err
	}

	if err := recordLeft(env, s, left, nil); err != nil {
		unclaimHandled(env, out)
		logLine(env, "claim", err.Error())
		return nil, err
	}

	return out, nil
}

// savePending moves the reader's cursor on s to end, under the handled
// lock, after what it took is claimed and kept.
func savePending(env Env, s Subscription, end int64, drops []int64) error {
	cur := s.Cursor
	if c, ok := ownCursor(env, s.Name); ok {
		cur = c
	}

	if end <= cur {
		return nil
	}

	var err error
	if env.Session == "" {
		err = advanceMachine(env, s.Name, end)
	} else {
		s.Cursor = end
		err = saveHandled(env, s, cur, drops)
	}

	if err != nil {
		err = cursorSaveError(s.Name, err)
		logLine(env, "cursor", err.Error())
	}

	return err
}

// unaddressedReply is a reply that names nobody. It is meant for the
// author of the post it answers, as a reply in any chat is. Claims and
// closes are bookkeeping on work, not a word to its author.
func unaddressedReply(e event.Event) bool {
	return e.ReplyTo != "" && len(recipients(e)) == 0 && e.Kind != event.KindPostClaim && e.Kind != event.KindPostClose
}

// foldDecides says a digest cannot drop a row before it has the fold: whose
// post an unaddressed reply answers, and whether a close gave work back.
func foldDecides(e event.Event) bool {
	return unaddressedReply(e) || (e.Kind == event.KindPostClose && len(recipients(e)) == 0)
}

// needsFold says a row needs the conversation's fold: work marks, the
// author of the post a reply answers, or whether a post that names a seat,
// and so can wake it, repeats an earlier one's event id.
func needsFold(e event.Event) bool {
	return folded(e.Kind) || unaddressedReply(e) || (e.IsPost() && len(recipients(e)) > 0)
}

// repliesToMine says e is an unaddressed reply to a post this reader wrote,
// under this session or under the handle it speaks with here.
func repliesToMine(l *workLog, e event.Event, participant, session string) bool {
	if l == nil || !unaddressedReply(e) {
		return false
	}

	a, ok := l.Authors[e.ReplyTo]
	if !ok {
		return false
	}

	return (session != "" && a.Session == session) || (participant != "" && a.Participant == participant)
}

// markReplies makes an unaddressed reply to this reader's post its own,
// and drops, for a digest, what foldDecides let through and the fold does
// not keep: replies that are someone else's, closes that gave nothing back.
func markReplies(items []pendingPost, fold *workLog, s Subscription, session string) []pendingPost {
	out := items[:0]
	for _, it := range items {
		if !it.mine && repliesToMine(fold, it.e, s.Participant, session) {
			it.mine = true
		}

		if s.Mode == "digest" && !digestKeeps(it.e, it.mine) && !fold.givenBack(it.e) {
			continue
		}

		out = append(out, it)
	}

	return out
}

// Inject collects new rows from every subscription for the agent's next
// turn, honoring mode and budget, and advances this session's cursors.
// Returns "" when there is nothing new. Rows addressed to this reader come
// first.
func Inject(ctx context.Context, env Env) string {
	text, _, _, _ := injectLines(ctx, env)
	return text
}

// InjectHold is Inject, and also says whether any of the posts is this
// session's to act on (see holdsTurn). The Stop hook holds a turn only for
// those; everything else is delivered and left to be read.
func InjectHold(ctx context.Context, env Env) (string, bool) {
	text, hold, _, _ := injectLines(ctx, env)
	return text, hold
}

// injectLines is InjectHold, and also answers the lines it rendered into
// the text; lines past the budget are already kept for the next turn.
// A caller that decides not to show them (the Stop hook, when nothing is
// this session's to act on) must keep them: the cursors have already moved
// past these rows, so dropping the lines loses the posts.
//
// The fourth answer marks the lines that came from a cut-off `parley read`:
// a caller keeping lines it does not show puts those back in a held file
// (keepUnshown), not the capped spool.
func injectLines(ctx context.Context, env Env) (string, bool, []string, map[string]bool) {
	t := injectTurn(ctx, env)
	forgetHeld(t.held) // the caller has the text
	return t.text, t.hold, t.lines, t.fromRead
}

// turn is one turn's injection, and the held copy of what it took, which
// its caller forgets once the text is written out (a hook, after its
// output): a hook killed before then leaves it for the next turn.
type turn struct {
	text     string
	hold     bool
	lines    []string
	fromRead map[string]bool
	held     string
}

func injectTurn(ctx context.Context, env Env) turn {
	t, held := injectBody(ctx, env)
	t.held = held
	return t
}

func injectBody(ctx context.Context, env Env) (turn, string) {
	subs := Subscriptions(env)
	if len(subs) == 0 {
		return turn{}, ""
	}

	st, err := StoreFromEnv(env)
	if line := SignInLine(env, err); line != "" {
		// A session that lost its sign-in would otherwise go quiet: say why.
		return turn{text: line}, ""
	}

	if err != nil {
		return turn{}, ""
	}

	items, _, failed, held := pendingRoundHeld(ctx, env, st, subs)
	// A wait that died mid-delivery left these behind; its cursors have
	// already moved past them, so this turn is where they surface.
	kept := append(drainDelivery(env), drainContext(env)...)
	// What a cut-off `parley read` held comes after them, and what an
	// earlier turn took and did not get to write out (not this turn's own).
	// Past the turn's budget a read's lines go back to a held file, not the
	// capped spool: a long read must not be cut to the spool's size, or
	// push older kept posts out of it.
	heldReads := drainHeldReads(env, held)
	fromRead := make(map[string]bool, len(heldReads))
	for _, l := range heldReads {
		fromRead[l] = true
	}

	kept = append(kept, heldReads...)
	var saveNotes []string
	for _, err := range failed {
		if errors.Is(err, errCursorSave) {
			saveNotes = append(saveNotes, "parley: "+err.Error()+".")
		}
	}
	sort.Strings(saveNotes)
	kept = append(kept, saveNotes...)
	if len(items) == 0 && len(kept) == 0 {
		return turn{}, held
	}

	hold := false
	for _, it := range items {
		hold = hold || it.hold
	}

	// One list, so kept lines and new rows share the budget: a session
	// idle for days must not hand its next turn a megabyte of backlog.
	// A post is shown once even when two routes hand it over: a killed
	// wait's delivery and the kept spool, or the spool and a fresh read.
	lines := make([]string, 0, len(kept)+len(items))
	shown := make(map[string]bool, len(kept)+len(items))
	now := judgeNow()
	auth := newMarkAuth(env)
	add := func(l string) {
		if k := lineKey(l, ""); !shown[k] {
			shown[k] = true
			lines = append(lines, l)
		}
	}

	for _, l := range kept {
		add(l)
	}

	judge := newPostJudge(env)
	for _, it := range items {
		add(renderPostLine(postLine{Form: formList, Channel: it.sub.Shown(), Work: it.work, Judge: judge, Event: it.e, Pos: it.pos, Limit: InjectMaxPostBytes}))
	}

	var b strings.Builder
	b.WriteString("parley: new posts in conversations you follow (reply with `parley post <name> --reply-to <event> --text-file <file>`; a file keeps markdown as written):\n")
	n, bytes := 0, 0
	for _, line := range lines {
		if n >= InjectMaxMessages || bytes+len(line) > InjectMaxBytes {
			rest := lines[n:]
			keepUnshown(env, rest, fromRead)
			b.WriteString("- (" + overflowNote(rest) + ")\n")
			break
		}

		// The line is judged again here, at the last moment: what is kept for
		// later (turn.lines) stays in its stored form.
		b.WriteString(auth.checkMarks(line, now) + "\n")
		n++
		bytes += len(line)
	}

	// Only the lines rendered above: the overflow is already kept, and a
	// caller that keeps these too must not keep it a second time.
	return turn{text: b.String(), hold: hold, lines: lines[:n], fromRead: fromRead}, held
}

// overflowNote names the conversations holding posts past this turn's
// budget, and the first unshown position in each, so they can be read
// before the next turn delivers them.
func overflowNote(rest []string) string {
	type group struct {
		name string
		from int64
		n    int
	}
	// One group per conversation, wherever its lines fall in the batch, from
	// the first unshown position in it: interleaved lines once listed the
	// same conversation over and over in one note.
	var groups []group
	at := map[string]int{}
	for _, line := range rest {
		name, pos := lineWhere(line)
		i, ok := at[name]
		if !ok {
			at[name] = len(groups)
			groups = append(groups, group{name, pos, 1})
			continue
		}

		groups[i].n++
		if pos > 0 && (groups[i].from == 0 || pos < groups[i].from) {
			groups[i].from = pos
		}
	}
	parts := make([]string, 0, len(groups))
	for _, g := range groups {
		parts = append(parts, fmt.Sprintf("%d more in %s from @%d", g.n, g.name, g.from))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d more", len(rest))
	}
	return strings.Join(parts, "; ")
}

var lineWhereRe = regexp.MustCompile(`^- \[([^\]]+)\].*@(\d+)`)

func lineWhere(line string) (string, int64) {
	head := line
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		head = line[:i]
	}
	m := lineWhereRe.FindStringSubmatch(head)
	if m == nil {
		return "?", 0
	}
	pos, _ := strconv.ParseInt(m[2], 10, 64)
	return m[1], pos
}

// digestKeeps says whether digest mode shows a row: a report, status or
// request, or anything the reader is meant to act on. An @everyone
// comment and a post addressed to this seat are direction. An unaddressed
// comment is chatter, whoever wrote it.
func digestKeeps(e event.Event, mine bool) bool {
	return isDigest(e) || holdsTurn(e, mine, nil)
}

func isDigest(e event.Event) bool {
	return e.Kind == event.KindPostReport || e.Kind == event.KindPostStatus || e.Kind == event.KindPostRequest || e.Kind == event.KindMetaSummary || e.Indexable
}

func indent(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}

	return strings.Join(lines, "\n")
}

func resolveShared(ctx context.Context, env Env, st store.Store, name string) (string, error) {
	if looksLikeID(name) {
		return name, nil
	}

	if id := namesGet(env, name); id != "" {
		return id, nil
	}

	metas, err := st.Find(ctx, store.Scope{"kind": "conversation", "mode": string(naming.ModeShared), "name": name}, 5)
	if err != nil {
		return "", err
	}

	for _, m := range metas {
		if strings.EqualFold(m.DisplayName, name) {
			NamesPut(env, m.DisplayName, m.ID)
			return m.ID, nil
		}
	}

	return "", missingChannel(ctx, env, name)
}

// GrantAccess gives a member read or write on a shared conversation. Needs
// a tenant-admin credential with manage (STATEFS_KEY_FILE may point at one).
func GrantAccess(ctx context.Context, env Env, name, username, access string, w io.Writer) error {
	env, err := GuardWrite(ctx, env, WriteIntent{Action: "grant", Channel: name})
	if err != nil {
		return err
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return err
	}

	a, ok := st.(*adapter.Store)
	if !ok {
		return errors.New("grant: only meaningful against the enrolled directory")
	}

	for _, acc := range strings.Split(access, ",") {
		if err := a.Client().GrantNamespace(ctx, username, id, strings.TrimSpace(acc)); err != nil {
			return err
		}
	}

	fmt.Fprintf(w, "granted %s %s on %s (%s)\n", username, access, name, id)
	return nil
}

// Grant is one member's access to a shared conversation.
type Grant struct {
	Username string `json:"username"`
	Access   string `json:"access"`
}

// ListAccess lists who holds a grant on a shared conversation. statefs keeps
// one grant per member and namespace, read or write (write implies read),
// and decides what the caller may see: every grant for an admin, grants on
// its own namespaces otherwise.
func ListAccess(ctx context.Context, env Env, name string) ([]Grant, error) {
	a, id, err := grantTarget(ctx, env, name)
	if err != nil {
		return nil, err
	}

	rows, err := a.Client().ListGrantsWhere(ctx, id, "")
	if err != nil {
		return nil, err
	}

	out := []Grant{}
	for _, g := range rows {
		if g.Namespace != id {
			continue
		}
		out = append(out, Grant{Username: g.Username, Access: g.Access})
	}

	return out, nil
}

// RevokeAccess removes every grant username holds on a shared conversation.
func RevokeAccess(ctx context.Context, env Env, name, username string) error {
	a, id, err := grantTarget(ctx, env, name)
	if err != nil {
		return err
	}

	return a.Client().RevokeNamespace(ctx, username, id)
}

func grantTarget(ctx context.Context, env Env, name string) (*adapter.Store, string, error) {
	st, err := StoreFromEnv(env)
	if err != nil {
		return nil, "", err
	}

	id, err := resolveShared(ctx, env, st, name)
	if err != nil {
		return nil, "", err
	}

	a, ok := st.(*adapter.Store)
	if !ok {
		return nil, "", errors.New("grants: only meaningful against the enrolled directory")
	}

	return a, id, nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

var _ = identityfile.DefaultPath // keep the identity import honest for authorOf's package

// participantOf is the handle this session declared for a conversation at
// join time, or "" when it joined without one.
func participantOf(env Env, id string) string {
	for _, s := range Subscriptions(env) {
		if s.ID == id {
			return s.Participant
		}
	}

	return ""
}

// recipients is every addressee on a post. An old row has only To.
func recipients(e event.Event) []string {
	var out []string
	if to := strings.TrimSpace(e.To); to != "" {
		out = append(out, to)
	}

	for _, c := range e.CC {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}

	return out
}

// addressesAny is true when any addressee names this reader, including
// @everyone.
func addressesAny(e event.Event, identity, participant, session string) bool {
	for _, to := range recipients(e) {
		if addressesMe(to, identity, participant, session) {
			return true
		}
	}

	return false
}

var mentionRe = regexp.MustCompile(`(?:^|\s)@(\*|[A-Za-z][^\s]*)`)

// SplitRecipients turns an explicit --to and the @-mentions in the text
// into the stored To and CC. An explicit to is never replaced by a mention
// in the text. @everyone is an address only outside quotes and code; inside
// them it is words. A mention starts with a letter, so @1248 is not one.
// The same name twice is one recipient.
func SplitRecipients(explicit []string, text string) (string, []string) {
	seen := map[string]struct{}{}
	var all []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		s = strings.TrimRight(s, ".,;:!?")
		if s == "" {
			return
		}

		if s == "*" || strings.EqualFold(s, "everyone") {
			s = "everyone"
		}

		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			return
		}

		seen[key] = struct{}{}
		all = append(all, s)
	}

	var pinned string
	for _, s := range explicit {
		before := len(all)
		add(s)
		if pinned == "" && len(all) > before {
			pinned = all[len(all)-1]
		}
	}

	for _, m := range mentionRe.FindAllStringSubmatch(stripQuoted(text), -1) {
		add(m[1])
	}

	if pinned == "" {
		for _, s := range all {
			if s == "everyone" {
				return "everyone", nil
			}
		}
	}

	if len(all) == 0 {
		return "", nil
	}

	return all[0], all[1:]
}

// stripQuoted blanks "...", '...', `...`, ``` fences, and markdown quote
// lines, so an @ inside them is not an address.
func stripQuoted(s string) string {
	var lines strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ">") {
			lines.WriteByte('\n')
			continue
		}

		lines.WriteString(line)
		lines.WriteByte('\n')
	}

	s = lines.String()
	return stripSpans(s)
}

func stripSpans(s string) string {
	var b strings.Builder
	i := 0
	for i < len(s) {
		if strings.HasPrefix(s[i:], "```") {
			end := strings.Index(s[i+3:], "```")
			if end < 0 {
				break
			}

			i += 3 + end + 3
			b.WriteByte(' ')
			continue
		}

		c := s[i]
		if c == '"' || c == '\'' || c == '`' {
			j := i + 1
			for j < len(s) && s[j] != c {
				if s[j] == '\\' && j+1 < len(s) {
					j += 2
					continue
				}

				j++
			}

			if j < len(s) {
				i = j + 1
				b.WriteByte(' ')
				continue
			}
		}

		b.WriteByte(c)
		i++
	}

	return b.String()
}

// speakerOf renders who spoke: the handle when the writer declared one,
// qualified by the identity and the session, since handles are
// self-declared and sessions share an identity.
func speakerOf(e event.Event) string {
	who := cleanField(e.Identity)
	if who != "" && e.SessionID != "" {
		who += "#" + shortSession(cleanField(e.SessionID))
	}

	participant := cleanField(e.Participant)
	switch {
	case participant != "" && who != "":
		return participant + " (" + who + ")"
	case participant != "":
		return participant
	case who != "":
		return who
	default:
		return "?"
	}
}

// addressesMe answers whether a post's --to names this reader: by
// identity, by the handle it speaks under, by the identity#session
// form speakerOf prints, or by a prefix of this session id.
func addressesMe(to, identity, participant, session string) bool {
	if toEveryone(to) {
		return true
	}
	to = strings.TrimSpace(to)
	if to == "" {
		return false
	}
	if to == identity || (participant != "" && to == participant) {
		return true
	}
	if session == "" {
		return false
	}
	short := shortSession(session)
	if identity != "" && short != "" && (to == identity+"#"+short || strings.HasPrefix(to, identity+"#"+short)) {
		return true
	}
	if len(to) >= 8 && (to == short || strings.HasPrefix(session, to)) {
		return true
	}
	printed := speakerOf(event.Event{Identity: identity, SessionID: session, Participant: participant})
	return printed != "?" && to == printed
}

// toEveryone is an explicit ping of every subscriber (@everyone, @*, --to everyone).
func toEveryone(to string) bool {
	return strings.EqualFold(strings.TrimSpace(to), "everyone")
}

// PostOption adjusts a post.
type PostOption func(*postOptions)

type postOptions struct {
	outcome      string
	subject      string
	goal         string
	doneWhen     string
	owner        string
	state        string
	amends       string
	objective    string
	claim        string
	evidence     string
	mark         string
	evidenceKind string
	notChecked   string
	whoSaid      string
	whoMay       string
	judge        string
	refusedWho   string
	refusedBy    string
	stage        string
	project      string
	shippedIn    string
	decide       string
	partOf       string
	labels       []string
	action       string // --action key=value,... of an ask (postaction.go)
	forHolder    string // --for: the holder a close by a channel owner or tenant admin is for (R83)
	usedApproval string // the gate's record of a used approval (gateevidence.go)
}

// WithLodestar fills objective / assessment fields (and a work post's
// optional link to an objective).
func WithLodestar(goal, doneWhen, owner, state, amends, objective, claim, evidence, mark, evidenceKind, notChecked, whoSaid, whoMay, judge string) PostOption {
	return func(o *postOptions) {
		o.goal, o.doneWhen, o.owner, o.state, o.amends = goal, doneWhen, owner, state, amends
		o.objective, o.claim, o.evidence, o.mark = objective, claim, evidence, mark
		o.evidenceKind, o.notChecked, o.whoSaid, o.whoMay, o.judge = evidenceKind, notChecked, whoSaid, whoMay, judge
	}
}

// WithRefused records an optional assessment refusal (who was refused, by whom).
func WithRefused(who, by string) PostOption {
	return func(o *postOptions) { o.refusedWho, o.refusedBy = who, by }
}

// WithSubject names what an unprompted claim works on: a repo-relative path, a
// branch, a PR url, or free text. A second claim on the same subject is told
// who holds it.
func WithSubject(subject string) PostOption {
	return func(o *postOptions) { o.subject = subject }
}

// WithStage names the board stage a request or a claim starts at, or the
// stage a move advances the work to.
func WithStage(stage, project string) PostOption {
	return func(o *postOptions) { o.stage, o.project = stage, project }
}

// checkPersonKinds refuses a post of the kinds between an agent and a person
// that could not work, before anything is written.
func checkPersonKinds(k event.Kind, session string) error {
	switch {
	case k == event.KindPostDecision:
		return errors.New("only the Slack gateway writes a decision: a person answers with a button in Slack")
	case k == event.KindPostInstruct:
		return errors.New("only the Slack gateway writes an instruction; to ask another agent for work, use --kind request")
	case k.IsAsk() && session == "":
		return errors.New("an agent session asks this, and the decision goes to that session; there is no session here")
	}

	return nil
}

// kindRefusal turns the member's refusal of a kind (statefs RFC-0035: HTTP 403
// with the code kind_not_allowed) into a sentence that says what to do. Any
// other error stays as it is. The client gives the body as text, and may cut
// it, so the code is searched and the kind is the one that was posted.
func kindRefusal(err error, k event.Kind, channel string) error {
	if err == nil || !strings.Contains(err.Error(), `"kind_not_allowed"`) {
		return err
	}

	return fmt.Errorf("%s does not allow this account to write %s; nothing was stored. An administrator can allow it in home, for the channel or for this account: %w", cleanField(channel), k, ErrKindNotAllowed)
}

// ErrKindNotAllowed is a post whose kind the channel does not allow.
var ErrKindNotAllowed = errors.New("kind not allowed")

// WithOutcome sets a close's outcome: resolved, handed_over or dropped.
// WithFor names the holder whose claim a close is for, when a channel owner
// or tenant admin closes it for them.
func WithFor(holder string) PostOption {
	return func(o *postOptions) { o.forHolder = strings.TrimSpace(holder) }
}

func WithOutcome(outcome string) PostOption {
	return func(o *postOptions) { o.outcome = outcome }
}
