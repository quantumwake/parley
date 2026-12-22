package oidcauth

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newMemoryClient is newTestClient for a sign-in in memory.
func newMemoryClient(t *testing.T, f *fakeIdP, cfg Config) (*Client, *bytes.Buffer) {
	t.Helper()
	prompt := &bytes.Buffer{}
	c, err := NewInMemory(cfg, WithHTTPClient(f.srv.Client()), WithPrompt(prompt), WithClock(f.clock), WithOpener(followBrowser(t, nil)))
	if err != nil {
		t.Fatal(err)
	}

	c.sleep = func(ctx context.Context, d time.Duration) error {
		f.advance(d)
		return ctx.Err()
	}

	return c, prompt
}

// noFileHolds fails when a file under root holds a token of f, and says how
// many files there are.
func noFileHolds(t *testing.T, f *fakeIdP, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}

		n++
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		assertNoTokens(t, f, path, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return n
}

// A sign-in in memory works as one in a profile: both flows, refresh, and
// a logout that revokes at the provider. Nothing is written anywhere.
func TestInMemoryKeepsNothingOnDisk(t *testing.T) {
	for _, flow := range []Flow{FlowPKCELoopback, FlowDevice} {
		t.Run(string(flow), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Chdir(home)

			f := newFakeIdP(t)
			c, prompt := newMemoryClient(t, f, f.config(flow))
			if !c.InMemory() {
				t.Fatal("the client is not in memory")
			}

			id, err := c.Login(testContext(t))
			if err != nil || id.Subject != f.subject {
				t.Fatalf("login: %+v, %v", id, err)
			}

			st, err := c.Status()
			if err != nil || !st.SignedIn || !st.CanRefresh {
				t.Fatalf("status = %+v, %v", st, err)
			}

			first, err := c.IDToken(testContext(t))
			if err != nil || first == "" {
				t.Fatalf("id token: %v", err)
			}

			// The id_token runs out: the refresh token in memory renews it.
			f.advance(2 * time.Hour)
			next, err := c.IDToken(testContext(t))
			if err != nil || next == first || f.refreshes.Load() != 1 {
				t.Fatalf("refresh: %v (refreshes %d)", err, f.refreshes.Load())
			}

			if n := noFileHolds(t, f, home); n != 0 {
				t.Fatalf("a sign-in in memory wrote %d files under HOME", n)
			}

			revokeErr, err := c.Logout(testContext(t))
			if err != nil || revokeErr != nil || f.revocations.Load() != 1 {
				t.Fatalf("logout: %v, %v (revocations %d)", revokeErr, err, f.revocations.Load())
			}

			if _, err := c.IDToken(testContext(t)); !errors.Is(err, ErrSignInRequired) {
				t.Fatalf("after logout: %v", err)
			}

			if n := noFileHolds(t, f, home); n != 0 {
				t.Fatalf("a sign-in in memory wrote %d files under HOME", n)
			}

			assertNoTokens(t, f, "the prompt", prompt.String())
			if bytes.Contains(prompt.Bytes(), []byte("no refresh token")) {
				t.Errorf("the prompt speaks of a refresh token:\n%s", prompt)
			}
		})
	}
}

// Without a refresh token there is nothing to revoke, and no note about it.
func TestInMemoryWithoutRefreshToken(t *testing.T) {
	f := newFakeIdP(t)
	f.issueRefresh = false
	c, prompt := newMemoryClient(t, f, f.config(FlowDevice))
	if _, err := c.Login(testContext(t)); err != nil {
		t.Fatal(err)
	}

	if revokeErr, err := c.Logout(testContext(t)); err != nil || revokeErr != nil || f.revocations.Load() != 0 {
		t.Fatalf("logout: %v, %v (revocations %d)", revokeErr, err, f.revocations.Load())
	}

	if bytes.Contains(prompt.Bytes(), []byte("refresh token")) {
		t.Errorf("the prompt speaks of a refresh token:\n%s", prompt)
	}
}
