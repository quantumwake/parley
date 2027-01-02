package statefs

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sfs "github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/ticket"

	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/store"
)

// directory is a statefs of one namespace "ns" with two member groups, in
// process. The directory signs a ticket for the group that owns the
// namespace. A member checks it with the code of statefs, and refuses a
// ticket for the other group, and a namespace that left, with a 421.
type directory struct {
	srv     *httptest.Server
	key     ed25519.PrivateKey
	checks  *ticket.Verifier
	members map[string]*httptest.Server

	mu    sync.Mutex
	owner string           // the group that holds the namespace now
	rows  []map[string]any // the rows, which move with the namespace
	metas []map[string]any // what the directory lists
	asked []string         // "<group> <verb>" of each member request

	frozen bool // a move runs: the group that has the rows refuses writes
	tails  int  // how many live tails are open

	// afterPage runs once, after a member answered a page with rows.
	afterPage func()
	// refuse, when set, answers a request instead of the routes below.
	refuse func(w http.ResponseWriter, r *http.Request) bool
}

func newDirectory(t *testing.T) (*directory, *Store) {
	t.Helper()
	newAnonymous(t) // clears this machine's sign-in from the environment
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	d := &directory{key: key, checks: ticket.NewVerifier(pub, ticket.DefaultSkew), owner: "a", members: map[string]*httptest.Server{}}
	for _, g := range []string{"a", "b"} {
		d.members[g] = httptest.NewServer(d.member(g))
		t.Cleanup(d.members[g].Close)
	}

	d.srv = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.srv.Close)
	return d, New(Config{Directory: d.srv.URL, Credentials: sfs.Credentials{APIKey: "key"}, ScanPage: 2})
}

func (d *directory) set(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

func (d *directory) move(to string) { d.set(func() { d.owner = to }) }

func (d *directory) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asked...)
}

func answer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (d *directory) serve(w http.ResponseWriter, r *http.Request) {
	if d.refuse != nil && d.refuse(w, r) {
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	switch p := r.URL.Path; {
	case p == "/auth/token":
		answer(w, 200, map[string]any{"token": "acting", "expires_in": 600})
	case p == "/auth/ticket":
		exp := time.Now().Add(time.Hour).Unix()
		raw, err := ticket.Mint(d.key, ticket.Payload{Sub: "bot", Namespace: "ns", Verbs: []string{r.URL.Query().Get("verbs")}, Exp: exp, Group: d.owner})
		if err != nil {
			panic(err)
		}

		answer(w, 200, map[string]any{"ticket": raw, "exp": exp})
	case p == "/api/v1/cluster/route/ns":
		url := d.members[d.owner].URL
		answer(w, 200, map[string]any{"namespace": "ns", "node_id": d.owner, "base_url": url, "primary": map[string]any{"base_url": url}})
	case p == "/api/v1/cluster/namespaces" && r.Method == http.MethodPost:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, m := range d.metas {
			if strings.EqualFold(fmt.Sprint(m["display_name"]), fmt.Sprint(in["display_name"])) {
				answer(w, 409, map[string]any{"error": "the name is taken"})
				return
			}
		}

		made := map[string]any{"namespace": "made", "display_name": in["display_name"], "scope": in["scope"]}
		d.metas = append(d.metas, made)
		answer(w, 200, made)
	case p == "/api/v1/cluster/namespaces":
		answer(w, 200, map[string]any{"namespaces": d.metas})
	case p == "/api/v1/cluster/namespaces/ns" && r.Method == http.MethodPatch:
		answer(w, 200, map[string]any{"namespace": "ns"})
	default:
		answer(w, 404, map[string]any{"error": "no such namespace"})
	}
}

// member serves the rows while its group owns the namespace, and refuses a
// ticket that names the other group.
func (d *directory) member(group string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.asked = append(d.asked, group+" "+r.Method)
		body, _ := io.ReadAll(r.Body)
		verb := ticket.VerbRead
		if r.Method == http.MethodPost {
			verb = ticket.VerbWrite
		}

		seat, err := d.checks.VerifyRequest(r, "ns", verb, body, time.Now())
		if err != nil {
			answer(w, 401, map[string]any{"error": err.Error()})
			return
		}

		if seat.Group != group || d.owner != group {
			answer(w, http.StatusMisdirectedRequest, map[string]any{"error": "another group owns the namespace", "code": "wrong_group"})
			return
		}

		if strings.HasSuffix(r.URL.Path, "/events") {
			d.tail(w, r, group)
			return
		}

		if r.Method == http.MethodPost && d.frozen {
			answer(w, http.StatusLocked, map[string]any{"error": "namespace is cordoned (writes frozen)"})
			return
		}

		if r.Method == http.MethodPost {
			var in []map[string]any
			_ = json.NewDecoder(bytes.NewReader(body)).Decode(&in)
			start := len(d.rows)
			d.rows = append(d.rows, in...)
			answer(w, 200, map[string]any{"namespace": "ns", "row_start": start, "row_end": len(d.rows) - 1, "row_count": len(in)})
			return
		}

		from, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		end := min(from+limit, len(d.rows))
		page := d.rows[min(from, end):end]
		answer(w, 200, map[string]any{"records": page, "total_rows": len(d.rows)})
		if then := d.afterPage; then != nil && len(page) > 0 {
			d.afterPage = nil
			d.mu.Unlock()
			then()
			d.mu.Lock()
		}
	}
}

// tail sends the rows as they come, and ends with "moved" when the group no
// longer has the namespace. The caller holds d.mu.
func (d *directory) tail(w http.ResponseWriter, r *http.Request, group string) {
	at, _ := strconv.Atoi(r.URL.Query().Get("from"))
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	d.tails++
	defer func() { d.tails-- }()
	for r.Context().Err() == nil {
		if d.owner != group {
			fmt.Fprint(w, "event: moved\ndata: {\"reason\":\"wrong_group\"}\n\n")
			return
		}

		if at < len(d.rows) {
			raw, _ := json.Marshal(map[string]any{"offset": at, "records": d.rows[at:]})
			at = len(d.rows)
			fmt.Fprintf(w, "id: %d\nevent: rows\ndata: %s\n\n", at, raw)
		}

		_ = http.NewResponseController(w).Flush()
		d.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		d.mu.Lock()
	}
}

func prompt(text string) event.Event {
	return event.Event{ID: event.NewID(), Kind: event.KindUserMessage, Source: "claude-code", TSMs: 1, Identity: "bot", Content: []byte(`{"text":"` + text + `"}`)}
}

func write(t *testing.T, st *Store, texts ...string) store.Position {
	t.Helper()
	var es []event.Event
	for _, x := range texts {
		es = append(es, prompt(x))
	}

	at, err := st.Append(context.Background(), "ns", es, true)
	if err != nil {
		t.Fatalf("append %v: %v", texts, err)
	}

	return at
}

func texts(t *testing.T, st *Store) []string {
	t.Helper()
	var out []string
	for e, err := range st.Scan(context.Background(), "ns", 0, 0) {
		if err != nil {
			t.Fatalf("scan after %v: %v", out, err)
		}

		var c struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(e.Content, &c); err != nil {
			t.Fatal(err)
		}

		out = append(out, c.Text)
	}

	return out
}

// A namespace that an operator moves to another group stays readable and
// writable for a session that holds the old address and the old ticket.
func TestANamespaceThatMovedIsFollowed(t *testing.T) {
	t.Run("append", func(t *testing.T) {
		d, st := newDirectory(t)
		write(t, st, "one")
		d.move("b")
		if at := write(t, st, "two"); at != 1 {
			t.Fatalf("the second row is at %d, want 1", at)
		}

		if got := texts(t, st); strings.Join(got, " ") != "one two" {
			t.Fatalf("rows %v: one append must be stored one time", got)
		}
	})

	t.Run("head", func(t *testing.T) {
		d, st := newDirectory(t)
		write(t, st, "one", "two")
		if _, err := st.Head(context.Background(), "ns"); err != nil {
			t.Fatal(err)
		}

		d.move("b")
		if n, err := st.Head(context.Background(), "ns"); err != nil || n != 2 {
			t.Fatalf("head %d, %v; want 2 from the new group", n, err)
		}
	})

	t.Run("between the pages of a scan", func(t *testing.T) {
		d, st := newDirectory(t)
		write(t, st, "one", "two", "three", "four", "five")
		d.afterPage = func() { d.move("b") }
		if got := texts(t, st); strings.Join(got, " ") != "one two three four five" {
			t.Fatalf("rows %v: each row one time, in order", got)
		}

		if log := strings.Join(d.seen(), ","); !strings.HasSuffix(log, "b GET,b GET") {
			t.Fatalf("requests %s: the pages after the move go to the new group", log)
		}
	})
}

// While a move runs, the old group answers reads and refuses writes. The
// refusal is an error, so a writer keeps its rows, and the same write is
// stored one time in the new group after the move.
func TestAWriteDuringAMoveIsRefusedAndNotLost(t *testing.T) {
	d, st := newDirectory(t)
	write(t, st, "one")
	d.set(func() { d.frozen = true })
	_, err := st.Append(context.Background(), "ns", []event.Event{prompt("two")}, true)
	if !errors.Is(err, store.ErrRefused) || !strings.Contains(err.Error(), "HTTP 423") {
		t.Fatalf("append during the move: %v, want a refusal", err)
	}

	if got := texts(t, st); strings.Join(got, " ") != "one" {
		t.Fatalf("rows during the move: %v", got)
	}

	d.set(func() { d.frozen, d.owner = false, "b" })
	write(t, st, "two")
	if got := texts(t, st); strings.Join(got, " ") != "one two" {
		t.Fatalf("rows after the move: %v", got)
	}
}

// A session that waits on the live tail hears a post that comes after the
// move, and does not need a restart.
func TestTheLiveTailFollowsAMove(t *testing.T) {
	d, st := newDirectory(t)
	write(t, st, "one")
	ctx, cancel := context.WithCancel(context.Background())
	bell, err := st.Ring(ctx, "ns", 1)
	if err != nil {
		t.Fatal(err)
	}

	defer stopped(t, bell)
	defer cancel()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		open := 0
		d.set(func() { open = d.tails })
		if open == 1 {
			break
		}

		if time.Now().After(end) {
			t.Fatal("no live tail opened")
		}
	}

	d.move("b")
	write(t, st, "two")
	select {
	case _, ok := <-bell:
		if !ok {
			t.Fatal("the live tail ended")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no bell for the post after the move; requests: %v", d.seen())
	}
}

// A directory that still names the group that refuses ends the request with
// the refusal: parley must not turn in a circle.
func TestAMoveThatIsNotFinishedIsAnErrorAndNotALoop(t *testing.T) {
	d, st := newDirectory(t)
	write(t, st, "one")
	d.move("nobody")
	d.members["nobody"] = d.members["a"]
	before := len(d.seen())
	_, err := st.Append(context.Background(), "ns", []event.Event{prompt("two")}, true)
	if err == nil || !strings.Contains(err.Error(), "HTTP 421") {
		t.Fatalf("append: %v, want the refusal of the member", err)
	}

	if n := len(d.seen()) - before; n > 2 {
		t.Fatalf("%d requests to the member, want at most 2", n)
	}
}

// The directory's 404 for one namespace is that namespace's error. It must
// not stop the signing of requests to the others.
func TestANotFoundTicketIsAboutOneNamespace(t *testing.T) {
	d, st := newDirectory(t)
	d.refuse = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/auth/ticket" && r.URL.Query().Get("ns") == "gone" {
			answer(w, 404, map[string]any{"error": "no such namespace"})
			return true
		}

		if r.URL.Path == "/api/v1/cluster/route/gone" {
			answer(w, 200, map[string]any{"namespace": "gone", "base_url": d.members["a"].URL})
			return true
		}

		return false
	}
	if _, err := st.Head(context.Background(), "gone"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("head of a namespace that is gone: %v, want ErrNotFound", err)
	}

	write(t, st, "one") // the member refuses a request with no ticket
}

// Each answer of the directory keeps its meaning through the client's error
// texts, which mapErr reads.
func TestARefusalKeepsItsMeaning(t *testing.T) {
	for status, want := range map[int]error{
		401: store.ErrUnauthenticated, 403: store.ErrRefused, 404: store.ErrNotFound,
		413: store.ErrTooLarge, 423: store.ErrRefused, 507: store.ErrTooLarge,
	} {
		d, st := newDirectory(t)
		d.refuse = func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, "/auth/") {
				return false
			}

			answer(w, status, map[string]any{"error": "no"})
			return true
		}
		ctx := context.Background()
		_, headErr := st.Head(ctx, "ns")
		_, findErr := st.Find(ctx, nil, 10)
		_, openErr := st.Open(ctx, "x", nil)
		for name, err := range map[string]error{"head": headErr, "find": findErr, "open": openErr, "describe": st.Describe(ctx, "ns", store.Scope{"a": "b"})} {
			if !errors.Is(err, want) {
				t.Errorf("HTTP %d, %s: %v, want %v", status, name, err, want)
			}
		}
	}
}

func TestOpenMakesANamespaceOrFindsTheOneWithTheName(t *testing.T) {
	d, st := newDirectory(t)
	ctx := context.Background()
	first, err := st.Open(ctx, "Standup", store.Scope{"kind": "conversation"})
	if err != nil || first.ID != "made" {
		t.Fatalf("open: %+v, %v", first, err)
	}

	again, err := st.Open(ctx, "standup", nil)
	if err != nil || again.ID != first.ID || again.DisplayName != "Standup" {
		t.Fatalf("open of a name that exists: %+v, %v; want the same namespace", again, err)
	}

	if none, err := st.FindByName(ctx, "other", nil); none != nil || err != nil {
		t.Fatalf("a name that nobody has: %+v, %v", none, err)
	}

	// The name is taken by a namespace that this identity cannot see.
	d.refuse = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/cluster/namespaces" {
			answer(w, 200, map[string]any{"namespaces": []any{}})
			return true
		}

		return false
	}
	if _, err := st.Open(ctx, "standup", nil); !errors.Is(err, store.ErrRefused) || !strings.Contains(err.Error(), "not visible") {
		t.Fatalf("open of a hidden name: %v", err)
	}
}

func TestFindAnswersTheNewestPinFirst(t *testing.T) {
	d, st := newDirectory(t)
	d.metas = []map[string]any{
		{"namespace": "old", "display_name": "old", "pinned_at": "2026-01-01T00:00:00Z"},
		{"namespace": "new", "display_name": "new", "pinned_at": "2026-02-01T00:00:00Z"},
	}
	got, err := st.Find(context.Background(), store.Scope{"kind": "conversation"}, 10)
	if err != nil || len(got) != 2 || got[0].ID != "new" || got[0].Head != store.HeadUnknown {
		t.Fatalf("find: %+v, %v", got, err)
	}
}

// A scan that the reader stops asks for no further page.
func TestAScanThatStopsAsksForNothingMore(t *testing.T) {
	d, st := newDirectory(t)
	write(t, st, "one", "two", "three", "four", "five")
	before := len(d.seen())
	for range st.Scan(context.Background(), "ns", 0, 0) {
		break
	}

	if n := len(d.seen()) - before; n != 2 { // the head, and one page
		t.Fatalf("%d requests, want 2", n)
	}
}
