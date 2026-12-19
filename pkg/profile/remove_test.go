package profile

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRemovePutsTheProfileAside(t *testing.T) {
	t.Setenv("PARLEY_HOME", t.TempDir())
	for _, n := range []string{"a", "b"} {
		if err := Create(File{Name: n, Directory: "https://directory.example.com"}); err != nil {
			t.Fatal(err)
		}
	}

	key := filepath.Join(filepath.Dir(PathsFor("b").Config), "key")
	if err := os.WriteFile(key, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UseDefault("a"); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]string{"a": "default", Legacy: "before profiles", "none": "no such profile", "../a": "name"} {
		if _, err := Remove(name, time.Now()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("remove %q: %v, want %q", name, err, want)
		}
	}

	to, err := Remove("b", time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if got, err := os.ReadFile(filepath.Join(to, "key")); err != nil || string(got) != "secret" {
		t.Errorf("the files are not kept: %q %v", got, err)
	}

	if got := List(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("profiles after: %v", got)
	}

	// The name is free again, and a second removal does not meet the first.
	if err := Create(File{Name: "b", Directory: "https://directory.example.com"}); err != nil {
		t.Fatal(err)
	}

	if again, err := Remove("b", time.Now()); err != nil || again == to {
		t.Errorf("second removal: %q %v", again, err)
	}
}
