// Package enroll turns an enrollment URL into a local identity: a keypair
// is generated on this machine, the public half is registered through the
// single-use token at the statefs directory's /auth/enroll, and the private
// half is written to the SDK's identity file. From then on the SDK
// exchanges signed assertions for acting tokens by itself.
//
// The URL comes from any statefs directory's admin or user console, or
// from a statefs.ai organization. A protected token (the open-source user
// console's default) also needs its passphrase, which travels in the
// request body and never in the URL.
package enroll

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Request is what an enrollment URL carries.
type Request struct {
	Directory string // directory base URL from the enrollment link
	Token     string // the enrollment token (en_...), or an invitation (in_...)
	Tenant    string // optional acting tenant for identities with several memberships
	StatefsAI string // optional statefs.ai API of the installation that issued the link
	Agent     string // optional: the agent that the link is for. Only the directory's answer is sure
	Protected bool   // ?p=1: the token has a passphrase, ask for it before the first round trip
}

// ErrBadURL is the parse refusal.
var ErrBadURL = errors.New("enroll: not an enrollment URL")

// secretRE is a token of an enrollment link: en_ or in_, and 32 random bytes
// in base64url, which is 43 characters. A part of one is hidden too.
var secretRE = regexp.MustCompile(`\b(?:en|in)_[A-Za-z0-9_-]{32,}`)

// Hide replaces each token in a text that somebody reads. A long name such as
// in_progress_reports_of_the_platform_team stays: a token has capital letters,
// and the name of a channel, an agent or a profile has none.
func Hide(s string) string {
	return secretRE.ReplaceAllStringFunc(s, func(m string) string {
		if strings.ToLower(m) == m {
			return m
		}

		return m[:3] + "..."
	})
}

// nameRE is the name of a member as a directory gives it (statefs
// cluster/pkg/api/identity.go, usernameRe).
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.@-]{0,191}$`)

// ValidAgent says that the link names no agent, or one that can be there.
func (r Request) ValidAgent() bool { return r.Agent == "" || nameRE.MatchString(r.Agent) }

// ParseURL accepts the forms an admin console or a person may hand over:
//
//	https://<directory>/enroll?token=en_...[&tenant=...]
//	https://<directory>/enroll#en_...
//	https://<directory>/enroll#en_...&statefs_ai=https://app.statefs.ai
//	https://<directory>/enroll#en_...&agent=acme.helper
//	https://<directory>/enroll?p=1#en_...   (protected: a passphrase is needed too)
//	statefs://enroll?directory=https://<directory>&token=en_...
//	en_... or in_...                (bare token; directory must come from elsewhere)
func ParseURL(s string) (Request, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "en_") || strings.HasPrefix(s, invitationPrefix) {
		return Request{Token: s}, nil
	}

	u, err := url.Parse(s)
	if err != nil {
		return Request{}, ErrBadURL // err holds the whole link, and so the token
	}

	q := u.Query()
	switch {
	case u.Scheme == "statefs" && u.Host == "enroll":
		r := Request{Directory: strings.TrimRight(q.Get("directory"), "/"), Token: q.Get("token"), Tenant: q.Get("tenant"), Protected: q.Get("p") == "1"}
		if r.Directory == "" || r.Token == "" {
			return Request{}, fmt.Errorf("%w: statefs://enroll needs directory and token", ErrBadURL)
		}

		return r, nil
	case (u.Scheme == "https" || u.Scheme == "http") && strings.HasSuffix(u.Path, "/enroll"):
		// The fragment is the token, optionally followed by key=value pairs
		// (statefs_ai, tenant); it never reaches a server log.
		token, frag := fragmentFields(u.Fragment)
		if t := q.Get("token"); t != "" {
			token = t
		}

		if token == "" {
			return Request{}, fmt.Errorf("%w: missing token", ErrBadURL)
		}

		tenant := q.Get("tenant")
		if tenant == "" {
			tenant = frag.Get("tenant")
		}

		dir := u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/enroll")
		return Request{Directory: strings.TrimRight(dir, "/"), Token: token, Tenant: tenant,
			StatefsAI: strings.TrimRight(firstNonEmpty(q.Get("statefs_ai"), frag.Get("statefs_ai")), "/"),
			Agent:     firstNonEmpty(q.Get("agent"), frag.Get("agent")),
			Protected: q.Get("p") == "1"}, nil
	}

	return Request{}, ErrBadURL
}

// fragmentFields splits "en_...&k=v&k=v" into the token (the first part
// without '=', or token=) and the rest.
func fragmentFields(fragment string) (string, url.Values) {
	fields := url.Values{}
	token := ""
	for _, part := range strings.Split(fragment, "&") {
		k, v, kv := strings.Cut(part, "=")
		switch {
		case !kv && token == "":
			token = part
		case kv && k == "token":
			token, _ = url.QueryUnescape(v)
		case kv:
			v, _ = url.QueryUnescape(v)
			fields.Set(k, v)
		}
	}

	return token, fields
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}

	return ""
}

// String renders the canonical https form (token included; treat as secret).
func (r Request) String() string {
	v := url.Values{"token": {r.Token}}
	if r.Tenant != "" {
		v.Set("tenant", r.Tenant)
	}

	return r.Directory + "/enroll?" + v.Encode()
}
