package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	sfs "github.com/quantumwake/statefs/client"
)

// CleanupConformance deletes every namespace the store conformance suite
// left in the tenant (display name prefix "conformance/" or scope
// purpose:conformance). Deleting needs a credential with the manage
// capability; with less it lists what it would delete and reports each
// refusal. dryRun lists only.
//
// It acts as env's identity, checked against env's profile, and never takes
// credentials from the SDK's own environment ladder (STATEFS_API_KEY,
// STATEFS_ID_TOKEN_COMMAND): a command that deletes namespaces must act as
// exactly the identity status shows.
func CleanupConformance(ctx context.Context, env Env, directory string, dryRun bool, w io.Writer) error {
	if err := IdentityFits(env); err != nil {
		return err
	}

	if !HasCredential(env) {
		return errors.New("cleanup-conformance: no identity configured")
	}

	if err := RequireSignIn(env); err != nil {
		return err
	}

	if env.Profile.Named() && !SameDirectory(directory, env.Directory) {
		return fmt.Errorf("%w: cleanup-conformance --directory %s is not profile %s's directory %s", ErrIdentityElsewhere, directory, env.Profile.Name, orNone(env.Directory))
	}

	c := sfs.New(directory, "", env.HTTPClient(30*time.Second))
	c.Credentials = Credentials(env)
	seen := map[string]sfs.NamespaceMeta{}
	for _, filter := range []map[string]any{{"purpose": "conformance"}, {}} {
		metas, err := c.FindNamespaces(ctx, filter, 1000)
		if err != nil {
			return err
		}

		for _, m := range metas {
			if strings.HasPrefix(m.DisplayName, "conformance/") || m.Scope["purpose"] == "conformance" {
				seen[m.Namespace] = m
			}
		}
	}

	fmt.Fprintf(w, "%d conformance namespaces\n", len(seen))
	var refused int
	for id, m := range seen {
		if dryRun {
			fmt.Fprintf(w, "  %-45s %s\n", plainLine(plainLine(m.DisplayName)), id)
			continue
		}

		if _, err := c.DeleteNamespace(ctx, id); err != nil {
			refused++
			fmt.Fprintf(w, "  %-45s refused: %v\n", plainLine(plainLine(m.DisplayName)), plainLine(err.Error()))
			continue
		}

		fmt.Fprintf(w, "  %-45s deleted\n", plainLine(m.DisplayName))
	}

	if refused > 0 {
		return fmt.Errorf("%d namespaces not deleted (a credential with the manage capability is required)", refused)
	}

	return nil
}
