package plugin

// classify.go: `parley classify`, the one-shot backfill of the namespace
// class (pkg/naming/class.go) over every namespace this identity owns, so
// an owner's sessions and channels from before the class land in the
// console's Shared and Private groups in one go.

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	adapter "github.com/quantumwake/parley/pkg/store/statefs"

	"github.com/quantumwake/parley/pkg/naming"
	"github.com/quantumwake/parley/pkg/store"
)

// ownedPage is the directory's page cap for the owner listing
// (postgres.PageCap); ownedPages bounds the walk.
const (
	ownedPage  = 1000
	ownedPages = 100
)

// Classify backfills the class on every namespace this identity owns.
// dryRun decides and counts but changes nothing.
func Classify(ctx context.Context, env Env, dryRun bool, w io.Writer) error {
	if !dryRun {
		guarded, err := GuardWrite(ctx, env, WriteIntent{Action: "classify"})
		if err != nil {
			return err
		}
		env = guarded
	}

	st, err := StoreFromEnv(env)
	if err != nil {
		return err
	}

	list, cl, err := ownedNamespaces(ctx, env, st)
	if err != nil {
		return err
	}

	if !dryRun && !mayRescope(cl) {
		fmt.Fprintln(w, "note: this identity's key lacks the own capability, so the directory would refuse every change; showing what would change instead")
		dryRun = true
	}

	r := naming.Backfill(ctx, st, list, dryRun)
	writeClassifyReport(w, r, dryRun)
	return nil
}

// mayRescope reports whether cl's key may re-scope what it owns, by the
// directory's rule: the cap own, an admin seat with cap manage, or a token
// from before capabilities (nil caps), which the seat alone decides. Zero
// claims (no directory) answer true.
func mayRescope(cl Claims) bool {
	if cl.Caps == nil {
		return true
	}

	return hasCap(cl, "own") || (cl.IsAdmin && hasCap(cl, "manage"))
}

func hasCap(cl Claims, want string) bool {
	for _, c := range cl.Caps {
		if c == want {
			return true
		}
	}

	return false
}

// listClassifyBudget bounds what classifying the owner's channels may add
// to a listing; listClassifyWidth is how many PATCHes run at once. A
// channel not reached in time is tried again on the next listing.
const (
	listClassifyBudget = 3 * time.Second
	listClassifyWidth  = 8
)

// classifyOwned gives the channels a listing found this identity owns,
// and without a class, their class: in parallel, inside a fixed budget,
// best effort. Once classed a channel never comes here again, so the cost
// is paid once.
func classifyOwned(ctx context.Context, st store.Store, me Claims, owned []store.Namespace) {
	if len(owned) == 0 || !mayRescope(me) {
		return
	}

	ctx, cancel := context.WithTimeout(ctx, listClassifyBudget)
	defer cancel()
	Parallel(len(owned), listClassifyWidth, func(i int) { naming.EnsureClass(ctx, st, owned[i]) })
}

// ownedNamespaces lists every namespace this identity owns. Against the
// directory that is its paged owner listing, so another member's
// namespace is never even considered. A file store has no owners: every
// namespace in it is this machine's.
func ownedNamespaces(ctx context.Context, env Env, st store.Store) ([]store.Namespace, Claims, error) {
	a, ok := st.(*adapter.Store)
	if !ok {
		list, err := st.Find(ctx, store.Scope{}, 0)
		return list, Claims{}, err
	}

	cl, err := claimsOf(ctx, env)
	if err != nil {
		return nil, Claims{}, fmt.Errorf("classify: cannot tell which namespaces this identity owns: %w", err)
	}

	if cl.Membership == "" {
		return nil, Claims{}, fmt.Errorf("classify: this identity's membership is unknown, so it cannot tell which namespaces it owns")
	}

	// The listing pages by offset over a set that can move between pages (a
	// session created meanwhile), so a row may come twice: keep the first.
	var out []store.Namespace
	seen := map[string]bool{}
	for page := 0; page < ownedPages; page++ {
		metas, err := a.Client().FindNamespacesByOwner(ctx, cl.Membership, "", ownedPage, page*ownedPage)
		if err != nil {
			return nil, Claims{}, err
		}

		for _, m := range metas {
			if seen[m.Namespace] {
				continue
			}

			seen[m.Namespace] = true
			out = append(out, store.Namespace{ID: m.Namespace, DisplayName: m.DisplayName, Scope: store.Scope(m.Scope), Owner: m.OwnerMembershipID, Head: store.HeadUnknown})
		}

		if len(metas) < ownedPage {
			break
		}
	}

	return out, cl, nil
}

// writeClassifyReport prints the summary: what was set (or would be), then
// what was left alone and why.
func writeClassifyReport(w io.Writer, r naming.Report, dryRun bool) {
	verb := "set class"
	if dryRun {
		verb = "would set class"
	}

	fmt.Fprintf(w, "%d namespaces owned by this identity\n", r.Scanned)
	classes := make([]string, 0, len(r.Classes))
	for c := range r.Classes {
		classes = append(classes, c)
	}

	sort.Strings(classes)
	for _, c := range classes {
		fmt.Fprintf(w, "  %-34s %5d\n", verb+" ["+c+"]", r.Classes[c])
	}

	for _, o := range []naming.Outcome{naming.HasClass, naming.NotParleys, naming.Refused, naming.Failed} {
		if r.Count(o) == 0 {
			continue
		}

		fmt.Fprintf(w, "  %-34s %5d\n", "left alone: "+string(o), r.Count(o))
	}

	if dryRun {
		fmt.Fprintln(w, "dry run: nothing was changed; run `parley classify` to apply")
		return
	}

	if r.Count(naming.Refused)+r.Count(naming.Failed) > 0 {
		fmt.Fprintln(w, "refused or failed ones are unchanged; running `parley classify` again retries them")
	}
}
