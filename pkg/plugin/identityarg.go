package plugin

import (
	"os"
	"path/filepath"
	"strings"
)

// IdentityArg resolves the value of an --identity flag. A path is used as
// given. A bare name (no path separator, no such file) means the extra
// identity enrolled under ~/.statefs/identities/<name>/identity, so
// `--identity swarm-agent-test-1` works without spelling out the path. In
// a named profile a bare name is always the profile's own identity, never
// a file of that name in the working directory.
func IdentityArg(v string) string {
	return identityArgIn(CurrentProfile(), v)
}

func identityArgIn(p Profile, v string) string {
	if v == "" || strings.ContainsAny(v, `/\`) || strings.HasPrefix(v, "~") {
		return v
	}

	if _, err := os.Stat(v); err == nil && !p.Named() {
		return v
	}

	root, _ := identityRoots(p)
	return filepath.Join(root, v, "identity")
}
