package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// demo is one kind demo of statefs: where its state lives and how to
// reach its directory.
type demo struct {
	oss   string // the statefs checkout
	name  string
	port  string
	state string // <oss>/.statefs/<name>

	token string // the cluster token; held in memory only, never printed
	http  *http.Client
}

// directory is the URL parley is given.
func (d *demo) directory() string {
	return "http://directory." + demoDomain + ":" + d.port
}

// ensureDemo reuses the named demo when its directory answers, and runs
// the checkout's `make up` otherwise. up.sh prints the admin password, so
// its output goes to <state>/up.log (0600, beside secrets.env) and never
// to the terminal.
func ensureDemo(ctx context.Context, oss, name, port string, say func(string)) (*demo, error) {
	abs, err := filepath.Abs(oss)
	if err != nil {
		return nil, err
	}

	if _, err := os.Stat(filepath.Join(abs, "deploy", "kind", "up.sh")); err != nil {
		return nil, fmt.Errorf("%s is not a statefs checkout (no deploy/kind/up.sh); set STATEFS_SRC", abs)
	}

	d := &demo{oss: abs, name: name, port: port, state: filepath.Join(abs, ".statefs", name)}
	if b, err := os.ReadFile(filepath.Join(d.state, "port")); err == nil {
		recorded := strings.TrimSpace(string(b))
		if recorded != port {
			return nil, fmt.Errorf("demo %s was created on port %s, not %s; run `make down NAME=%s` in %s to change it", name, recorded, port, name, abs)
		}
	}

	d.http = demoClient(port)
	if d.answersWithin(ctx, 3) {
		say("reusing kind demo " + name + " at " + d.directory())
		return d, d.loadToken()
	}

	if err := waitForOtherUp(ctx, say); err != nil {
		return nil, err
	}

	say("bringing up kind demo " + name + " (make up; several minutes; log in " + filepath.Join(d.state, "up.log") + ")")
	if err := d.up(ctx); err != nil {
		return nil, err
	}

	if !d.answers(ctx) {
		return nil, fmt.Errorf("make up finished but %s does not answer", d.directory())
	}

	return d, d.loadToken()
}

// up runs `make up NAME= PORT=` in the checkout.
func (d *demo) up(ctx context.Context) error {
	if err := os.MkdirAll(d.state, 0o700); err != nil {
		return err
	}

	logPath := filepath.Join(d.state, "up.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()

	cmd := exec.CommandContext(ctx, "make", "up", "NAME="+d.name, "PORT="+d.port)
	cmd.Dir = d.oss
	// Short id_tokens, so -auth oidc can watch a wait ride through a
	// refresh (oidc-refresh) in minutes rather than an hour.
	if os.Getenv("STATEFS_DEMO_IDP_LOGIN_TTL") == "" {
		cmd.Env = append(os.Environ(), "STATEFS_DEMO_IDP_LOGIN_TTL=2m")
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("make up failed (%v); read %s, which also holds the admin password: do not paste it", err, logPath)
	}

	return nil
}

// waitForOtherUp waits while another deploy/kind/up.sh runs: the demos
// share the :dev image tags, so two builds at once race.
func waitForOtherUp(ctx context.Context, say func(string)) error {
	told := false
	for {
		out, _ := exec.CommandContext(ctx, "pgrep", "-f", "deploy/kind/up.sh").Output()
		if len(bytes.TrimSpace(out)) == 0 {
			return nil
		}

		if !told {
			say("another deploy/kind/up.sh is running (pids " + strings.Join(strings.Fields(string(out)), ",") + "); waiting for it")
			told = true
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

// answersWithin asks up to tries times, two seconds apart, so one slow
// answer from a busy kind node does not start a several-minute make up.
func (d *demo) answersWithin(ctx context.Context, tries int) bool {
	for i := 0; i < tries; i++ {
		if d.answers(ctx) {
			return true
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
	}

	return false
}

// answers is true when the directory serves /api/v1/version.
func (d *demo) answers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, d.directory()+"/api/v1/version", nil)
	res, err := d.http.Do(req)
	if err != nil {
		return false
	}

	res.Body.Close()
	return res.StatusCode == http.StatusOK
}

// loadToken reads CLUSTER_TOKEN, and nothing else, from secrets.env.
func (d *demo) loadToken() error {
	f, err := os.Open(filepath.Join(d.state, "secrets.env"))
	if err != nil {
		return fmt.Errorf("the demo's secrets.env: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "CLUSTER_TOKEN="); ok {
			d.token = strings.TrimSpace(v)
			return nil
		}
	}

	return errors.New("secrets.env has no CLUSTER_TOKEN")
}

// demoClient dials every *.statefs.localhost name at the ingress, the way
// the harness itself talks to the directory (parley goes through the trap).
func demoClient(port string) *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	ingress := "127.0.0.1:" + port
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, _, err := net.SplitHostPort(addr)
				if err != nil || (host != demoDomain && !strings.HasSuffix(host, "."+demoDomain)) {
					return nil, fmt.Errorf("demo client refuses %s", addr)
				}

				return dialer.DialContext(ctx, network, ingress)
			},
		},
	}
}

// operator calls the tenant plane of tenant as the operator (cluster
// token + ?tenant=). out may be nil.
func (d *demo) operator(ctx context.Context, method, path, tenant string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}

		rd = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, d.directory()+path+"?tenant="+tenant, rd)
	if err != nil {
		return 0, err
	}

	req.Header.Set("X-Cluster-Token", d.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := d.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if out != nil && res.StatusCode < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			return res.StatusCode, fmt.Errorf("%s %s: %w", method, path, err)
		}
	}

	if res.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		_ = json.Unmarshal(raw, &e)
		return res.StatusCode, fmt.Errorf("%s %s: HTTP %d %s %s", method, path, res.StatusCode, e.Code, e.Error)
	}

	return res.StatusCode, nil
}

// ensureSeat makes username an agent (keys only) member of tenant; an
// existing seat from an earlier run is reused.
func (d *demo) ensureSeat(ctx context.Context, tenant, username string) error {
	code, err := d.operator(ctx, http.MethodPost, "/api/v1/tenant/members", tenant,
		map[string]any{"username": username, "kind": "agent"}, nil)
	if code == http.StatusConflict {
		return nil
	}

	return err
}

// enrollment is a minted enrollment URL. URL and Passphrase are secrets.
type enrollment struct {
	URL        string `json:"enroll_url"`
	Passphrase string `json:"passphrase"`
	Protected  bool   `json:"passphrase_required"`
}

// mintEnrollment mints a single-use enrollment URL for username, with a
// generated passphrase when protected.
func (d *demo) mintEnrollment(ctx context.Context, tenant, username string, protected bool) (enrollment, error) {
	var e enrollment
	body := map[string]any{"username": username}
	if protected {
		body["generate_passphrase"] = true
	}

	_, err := d.operator(ctx, http.MethodPost, "/api/v1/tenant/enroll-tokens", tenant, body, &e)
	return e, err
}
