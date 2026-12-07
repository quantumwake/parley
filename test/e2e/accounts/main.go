// Command accounts is parley's end-to-end check against a statefs kind
// demo with accounts (RFC-0031): device sign-in, organizations,
// invitations, and that an installation made by an OLDER parley keeps
// working when the new binary replaces it.
//
// In plain words: it signs up throwaway people at the demo's mock
// identity provider, drives `parley login` (the device code, approved the
// way a person would on the provider's /device page), creates one test
// organization (or reuses it), invites a second person who joins with
// `parley org join`, and has both post, read and wait in one channel.
// Then the upgrade checks: an older parley (built from -old, by default
// origin/main) enrolls a key through an enrollment URL (the PKI path),
// both in the legacy layout and in a named profile, and signs in a third
// person with OIDC; the new binary then runs against those same files
// with no migration and no prompt, and must post, read and wait.
//
//	go run ./test/e2e/accounts -secrets <demo>/.statefs/<name>/secrets.env -state <file outside the repo>
//
// What it touches: the demo at -directory and -issuer only (both must be
// *.statefs.localhost, dialled at 127.0.0.1); one organization (-org,
// default pl-check); users named pl-…; agent seats pl-agent-…. Every
// parley runs with env -i, a throwaway HOME and an explicit binary path:
// the real ~/.parley, ~/.statefs and ~/.statefs-ai are never read. The
// demo's operator token (CLUSTER_TOKEN, read from -secrets and never
// printed) mints the enrollment URLs, as the kind harness does.
//
// The transcript it prints is redacted: JWTs, invitation and enrollment
// codes, device user codes. Test passwords live in -state (0600) only.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const demoDomain = "statefs.localhost"

var (
	userCodeRe = regexp.MustCompile(`^\s+([B-DF-HJ-NP-TV-XZ]{4}-[B-DF-HJ-NP-TV-XZ]{4})\s*$`)
	actingRe   = regexp.MustCompile(`acting as (\S+) in tenant (\S+)`)
	linkRe     = regexp.MustCompile(`link: (\S+)`)
	codeRe     = regexp.MustCompile(`code: (pi_\S+)`)
)

// redactions keep secrets out of the transcript.
var redactions = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), "<jwt>"},
	{regexp.MustCompile(`\b(pi|et|inv|enr|sfe)_[A-Za-z0-9_-]{6,}`), "${1}_<redacted>"},
	{regexp.MustCompile(`#[A-Za-z0-9_.~%=-]{12,}`), "#<redacted>"},
	{regexp.MustCompile(`([?&](token|code|t)=)[^&\s]+`), "${1}<redacted>"},
	{regexp.MustCompile(`\b[B-DF-HJ-NP-TV-XZ]{4}-[B-DF-HJ-NP-TV-XZ]{4}\b`), "XXXX-XXXX"},
}

func redact(s string) string {
	for _, r := range redactions {
		s = r.re.ReplaceAllString(s, r.with)
	}

	return s
}

func main() { os.Exit(run()) }

type world struct {
	repo, root, directory, issuer, org string
	clusterToken                       string
	newBin, oldBin                     string
	http                               *http.Client
	state                              *state
	statePath                          string
	runID                              string
	failed                             int
	verbose                            bool
}

func run() int {
	repo := flag.String("repo", ".", "the parley checkout to build the new binary from")
	oldRef := flag.String("old", "origin/main", "the git ref the OLD binary is built from")
	directory := flag.String("directory", "http://directory."+demoDomain+":8497", "the demo's directory")
	issuer := flag.String("issuer", "http://idp."+demoDomain+":8497", "the demo's mock identity provider")
	org := flag.String("org", "pl-check", "the one test organization (created on the first run, reused after)")
	secrets := flag.String("secrets", "", "the demo's secrets.env (CLUSTER_TOKEN mints the PKI enrollments; never printed)")
	statePath := flag.String("state", "", "a 0600 JSON file kept between runs: the organization owner's test credentials")
	newBin := flag.String("new-bin", "", "use this already-built new parley instead of building -repo")
	oldBin := flag.String("old-bin", "", "use this already-built old parley instead of building -old")
	keep := flag.Bool("keep", false, "keep the throwaway root")
	verbose := flag.Bool("v", false, "print every command's full (redacted) output")
	flag.Parse()

	if *secrets == "" || *statePath == "" {
		fmt.Fprintln(os.Stderr, "-secrets and -state are required")
		return 2
	}

	for _, u := range []string{*directory, *issuer} {
		if err := demoURL(u); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}

	w := &world{repo: *repo, directory: strings.TrimRight(*directory, "/"), issuer: strings.TrimRight(*issuer, "/"), org: *org,
		statePath: *statePath, verbose: *verbose, runID: randHex(3)}
	w.http = demoClient(*directory)
	tok, err := readClusterToken(*secrets)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	w.clusterToken = tok
	if w.state, err = loadState(*statePath); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	root, err := os.MkdirTemp("", "parley-accounts-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	w.root = root
	defer func() {
		if *keep || w.failed > 0 {
			fmt.Println("kept", root)
			return
		}
		os.RemoveAll(root)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	w.newBin, w.oldBin = *newBin, *oldBin
	if err := w.build(ctx, *oldRef); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		return 1
	}

	w.scenarios(ctx)
	if w.failed > 0 {
		fmt.Printf("FAIL  %d step(s) failed\n", w.failed)
		return 1
	}

	fmt.Println("PASS")
	return 0
}

// demoURL refuses anything but an http *.statefs.localhost address.
func demoURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || !strings.HasSuffix(u.Hostname(), "."+demoDomain) {
		return fmt.Errorf("%s: only http://<name>.%s addresses (the local demo) are allowed", raw, demoDomain)
	}

	return nil
}

// demoClient dials every *.statefs.localhost name at 127.0.0.1 on the
// URL's port, and nothing else.
func demoClient(raw string) *http.Client {
	u, _ := url.Parse(raw)
	port := u.Port()
	if port == "" {
		port = "80"
	}

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{Proxy: nil, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil || !strings.HasSuffix(host, "."+demoDomain) {
				return nil, fmt.Errorf("demo client refuses %s", addr)
			}
			return dialer.DialContext(ctx, network, "127.0.0.1:"+port)
		}},
	}
}

func readClusterToken(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "CLUSTER_TOKEN="); ok {
			return strings.TrimSpace(v), nil
		}
	}

	return "", errors.New("secrets.env has no CLUSTER_TOKEN")
}

// ── state: the owner's credentials, kept between runs ──────────────────

type person struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email"`
}

type state struct {
	Owner *person `json:"owner,omitempty"`
}

func loadState(path string) (*state, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &state{}, nil
	}

	if err != nil {
		return nil, err
	}

	var s state
	return &s, json.Unmarshal(b, &s)
}

func (w *world) saveState() error {
	b, err := json.MarshalIndent(w.state, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(w.statePath, b, 0o600)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newPerson(role, run string) person {
	name := "pl-" + role + "-" + run
	return person{Username: name, Password: "pw-" + randHex(12), Email: name + "@localdev.test"}
}

// ── building the two binaries ───────────────────────────────────────────

func (w *world) build(ctx context.Context, oldRef string) error {
	if w.newBin != "" && w.oldBin != "" {
		fmt.Printf("using new parley %s and old parley %s\n", w.newBin, w.oldBin)
		return nil
	}

	w.newBin = filepath.Join(w.root, "new", "parley")
	if err := goBuild(ctx, w.repo, w.newBin); err != nil {
		return fmt.Errorf("new: %w", err)
	}

	src := filepath.Join(w.root, "old-src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		return err
	}

	archive := exec.CommandContext(ctx, "sh", "-c", `git -C "$1" archive "$2" | tar -x -C "$3"`, "sh", w.repo, oldRef, src)
	if out, err := archive.CombinedOutput(); err != nil {
		return fmt.Errorf("git archive %s: %v: %s", oldRef, err, out)
	}

	rev, _ := exec.CommandContext(ctx, "git", "-C", w.repo, "rev-parse", "--short", oldRef).Output()
	w.oldBin = filepath.Join(w.root, "old", "parley")
	if err := goBuild(ctx, src, w.oldBin); err != nil {
		return fmt.Errorf("old (%s): %w", oldRef, err)
	}

	fmt.Printf("built new parley from %s and old parley from %s (%s)\n", w.repo, oldRef, strings.TrimSpace(string(rev)))
	return nil
}

func goBuild(ctx context.Context, dir, out string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, "./cmd/parley")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=vendor")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, b)
	}

	return nil
}

// ── actors ──────────────────────────────────────────────────────────────

// actor is one parley installation: a HOME, a profile (or legacy), and
// the binary it currently runs.
type actor struct {
	w       *world
	name    string
	home    string
	profile string // "" = the legacy layout
	bin     string
	user    string // the directory's username, once known
}

func (w *world) actor(name, profile, bin string) *actor {
	home := filepath.Join(w.root, "home-"+name)
	_ = os.MkdirAll(home, 0o700)
	return &actor{w: w, name: name, home: home, profile: profile, bin: bin}
}

func (a *actor) environ() []string {
	env := []string{"HOME=" + a.home, "PATH=/usr/bin:/bin", "TERM=dumb", "TMPDIR=" + filepath.Join(a.home, "tmp")}
	_ = os.MkdirAll(filepath.Join(a.home, "tmp"), 0o700)
	if a.profile != "" {
		// A named profile has statefs.ai off unless it names it.
		return append(env, "PARLEY_HOME="+filepath.Join(a.home, ".parley"), "PARLEY_PROFILE="+a.profile)
	}

	// Legacy: presence and statefs.ai go to a closed loopback port, never out.
	return append(env, "STATEFS_AI_APP=http://127.0.0.1:9")
}

type result struct {
	args     []string
	out, err string
	code     int
	errFirst bool // stderr came first (login's prompt before its answer)
}

func (r result) ok() bool     { return r.code == 0 }
func (r result) both() string { return r.out + r.err }
func (r result) failed() error {
	return fmt.Errorf("parley %s: exit %d: %s", strings.Join(r.args, " "), r.code, firstLines(r.both(), 4))
}
func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return redact(strings.Join(lines, " | "))
}

func (a *actor) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Env = a.environ()
	cmd.Dir = a.home
	return cmd
}

func (a *actor) run(ctx context.Context, limit time.Duration, args ...string) result {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	cmd := a.command(ctx, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := result{args: args, out: out.String(), err: errb.String()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		r.code, r.err = -1, r.err+err.Error()
	}

	a.log(r)
	return r
}

// log prints the command and its output, redacted.
func (a *actor) log(r result) {
	which := "new"
	if a.bin == a.w.oldBin {
		which = "old"
	}

	fmt.Printf("    %s[%s]$ parley %s\n", a.name, which, redact(strings.Join(r.args, " ")))
	text := r.both()
	if r.errFirst {
		text = r.err + "\n" + r.out
	}

	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if !a.w.verbose && len(lines) > 20 {
		lines = append(lines[:20], fmt.Sprintf("… (%d more lines)", len(lines)-20))
	}

	for _, l := range lines {
		if l != "" {
			fmt.Println("      " + redact(l))
		}
	}

	if r.code != 0 {
		fmt.Printf("      (exit %d)\n", r.code)
	}
}

// deviceLogin runs `parley login` (more args allowed) and approves its
// code as p on the provider's /device page, with p's password.
func (a *actor) deviceLogin(ctx context.Context, p person, args ...string) result {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	full := append([]string{"login"}, args...)
	cmd := a.command(ctx, full...)
	var out bytes.Buffer
	cmd.Stdout = &out
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return result{args: full, code: -1, err: err.Error()}
	}

	if err := cmd.Start(); err != nil {
		return result{args: full, code: -1, err: err.Error()}
	}

	codes := make(chan string, 1)
	var errLines []string
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			errLines = append(errLines, sc.Text())
			if m := userCodeRe.FindStringSubmatch(sc.Text()); m != nil {
				select {
				case codes <- m[1]:
				default:
				}
			}
		}
	}()

	var approveErr error
	select {
	case code := <-codes:
		approveErr = a.w.approveDevice(ctx, code, p)
	case <-drained:
		approveErr = errors.New("parley login printed no user code")
	case <-ctx.Done():
		approveErr = errors.New("parley login printed no user code in time")
	}

	if approveErr != nil {
		_ = cmd.Process.Kill()
	}

	<-drained
	waitErr := cmd.Wait()
	r := result{args: full, out: out.String(), err: strings.Join(errLines, "\n"), errFirst: true}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		r.code = ee.ExitCode()
	}

	if approveErr != nil {
		r.code, r.err = -1, r.err+"\n"+approveErr.Error()
	}

	a.log(r)
	if m := actingRe.FindStringSubmatch(r.out); m != nil {
		a.user = m[1]
	}

	return r
}

// ── the mock provider ───────────────────────────────────────────────────

func (w *world) post(ctx context.Context, rawURL string, form url.Values, bearer string, jsonBody any) (int, http.Header, []byte, error) {
	var rd io.Reader
	ctype := "application/x-www-form-urlencoded"
	switch {
	case jsonBody != nil:
		b, _ := json.Marshal(jsonBody)
		rd, ctype = bytes.NewReader(b), "application/json"
	case form != nil:
		rd = strings.NewReader(form.Encode())
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, rd)
	if err != nil {
		return 0, nil, nil, err
	}

	req.Header.Set("Content-Type", ctype)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}

	res, err := w.http.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, res.Header, body, nil
}

// signUp registers p on the provider's /signup page (the console's
// client, code + PKCE) and answers p's id_token.
func (w *world) signUp(ctx context.Context, p person) (string, error) {
	verifier := base64.RawURLEncoding.EncodeToString([]byte(randHex(32)))
	sum := sha256.Sum256([]byte(verifier))
	home := strings.Replace(w.issuer, "://idp.", "://home.", 1)
	redirect := home + "/sso/callback"
	form := url.Values{"response_type": {"code"}, "client_id": {"statefs"}, "redirect_uri": {redirect}, "scope": {"openid"},
		"state": {randHex(8)}, "nonce": {randHex(8)}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"username":       {p.Username}, "password": {p.Password}, "email": {p.Email}}
	status, hdr, _, err := w.post(ctx, w.issuer+"/signup", form, "", nil)
	if err != nil {
		return "", err
	}

	loc := hdr.Get("Location")
	if status != http.StatusFound || !strings.HasPrefix(loc, redirect+"?") {
		return "", fmt.Errorf("sign-up of %s answered HTTP %d", p.Username, status)
	}

	u, _ := url.Parse(loc)
	status, _, body, err := w.post(ctx, w.issuer+"/token", url.Values{"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")},
		"redirect_uri": {redirect}, "client_id": {"statefs"}, "code_verifier": {verifier}}, "", nil)
	if err != nil {
		return "", err
	}

	var out struct {
		IDToken string `json:"id_token"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &out) != nil || out.IDToken == "" {
		return "", fmt.Errorf("redeeming %s's sign-up code answered HTTP %d", p.Username, status)
	}

	return out.IDToken, nil
}

// approveDevice is the person on /device: the code, their username and
// password, approved.
func (w *world) approveDevice(ctx context.Context, code string, p person) error {
	form := url.Values{"user_code": {code}, "username": {p.Username}, "password": {p.Password}, "action": {"approve"}}
	status, _, body, err := w.post(ctx, w.issuer+"/device", form, "", nil)
	if err != nil {
		return err
	}

	if status != http.StatusOK || !bytes.Contains(body, []byte("Approved")) {
		return fmt.Errorf("the provider's /device answered HTTP %d without approving", status)
	}

	fmt.Printf("    (approved the device code on %s/device as %s)\n", w.issuer, p.Username)
	return nil
}

// ── the directory, as the account routes and the operator ──────────────

func (w *world) accountCall(ctx context.Context, path, idToken string, body any) (int, []byte, error) {
	status, _, b, err := w.post(ctx, w.directory+path, nil, idToken, orEmpty(body))
	return status, b, err
}

func orEmpty(v any) any {
	if v == nil {
		return map[string]any{}
	}

	return v
}

// operator calls the tenant plane of tenant with the demo's cluster token.
func (w *world) operator(ctx context.Context, path, tenant string, body, out any) (int, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.directory+path+"?tenant="+url.QueryEscape(tenant), bytes.NewReader(b))
	if err != nil {
		return 0, err
	}

	req.Header.Set("X-Cluster-Token", w.clusterToken)
	req.Header.Set("Content-Type", "application/json")
	res, err := w.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode >= 300 {
		return res.StatusCode, fmt.Errorf("%s: HTTP %d %s", path, res.StatusCode, firstLines(string(raw), 1))
	}

	if out != nil {
		return res.StatusCode, json.Unmarshal(raw, out)
	}

	return res.StatusCode, nil
}

// enrollment makes username an agent seat in tenant and mints its
// single-use enrollment URL (a secret; never printed unredacted).
func (w *world) enrollment(ctx context.Context, tenant, username string) (string, error) {
	// In a self-service tenant the directory names the seat
	// <tenant>.<username>; the answer's username is the final one.
	var member struct {
		Username string `json:"username"`
	}
	if _, err := w.operator(ctx, "/api/v1/tenant/members", tenant, map[string]any{"username": username, "kind": "agent"}, &member); err != nil {
		return "", err
	}

	var e struct {
		URL string `json:"enroll_url"`
	}
	if _, err := w.operator(ctx, "/api/v1/tenant/enroll-tokens", tenant, map[string]any{"username": member.Username}, &e); err != nil {
		return "", err
	}

	if e.URL == "" {
		return "", errors.New("the directory minted no enroll_url")
	}

	return e.URL, nil
}

// ── reporting ───────────────────────────────────────────────────────────

func (w *world) step(name string, err error) bool {
	if err != nil {
		w.failed++
		fmt.Printf("FAIL  %s: %s\n\n", name, redact(err.Error()))
		return false
	}

	fmt.Printf("PASS  %s\n\n", name)
	return true
}

func expect(r result, wants ...string) error {
	if !r.ok() {
		return r.failed()
	}

	for _, want := range wants {
		if !strings.Contains(r.both(), want) {
			return fmt.Errorf("parley %s printed %q, want %q", strings.Join(r.args, " "), firstLines(r.both(), 6), want)
		}
	}

	return nil
}
