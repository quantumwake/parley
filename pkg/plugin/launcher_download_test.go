package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// downloadRig lays out a plugin root with the real launcher and no binary
// anywhere, plus a fake curl that serves the release from a local
// directory. No gh is on PATH. A fake go is on PATH and fails loudly if
// it runs: the rig has no go.mod, so the launcher must not build and
// must fall back to curl. (A CI runner can have go in /usr/bin.)
func downloadRig(t *testing.T, sums func(asset string, body []byte) string) (root, data, home, fakebin string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the sh launcher")
	}

	tmp := t.TempDir()
	root, data, home, fakebin = filepath.Join(tmp, "root"), filepath.Join(tmp, "data"), filepath.Join(tmp, "home"), filepath.Join(tmp, "fakebin")
	release := filepath.Join(tmp, "release")
	for _, d := range []string{filepath.Join(root, "scripts"), filepath.Join(root, "cmd", "parley"), data, home, fakebin, release} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	script, err := os.ReadFile("../../scripts/parley")
	if err != nil {
		t.Fatal(err)
	}

	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(root, "scripts", "parley"), string(script), 0o755)
	write(filepath.Join(root, "cmd", "parley", "VERSION"), "0.0.1\n", 0o644)

	out, err := exec.Command("uname", "-m").Output()
	if err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[strings.TrimSpace(string(out))]
	asset := "parley_" + runtime.GOOS + "_" + arch
	body := []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 0.0.1'; else echo \"downloaded $*\"; fi\n")
	write(filepath.Join(release, asset), string(body), 0o644)
	write(filepath.Join(release, "SHA256SUMS"), sums(asset, body), 0o644)

	write(filepath.Join(fakebin, "go"), "#!/bin/sh\necho 'go must not run without go.mod' >&2\nexit 1\n", 0o755)

	// curl -fsSL <url> -o <file>: serve the URL's last element from release.
	write(filepath.Join(fakebin, "curl"), "#!/bin/sh\nurl=\"$2\"; out=\"$4\"\ncase \"$url\" in https://github.com/quantumwake/parley/releases/download/v0.0.1/*) ;; *) exit 22 ;; esac\ncp \""+release+"/${url##*/}\" \"$out\"\n", 0o755)
	return root, data, home, fakebin
}

func runDownload(t *testing.T, root, data, home, fakebin string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", filepath.Join(root, "scripts", "parley"), "hook")
	cmd.Env = []string{"HOME=" + home, "PATH=" + fakebin + ":/usr/bin:/bin", "CLAUDE_PLUGIN_DATA=" + data}
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func goodSums(asset string, body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:]) + "  " + asset + "\n"
}

// Without go and gh, the launcher downloads the release with curl, checks
// it against SHA256SUMS, and runs it.
func TestLauncherDownloadsWithCurlWhenGhIsMissing(t *testing.T) {
	root, data, home, fakebin := downloadRig(t, goodSums)
	out, err := runDownload(t, root, data, home, fakebin)
	if err != nil || out != "downloaded hook" {
		t.Fatalf("the launcher must download with curl and run the binary: %q, %v", out, err)
	}

	if _, err := os.Stat(filepath.Join(data, "bin", "parley")); err != nil {
		t.Fatalf("the downloaded binary must be kept in the plugin data dir: %v", err)
	}
}

// A download that does not match SHA256SUMS is never installed or run.
func TestLauncherRefusesADownloadThatFailsTheChecksum(t *testing.T) {
	bad := func(asset string, _ []byte) string {
		return strings.Repeat("0", 64) + "  " + asset + "\n"
	}
	root, data, home, fakebin := downloadRig(t, bad)
	out, err := runDownload(t, root, data, home, fakebin)
	if err == nil || !strings.Contains(out, "does not match the release's SHA256SUMS") {
		t.Fatalf("a checksum mismatch must fail closed: %q, %v", out, err)
	}

	if _, err := os.Stat(filepath.Join(data, "bin", "parley")); err == nil {
		t.Fatal("a binary that failed the checksum was installed")
	}

	left, _ := filepath.Glob(filepath.Join(data, "bin", "parley.*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

// When this version can be neither built nor downloaded (its release is not
// published yet), the launcher runs the newest parley already installed,
// with one note on stderr, instead of failing every hook.
func TestLauncherFallsBackToAnInstalledOlderBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the sh launcher")
	}

	tmp := t.TempDir()
	root, data, home, fakebin := filepath.Join(tmp, "root"), filepath.Join(tmp, "data"), filepath.Join(tmp, "home"), filepath.Join(tmp, "fakebin")
	for _, d := range []string{filepath.Join(root, "scripts"), filepath.Join(root, "cmd", "parley"), filepath.Join(data, "bin"), filepath.Join(home, ".statefs-ai", "bin"), fakebin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	script, err := os.ReadFile("../../scripts/parley")
	if err != nil {
		t.Fatal(err)
	}

	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}

	write(filepath.Join(root, "scripts", "parley"), string(script), 0o755)
	write(filepath.Join(root, "cmd", "parley", "VERSION"), "0.5.0\n", 0o644)
	// Two older installs: the launcher must pick the newer one.
	write(filepath.Join(data, "bin", "parley"), "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 0.4.1'; else echo \"old 0.4.1 ran $*\"; fi\n", 0o755)
	write(filepath.Join(home, ".statefs-ai", "bin", "parley"), "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 0.4.0'; else echo \"old 0.4.0 ran $*\"; fi\n", 0o755)
	// The release is not published: every download fails.
	write(filepath.Join(fakebin, "curl"), "#!/bin/sh\nexit 22\n", 0o755)

	cmd := exec.Command("sh", filepath.Join(root, "scripts", "parley"), "hook")
	cmd.Env = []string{"HOME=" + home, "PATH=" + fakebin + ":/usr/bin:/bin", "CLAUDE_PLUGIN_DATA=" + data}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("the launcher must run the installed parley: %v, stdout %q, stderr %q", err, stdout.String(), stderr.String())
	}

	if got := strings.TrimSpace(stdout.String()); got != "old 0.4.1 ran hook" {
		t.Fatalf("the newest installed parley must run: %q", got)
	}

	if note := strings.TrimSpace(stderr.String()); !strings.Contains(note, "0.5.0 could not be built or downloaded; running the installed parley 0.4.1") || strings.Count(note, "\n") != 0 {
		t.Fatalf("one stderr note: %q", note)
	}
}
