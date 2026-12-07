package naming

// class.go: the display groups a namespace is filed under.
//
// A class is a label parley writes into a namespace's scope under "class":
// a list of strings. Groups are not exclusive: a session record is in
// "private" and in "session". The statefs console shows Shared, Private,
// Data (no class at all) and All, then every other class, and opens on
// Shared. A class is a DISPLAY group, never an access rule: grants alone
// decide who reads a namespace.
//
//	kind          mode    class               what it is
//	conversation  shared  [shared]            a channel people and agents talk in
//	conversation  agent   [private, session]  one agent session's record
//	agent         -       [private, agent]    one agent's own record
//	persona       -       [persona]           a role many agents run
//
// Namespaces made before the class existed carry kind and mode only.
// EnsureClass adds the class when parley next opens one (once per
// namespace per process, best effort); Backfill does it for a list
// (`parley classify`). Both keep the same rules:
//   - only a namespace with parley's kind label: anything else is not
//     parley's to label;
//   - never one that already has a class key, whatever it holds;
//   - the directory decides who may re-scope (the owner with cap own, an
//     admin with manage); a refusal is an outcome, never an error.

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/quantumwake/parley/pkg/store"
)

// ClassKey is the scope key that holds a namespace's classes.
const ClassKey = "class"

// The classes parley writes. "shared" and "private" are the two the
// console knows by name; the rest show as their own groups.
const (
	ClassShared  = "shared"
	ClassPrivate = "private"
	ClassSession = "session"
	ClassAgent   = "agent"
	ClassPersona = "persona"
)

// SharedClass is a channel's class: the console's default view, the
// namespaces people come to find.
func SharedClass() []string { return []string{ClassShared} }

// SessionClass is an agent session record's class: one writer's log,
// kept out of the default view.
func SessionClass() []string { return []string{ClassPrivate, ClassSession} }

// AgentClass is an agent namespace's class: like its sessions it is one
// agent's own record, so it is private; "agent" tells it from them.
func AgentClass() []string { return []string{ClassPrivate, ClassAgent} }

// PersonaClass is a persona namespace's class: a role definition many
// agents run, neither a channel nor one actor's record.
func PersonaClass() []string { return []string{ClassPersona} }

// ClassFor answers the class parley gives a namespace labelled scope, and
// false when the labels are not a shape parley makes.
func ClassFor(scope store.Scope) ([]string, bool) {
	kind, _ := scope["kind"].(string)
	switch Kind(kind) {
	case KindConversation:
		return conversationClass(scope)
	case KindAgent:
		return AgentClass(), true
	case KindPersona:
		return PersonaClass(), true
	}

	return nil, false
}

// conversationClass maps a conversation by its mode. A conversation with
// no mode is an agent log only when it names its session (a channel never
// does); a mode parley does not know is someone else's convention.
func conversationClass(scope store.Scope) ([]string, bool) {
	mode, _ := scope["mode"].(string)
	switch Mode(mode) {
	case ModeShared:
		return SharedClass(), true
	case ModeAgent:
		return SessionClass(), true
	}

	if mode != "" {
		return nil, false
	}

	if _, ok := scope["session"]; !ok {
		return nil, false
	}

	return SessionClass(), true
}

// Outcome is what classifying one namespace did, or why it did nothing.
type Outcome string

const (
	Classified    Outcome = "classified"
	WouldClassify Outcome = "would classify"
	HasClass      Outcome = "already has a class"
	NotParleys    Outcome = "not parley's"
	Refused       Outcome = "refused"
	Failed        Outcome = "failed"
	AlreadyTried  Outcome = "already tried in this process"
)

// classifyBudget bounds the one PATCH a classification makes, so a slow
// directory never holds up the command that opened the namespace.
const classifyBudget = 5 * time.Second

// plan decides from the scope alone what ns needs: the class to add
// (WouldClassify), or why nothing.
func plan(ns store.Namespace) ([]string, Outcome) {
	cls, ok := ClassFor(ns.Scope)
	if !ok {
		return nil, NotParleys
	}

	if _, set := ns.Scope[ClassKey]; set {
		return nil, HasClass
	}

	return cls, WouldClassify
}

// apply merges the class into ns's scope through the directory's scope
// merge (the PATCH `parley describe` uses). A failure is logged at debug
// and answered as an outcome.
func apply(ctx context.Context, st store.Store, ns store.Namespace, cls []string) Outcome {
	ctx, cancel := context.WithTimeout(ctx, classifyBudget)
	defer cancel()
	err := st.Describe(ctx, ns.ID, store.Scope{ClassKey: cls})
	if err == nil {
		return Classified
	}

	slog.Debug("parley: namespace class not set", "namespace", ns.ID, "class", cls, "err", err)
	if errors.Is(err, store.ErrRefused) {
		return Refused
	}

	return Failed
}

// tried holds the namespaces EnsureClass has had an answer for in this
// process.
var tried sync.Map

// NeedsClass reports whether ns is parley's and has no class yet: the
// namespaces EnsureClass would act on.
func NeedsClass(ns store.Namespace) bool {
	_, why := plan(ns)
	return why == WouldClassify
}

// EnsureClass gives ns its class when parley made it and it has none. It
// is best effort and never fails its caller: the outcome is for tests and
// for callers that care. A namespace gets at most one answer per process:
// once it is classified or refused it is not asked again on every open.
// A failure (a timeout, a 5xx, a cancelled ctx) is not an answer, so the
// next use tries again.
func EnsureClass(ctx context.Context, st store.Store, ns store.Namespace) Outcome {
	cls, why := plan(ns)
	if why != WouldClassify {
		return why
	}

	if ctx.Err() != nil {
		return Failed
	}

	if _, seen := tried.LoadOrStore(ns.ID, true); seen {
		return AlreadyTried
	}

	out := apply(ctx, st, ns, cls)
	if out == Failed {
		tried.Delete(ns.ID)
	}

	return out
}

// ForgetClassAttempts clears what EnsureClass remembers. Tests call it:
// the fake stores reuse namespace ids from one store to the next, which a
// directory never does.
func ForgetClassAttempts() { tried.Clear() }

// Report is what Backfill did: how many namespaces had each outcome, and
// how many got (or, in a dry run, would get) each class.
type Report struct {
	Scanned  int
	Outcomes map[Outcome]int
	Classes  map[string]int // the class joined by ", " -> namespaces
}

// Count answers how many namespaces had outcome o.
func (r Report) Count(o Outcome) int { return r.Outcomes[o] }

// backfillWidth is how many PATCHes Backfill has in flight at once.
const backfillWidth = 8

// Backfill classifies every namespace in list by the EnsureClass rules,
// without the once-per-process memory: a one-shot pass. dryRun decides
// and counts but writes nothing.
func Backfill(ctx context.Context, st store.Store, list []store.Namespace, dryRun bool) Report {
	r := Report{Scanned: len(list), Outcomes: map[Outcome]int{}, Classes: map[string]int{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, backfillWidth)
	for _, ns := range list {
		wg.Add(1)
		sem <- struct{}{}
		go func(ns store.Namespace) {
			defer func() { <-sem; wg.Done() }()
			out, cls := backfillOne(ctx, st, ns, dryRun)
			mu.Lock()
			defer mu.Unlock()
			r.Outcomes[out]++
			if out == Classified || out == WouldClassify {
				r.Classes[strings.Join(cls, ", ")]++
			}
		}(ns)
	}

	wg.Wait()
	return r
}

func backfillOne(ctx context.Context, st store.Store, ns store.Namespace, dryRun bool) (Outcome, []string) {
	cls, why := plan(ns)
	if why != WouldClassify || dryRun {
		return why, cls
	}

	return apply(ctx, st, ns, cls), cls
}
