package plugin

// orgpin.go is the organization of one session: `parley org use <slug>
// --session`. The profile and every other session keep theirs. The statefs
// client keys its route and ticket cache by the tenant of the credential, so
// two sessions in two organizations share no ticket.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// PinnedBySessionOrg is what chose the organization when a session pin did.
const PinnedBySessionOrg = "session pin of the organization"

// slugRE is the form of an organization that a pin can hold.
var slugRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func sessionOrgPath(env Env, session string) string {
	return filepath.Join(sessionsDir(env), session, "org")
}

// oneSessionID says that session is one part of a path: no folder above it
// or beside it.
func oneSessionID(session string) bool {
	return session != "" && session != "." && session != ".." && !strings.ContainsAny(session, `/\`)
}

// sessionOrg is the organization that session chose for itself, or "".
func sessionOrg(env Env, session string) string {
	if !oneSessionID(session) || !UsesOIDC(env) || !env.Profile.Named() {
		return ""
	}

	b, err := os.ReadFile(sessionOrgPath(env, session))
	if slug := strings.TrimSpace(string(b)); err == nil && slugRE.MatchString(slug) {
		return slug
	}

	return ""
}

// SessionOrgAllowed says why session cannot choose its own organization, or nil.
func SessionOrgAllowed(env Env, slug string) error {
	if !UsesOIDC(env) || !env.Profile.Named() {
		return fmt.Errorf("profile %s signs in with an enrolled key; its tenant comes from its enrollment", env.Profile.Label())
	}

	if !slugRE.MatchString(slug) {
		return fmt.Errorf("%q is not the name of an organization", slug)
	}

	if v := ProfileEnv(env.Profile, "STATEFS_TENANT"); v != "" && v != slug {
		return fmt.Errorf("STATEFS_TENANT=%s is set and this profile allows it to override; unset it to choose organization %s", v, slug)
	}

	return nil
}

// PinSessionOrg makes session act in slug until it ends. The organization of
// the profile itself takes the pin away.
func PinSessionOrg(env Env, session, slug string) error {
	if session == "" {
		return errors.New("no session id here")
	}

	if !oneSessionID(session) {
		return fmt.Errorf("%q is not a session id", session)
	}

	if err := SessionOrgAllowed(env, slug); err != nil {
		return err
	}

	path := sessionOrgPath(env, session)
	if slug == env.Profile.File.Tenant {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}

		return nil
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}

	markSeatID(env, session)
	return writeFileAtomic(path, []byte(slug+"\n"))
}

// SessionOrgIgnored names the pin file of this session's organization when
// its text is not the name of an organization, so that parley does not use
// it. "" when there is no such file.
func SessionOrgIgnored(base Env) string {
	session := actingSession(base)
	if !oneSessionID(session) || !UsesOIDC(base) || !base.Profile.Named() {
		return ""
	}

	path := sessionOrgPath(base, session)
	b, err := os.ReadFile(path)
	if err != nil || slugRE.MatchString(strings.TrimSpace(string(b))) {
		return ""
	}

	return path
}

// WithSessionOrg is env in the organization that session chose, and the pin
// that chose it ("" when none did).
func (e Env) WithSessionOrg(session string) (Env, string) {
	if slug := sessionOrg(e, session); slug != "" && ProfileEnv(e.Profile, "STATEFS_TENANT") == "" {
		e.Tenant = slug
		return e, PinnedBySessionOrg
	}

	return e, ""
}
