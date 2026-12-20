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
	"testing"
	"time"
)

// An invitation is redeemed with a proof that the key is ours; a token for a
// seat that exists is sent as it always was.
func TestAnInvitationCarriesAProof(t *testing.T) {
	d := NewFakeDirectory()
	defer d.Close()

	var sent map[string]any
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = nil
		_ = json.Unmarshal(b, &sent)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		d.Server.Config.Handler.ServeHTTP(w, r)
	}))
	defer front.Close()

	at := func(token string) (Result, error) {
		req, err := ParseURL(token)
		if err != nil {
			t.Fatal(err)
		}

		req.Directory = front.URL
		return Enroll(context.Background(), req, Options{Path: filepath.Join(t.TempDir(), "identity"), HTTP: front.Client()})
	}

	res, err := at(d.MintInvitation("bot", time.Minute))
	if err != nil || !strings.HasPrefix(res.Username, "bot-") || sent["proof"] == nil {
		t.Fatalf("%+v %v", res, err)
	}

	if _, named := sent["username"]; named {
		t.Error("it chose a username; the directory names an invited agent")
	}

	if _, err := VerifyWith(context.Background(), d.Server.Client(), d.URL(), res.Path, ""); err != nil {
		t.Errorf("the key does not sign in: %v", err)
	}

	if res, err = at(d.MintToken("ana", time.Minute)); err != nil || res.Username != "ana" || sent["proof"] != nil {
		t.Errorf("%+v %v, proof %v", res, err, sent["proof"])
	}

	if _, err := at(d.MintInvitation("bot", -time.Minute)); !errors.Is(err, ErrTokenRejected) {
		t.Errorf("an old invitation: %v", err)
	}
}
