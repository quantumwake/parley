package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/quantumwake/statefs/pkg/identityfile"
)

// A directory that only redirects gets no proof of who asks, and the person
// reads what to do. The command runs as a process, as main prints the text.
func TestADirectoryThatRedirectsSaysWhatToDo(t *testing.T) {
	if os.Getenv("PARLEY_TEST_OLD_ADDRESS") != "" {
		os.Args = []string{"parley", "list"}
		main()
		return
	}

	followed := false
	next := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer next.Close()
	old := httptest.NewServer(http.RedirectHandler(next.URL, http.StatusPermanentRedirect))
	defer old.Close()

	home := t.TempDir()
	key, err := identityfile.Generate("bot")
	if err == nil {
		err = identityfile.Write(filepath.Join(home, "key"), key)
	}

	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestADirectoryThatRedirectsSaysWhatToDo$")
	cmd.Dir = home
	cmd.Env = []string{"PARLEY_TEST_OLD_ADDRESS=1", "HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH"),
		"PARLEY_HOME=" + home, "STATEFS_AI_DATA=" + home, "STATEFS_AI_CONFIG=" + home + "/config.json",
		"STATEFS_DIRECTORY=" + old.URL, "STATEFS_KEY_FILE=" + filepath.Join(home, "key")}
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("the command did not fail:\n%s", out)
	}

	if !strings.Contains(string(out), oldAddressHint) {
		t.Fatalf("the output does not say what to do:\n%s", out)
	}

	if followed {
		t.Fatal("the request went to the address of the redirect")
	}
}
