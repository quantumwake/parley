package profile

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/quantumwake/parley/pkg/oidcauth"
)

func oidcFile() File {
	return File{
		Version: Version, Name: "kind", Directory: "http://directory.statefs.localhost:8494",
		Network: Network{Scope: "loopback"},
		Auth:    Auth{Kind: AuthOIDC, Issuer: "http://idp.statefs.localhost:8494", ClientID: "parley", Scopes: []string{"offline_access"}, Flow: "device"},
	}
}

func TestOIDCProfileValidates(t *testing.T) {
	f := oidcFile()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}

	cfg, err := f.OIDC()
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Issuer != f.Auth.Issuer || cfg.ClientID != "parley" || cfg.Flow != oidcauth.FlowDevice || len(cfg.Scopes) != 1 {
		t.Fatalf("config = %+v", cfg)
	}

	if got := PathsFor("kind").IdentityPath(f); got != "" {
		t.Fatalf("an oidc profile names identity file %q", got)
	}
}

func TestOIDCProfileRefusesWhatItCannotHonour(t *testing.T) {
	bad := map[string]func(*File){
		"identity file":      func(f *File) { f.Auth.Identity = "identities/default/identity" },
		"statefs.ai":         func(f *File) { f.StatefsAI = &StatefsAI{API: "https://app.statefs.ai"} },
		"no issuer":          func(f *File) { f.Auth.Issuer = "" },
		"no client id":       func(f *File) { f.Auth.ClientID = "" },
		"http off loopback":  func(f *File) { f.Auth.Issuer = "http://idp.example.com" },
		"unknown flow":       func(f *File) { f.Auth.Flow = "implicit" },
		"bad scope":          func(f *File) { f.Auth.Scopes = []string{"two words"} },
		"oidc keys, keypair": func(f *File) { f.Auth.Kind = AuthKeypair },
	}
	for name, mutate := range bad {
		f := oidcFile()
		mutate(&f)
		if f.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A secret in profile.json is refused when read, not dropped: the typed
// Auth has no field for it, so only the raw block can see it.
func TestLoadRefusesASecretInTheAuthBlock(t *testing.T) {
	home(t)
	if err := Create(oidcFile()); err != nil {
		t.Fatal(err)
	}

	p := PathsFor("kind")
	b, err := os.ReadFile(p.Config)
	if err != nil {
		t.Fatal(err)
	}

	for _, extra := range []string{`"client_secret": "s3cret",`, `"typo_field": 1,`} {
		edited := strings.Replace(string(b), `"kind": "oidc",`, `"kind": "oidc", `+extra, 1)
		if err := os.WriteFile(p.Config, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}

		_, _, err := Load("kind")
		if err == nil {
			t.Fatalf("%s: loaded", extra)
		}

		if strings.Contains(extra, "secret") && !errors.Is(err, oidcauth.ErrClientSecret) {
			t.Fatalf("%s: %v, want ErrClientSecret", extra, err)
		}
	}

	if err := os.WriteFile(p.Config, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := Load("kind"); err != nil {
		t.Fatalf("the file as written: %v", err)
	}
}

// The statefs client runs the id-token command through /bin/sh, so an
// oidc profile is refused on Windows with a message saying so.
func TestOIDCProfileRefusedOnWindows(t *testing.T) {
	prev := goos
	goos = "windows"
	t.Cleanup(func() { goos = prev })

	err := oidcFile().Validate()
	if err == nil || !strings.Contains(err.Error(), "Windows") || !strings.Contains(err.Error(), "/bin/sh") {
		t.Fatalf("oidc on windows: %v", err)
	}
}
