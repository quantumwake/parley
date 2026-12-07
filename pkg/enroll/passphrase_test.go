package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

func TestParseProtectedURL(t *testing.T) {
	r, err := ParseURL("https://dir.example/enroll?p=1#en_abc")
	if err != nil || !r.Protected || r.Token != "en_abc" || r.Directory != "https://dir.example" {
		t.Fatalf("protected link: %+v %v", r, err)
	}

	r, err = ParseURL("https://dir.example/enroll#en_abc")
	if err != nil || r.Protected {
		t.Fatalf("plain link marked protected: %+v %v", r, err)
	}
}

// TestProtectedTokenWithAPrompt is the open-source console's default link:
// the ?p=1 hint asks for the passphrase before the first round trip, the
// token redeems with it, and the identity records its directory.
func TestProtectedTokenWithAPrompt(t *testing.T) {
	ctx := context.Background()
	dir := NewFakeDirectory()
	defer dir.Close()
	path := filepath.Join(t.TempDir(), "identity")

	req, err := ParseURL(dir.ProtectedEnrollURL("alice", "correct horse"))
	if err != nil {
		t.Fatal(err)
	}

	asked := 0
	res, err := Enroll(ctx, req, Options{Path: path, Prompt: func() (string, error) {
		asked++
		return "correct horse", nil
	}})
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}

	if asked != 1 {
		t.Fatalf("prompted %d times, want once", asked)
	}

	f, err := identityfile.Read(path)
	if err != nil || f.Username != "alice" || f.Directory != dir.URL() || res.Directory != dir.URL() {
		t.Fatalf("identity file %+v (%v); want alice at %s", f, err, dir.URL())
	}

	if _, err := Verify(ctx, res.Directory, res.Path, ""); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

// TestProtectedTokenWithoutAPassphrase: no prompt and no passphrase is a
// refusal that leaves the token live, so a retry with one succeeds.
func TestProtectedTokenWithoutAPassphrase(t *testing.T) {
	ctx := context.Background()
	dir := NewFakeDirectory()
	defer dir.Close()
	path := filepath.Join(t.TempDir(), "identity")
	req, _ := ParseURL(dir.ProtectedEnrollURL("bob", "s3cret"))

	if _, err := Enroll(ctx, req, Options{Path: path}); !errors.Is(err, ErrPassphraseRequired) {
		t.Fatalf("no passphrase: %v, want ErrPassphraseRequired", err)
	}

	if _, err := Enroll(ctx, req, Options{Path: path, Passphrase: "wrong"}); !errors.Is(err, ErrPassphraseInvalid) {
		t.Fatalf("wrong passphrase: %v, want ErrPassphraseInvalid", err)
	}

	if dir.Enrolled != 0 {
		t.Fatalf("a refused passphrase enrolled a key")
	}

	if _, err := Enroll(ctx, req, Options{Path: path, Passphrase: "s3cret"}); err != nil {
		t.Fatalf("retry with the passphrase: %v (the token must survive a miss)", err)
	}
}

// TestUnhintedProtectedTokenAsksOnce: a bare token (no ?p=1) is learned to
// be protected from the directory's refusal; the prompt is asked once and
// the same key is registered on the retry.
func TestUnhintedProtectedTokenAsksOnce(t *testing.T) {
	ctx := context.Background()
	dir := NewFakeDirectory()
	defer dir.Close()
	path := filepath.Join(t.TempDir(), "identity")
	req := Request{Directory: dir.URL(), Token: dir.MintProtectedToken("carol", "pw", 10*time.Minute)}

	asked := 0
	if _, err := Enroll(ctx, req, Options{Path: path, Prompt: func() (string, error) { asked++; return "pw", nil }}); err != nil {
		t.Fatalf("enroll: %v", err)
	}

	if asked != 1 || dir.Enrolled != 1 {
		t.Fatalf("asked %d, enrolled %d; want 1 and 1", asked, dir.Enrolled)
	}
}

// TestPassphraseTravelsInTheBodyOnly: the passphrase is in the POST body,
// never the URL, and an unprotected enrollment sends no passphrase field.
func TestPassphraseTravelsInTheBodyOnly(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var urls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		bodies, urls = append(bodies, m), append(urls, r.URL.String())
		mu.Unlock()
		_, _ = w.Write([]byte(`{"authenticator":{"username":"u"}}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	for i, phrase := range []string{"", "pp"} {
		path := filepath.Join(t.TempDir(), "identity")
		if _, err := Enroll(ctx, Request{Directory: srv.URL, Token: "en_x"}, Options{Path: path, Passphrase: phrase}); err != nil {
			t.Fatalf("enroll %d: %v", i, err)
		}
	}

	if _, has := bodies[0]["passphrase"]; has {
		t.Fatalf("an unprotected enrollment sent a passphrase field: %v", bodies[0])
	}

	if bodies[1]["passphrase"] != "pp" {
		t.Fatalf("protected body = %v", bodies[1])
	}

	for _, u := range urls {
		if strings.Contains(u, "pp") {
			t.Fatalf("passphrase in the URL: %s", u)
		}
	}
}
