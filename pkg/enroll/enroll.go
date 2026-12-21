package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	sfs "github.com/quantumwake/statefs/client"
	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/netfence"
)

// Options tune one enrollment.
type Options struct {
	Label string       // per-machine label on the registered key (default: hostname)
	Caps  []string     // capability subset for this key (default: everything the enrollment token grants)
	Path  string       // identity file path (default: identityfile.DefaultPath())
	Reset bool         // overwrite an existing identity file
	HTTP  *http.Client // nil = 30 s default, through the network fence
	Now   func() time.Time

	// Passphrase is the second secret of a protected token (the open-source
	// user console protects them by default). It travels in the request
	// body only. Prompt, when set, is asked for one when the link says the
	// token is protected (?p=1) or the directory answers that it needs one;
	// it is asked at most once.
	Passphrase string
	Prompt     func() (string, error)
}

// Result is what a successful enrollment produced.
type Result struct {
	Username  string
	PublicKey string
	Path      string
	Directory string
}

// invitationPrefix marks a token that makes a new seat, where an en_ token
// adds a key to a seat that exists (statefs cluster/pkg/api/invitations.go).
const invitationPrefix = "in_"

// Errors callers branch on.
var (
	ErrAlreadyEnrolled = errors.New("enroll: identity file exists (pass Reset to replace it)")
	ErrTokenRejected   = errors.New("enroll: token invalid, expired, or already used")
	// ErrPassphraseRequired: the token is protected and no passphrase was
	// given. The token is not burnt; retry with one.
	ErrPassphraseRequired = errors.New("enroll: this enrollment token needs its passphrase")
	// ErrPassphraseInvalid: the passphrase was wrong. The directory allows
	// a few tries before it destroys the token.
	ErrPassphraseInvalid = errors.New("enroll: wrong passphrase for this enrollment token")
)

// Enroll performs the whole flow: keygen locally, register the public key
// with the token, write the identity file. Nothing private leaves the
// machine. The token is consumed on success and on some failures (the
// directory burns it before registering), so a retry needs a new token.
func Enroll(ctx context.Context, req Request, o Options) (Result, error) {
	if req.Directory == "" || req.Token == "" {
		return Result{}, fmt.Errorf("%w: directory and token are required", ErrBadURL)
	}

	if o.Path == "" {
		o.Path = identityfile.DefaultPath()
	}

	if _, err := os.Stat(o.Path); err == nil && !o.Reset {
		return Result{}, ErrAlreadyEnrolled
	}

	if o.Label == "" {
		h, _ := os.Hostname()
		o.Label = "parley@" + h
	}

	if o.HTTP == nil {
		o.HTTP = netfence.Client(30 * time.Second)
	}

	// Username is learned from the directory's answer; generate with a
	// placeholder and fill it in after.
	f, err := identityfile.Generate("pending")
	if err != nil {
		return Result{}, err
	}

	phrase, asked := o.Passphrase, false
	if phrase == "" && req.Protected && o.Prompt != nil {
		if phrase, err = o.Prompt(); err != nil {
			return Result{}, err
		}
		asked = true
	}

	username, err := redeem(ctx, req, o, f, phrase)
	// A link without the ?p=1 hint (a bare token, an older console) is
	// learned to be protected from the refusal, which leaves the token
	// unburnt: ask once and go again.
	if errors.Is(err, ErrPassphraseRequired) && phrase == "" && !asked && o.Prompt != nil {
		if phrase, err = o.Prompt(); err != nil {
			return Result{}, err
		}
		username, err = redeem(ctx, req, o, f, phrase)
	}

	if err != nil {
		return Result{}, err
	}

	// The file records the installation it enrolled with, as sfsctl's does:
	// a profile refuses an identity from another directory, and switching
	// to this identity later knows where it belongs.
	f.Username, f.Directory = username, req.Directory
	if err := identityfile.Write(o.Path, f); err != nil {
		return Result{}, err
	}

	return Result{Username: f.Username, PublicKey: f.PublicKey, Path: o.Path, Directory: req.Directory}, nil
}

// redeem is one POST /auth/enroll. The passphrase rides in the body and is
// left out entirely when there is none, so an unprotected enrollment sends
// exactly what it always did.
func redeem(ctx context.Context, req Request, o Options, f identityfile.File, phrase string) (string, error) {
	fields := map[string]any{
		"token": req.Token, "public_key": f.PublicKey, "alg": f.Alg, "label": o.Label, "caps": o.Caps,
	}
	if phrase != "" {
		fields["passphrase"] = phrase
	}

	// An invitation makes a new seat, and may be used more than once, so the
	// directory wants to see that this key is ours: a signature over the
	// token and the key.
	if strings.HasPrefix(req.Token, invitationPrefix) {
		proof, err := f.InvitationProof(req.Token)
		if err != nil {
			return "", err
		}

		fields["proof"] = proof
	}

	body, _ := json.Marshal(fields)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.Directory+"/auth/enroll", bytes.NewReader(body))
	if err != nil {
		return "", err
	}

	hreq.Header.Set("Content-Type", "application/json")
	// The token and the passphrase are for this directory only, and only its
	// own answer counts.
	client := *o.HTTP
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(hreq)
	if err != nil {
		return "", err
	}

	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if to, err := resp.Location(); err == nil && resp.StatusCode/100 == 3 {
		return "", fmt.Errorf("enroll: %s points to %s, and an enrollment does not go to another address. Ask for a link with the right address", req.Directory, to.Host)
	}

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return "", refusal(msg)
	default:
		return "", fmt.Errorf("enroll: %s answered HTTP %d: %s", req.Directory, resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var out struct {
		Authenticator struct {
			Username string `json:"username"`
		} `json:"authenticator"`
	}
	if err := json.Unmarshal(msg, &out); err != nil || out.Authenticator.Username == "" {
		return "", fmt.Errorf("enroll: unexpected answer: %s", strings.TrimSpace(string(msg)))
	}

	return out.Authenticator.Username, nil
}

// refusal reads a 401 from /auth/enroll. The directory names the two
// passphrase cases with a machine-readable code (statefs
// cluster/pkg/api/invitations.go); anything else is the token itself.
func refusal(msg []byte) error {
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(msg, &e)
	switch e.Code {
	case "passphrase_required":
		return ErrPassphraseRequired
	case "passphrase_invalid":
		return ErrPassphraseInvalid
	}

	return fmt.Errorf("%w: %s", ErrTokenRejected, strings.TrimSpace(string(msg)))
}

// Status is what Verify learned about the local identity.
type Status struct {
	Username  string
	Path      string
	Directory string
	Tenant    string
}

// Verify proves the local identity works: it exchanges a signed assertion
// for an acting token through the SDK and discards the token.
func Verify(ctx context.Context, directory, path, tenant string) (Status, error) {
	return VerifyWith(ctx, nil, directory, path, tenant)
}

// VerifyWith is Verify on hc (nil = 30 s, on the process network policy).
// A caller acting for one profile passes that profile's fenced client.
func VerifyWith(ctx context.Context, hc *http.Client, directory, path, tenant string) (Status, error) {
	if hc == nil {
		hc = netfence.Client(30 * time.Second)
	}

	if path == "" {
		path = identityfile.DefaultPath()
	}

	f, err := identityfile.Read(path)
	if err != nil {
		return Status{}, err
	}

	c := sfs.New(directory, "", hc)
	c.Credentials = sfs.Credentials{Identity: &f, Tenant: tenant}
	if _, err := c.ActingToken(ctx); err != nil {
		return Status{}, err
	}

	return Status{Username: f.Username, Path: path, Directory: directory, Tenant: tenant}, nil
}
