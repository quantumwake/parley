// providers.go fills an oidc profile from its directory: GET
// <directory>/auth/providers lists the sign-in providers the directory
// trusts and advertises (issuer, public client_id, scope), so
//
//	parley profile create statefs-io --auth oidc
//	parley --profile statefs-io login
//
// is enough. --directory defaults to the hosted statefs.io directory;
// --issuer and --client-id still override, and the directory decides at
// the exchange either way (an issuer or client it does not trust is
// refused there). Nothing fetched here is a secret, and fetching adds no
// trust: it only saves typing.
//
// The fetch goes through the profile's own network fence. A directory
// older than the route answers 404, and the error says to pass --issuer
// and --client-id.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/plugin"
)

// defaultDirectory is the directory an oidc profile talks to when
// --directory is not given: the hosted statefs.io. A variable only so the
// tests can point it somewhere unreachable (TestMain): no test may reach
// production.
var defaultDirectory = "https://directory.statefs.io"

// directoryProvider is one entry of GET /auth/providers.
type directoryProvider struct {
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
	Label    string `json:"label"`
	Scope    string `json:"scope"`
}

// providersTimeout bounds the whole fetch.
const providersTimeout = 10 * time.Second

// fetchProviders reads <directory>/auth/providers through policy.
func fetchProviders(ctx context.Context, policy netfence.Policy, directory string) ([]directoryProvider, error) {
	ctx, cancel := context.WithTimeout(ctx, providersTimeout)
	defer cancel()

	u := strings.TrimRight(directory, "/") + "/auth/providers"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("sign-in providers: %w", err)
	}
	req.Header.Set("User-Agent", plugin.UserAgent())

	res, err := netfence.ClientFor(policy, 0).Do(req)
	if err != nil {
		return nil, fmt.Errorf("sign-in providers: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s does not list sign-in providers (an older statefs): pass --issuer and --client-id", directory)
	}

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sign-in providers: %s answered %s", u, res.Status)
	}

	var body struct {
		Providers []directoryProvider `json:"providers"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&body); err != nil {
		return nil, fmt.Errorf("sign-in providers: %s: %w", u, err)
	}

	return body.Providers, nil
}

// pickProvider chooses the provider: the one named by issuer when given,
// else the only one listed. Several and none named is a question for the
// person, answered with the list.
func pickProvider(list []directoryProvider, issuer, directory string) (directoryProvider, error) {
	if len(list) == 0 {
		return directoryProvider{}, fmt.Errorf("%s lists no sign-in provider: pass --issuer and --client-id", directory)
	}

	if issuer != "" {
		for _, p := range list {
			if sameIssuer(p.Issuer, issuer) {
				return p, nil
			}
		}

		return directoryProvider{}, fmt.Errorf("%s does not list issuer %s (it lists %s): pass --client-id as well to use it anyway",
			directory, issuer, issuersOf(list))
	}

	if len(list) > 1 {
		return directoryProvider{}, fmt.Errorf("%s lists several sign-in providers (%s): choose one with --issuer", directory, issuersOf(list))
	}

	return list[0], nil
}

// sameIssuer ignores a trailing slash, as discovery does.
func sameIssuer(a, b string) bool { return strings.TrimRight(a, "/") == strings.TrimRight(b, "/") }

func issuersOf(list []directoryProvider) string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, p.Issuer)
	}

	return strings.Join(out, ", ")
}

// providerScopes turns the provider's space-separated scope into the
// profile's list: openid dropped (parley always sends it).
func providerScopes(scope string) string {
	out := []string{}
	for _, s := range strings.Fields(scope) {
		if s != "openid" {
			out = append(out, s)
		}
	}

	return strings.Join(out, ",")
}

// oidcDefaults is what profile create's oidc flags resolve to.
type oidcDefaults struct {
	issuer, clientID, scopes, flow string
}

// fillFromDirectory completes the oidc flags from the directory's list.
// Only what the person left unset is filled: an explicit --scopes or
// --flow stays. A provider advertised by a directory is a shared client
// whose loopback redirect is rarely registered, so its flow defaults to
// device (a code typed in any browser), which needs no redirect at all.
func fillFromDirectory(ctx context.Context, policy netfence.Policy, directory string, in oidcDefaults, scopesSet bool) (oidcDefaults, error) {
	if in.issuer != "" && in.clientID != "" {
		return in, nil
	}

	list, err := fetchProviders(ctx, policy, directory)
	if err != nil {
		return in, err
	}

	p, err := pickProvider(list, in.issuer, directory)
	if err != nil {
		return in, err
	}

	if p.Issuer == "" || p.ClientID == "" {
		return in, errors.New("sign-in providers: the directory listed a provider with no issuer or client_id")
	}

	out := in
	out.issuer = p.Issuer
	if out.clientID == "" {
		out.clientID = p.ClientID
	}
	if !scopesSet {
		out.scopes = providerScopes(p.Scope)
	}

	if out.flow == "" {
		out.flow = string(oidcauth.FlowDevice)
	}

	return out, nil
}
