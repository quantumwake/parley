package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// launcherRig lays out a plugin root holding the real launcher script, a fake
// parley binary in the plugin data dir, and a home whose ~/.statefs-ai/bin/parley
// is the link to that binary that a first run leaves behind.
func launcherRig(t *testing.T) (root, data, home, linkPath string) {
	t.Helper()
	tmp := t.TempDir()
	root, data, home = filepath.Join(tmp, "root"), filepath.Join(tmp, "data"), filepath.Join(tmp, "home")
	for _, d := range []string{filepath.Join(root, "scripts"), filepath.Join(root, "cmd", "parley"), filepath.Join(data, "bin"), filepath.Join(home, ".statefs-ai", "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	script, err := os.ReadFile("../../scripts/parley")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "scripts", "parley"), script, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "cmd", "parley", "VERSION"), []byte("0.0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 9.9.9'; else echo \"ran $*\"; fi\n"
	if err := os.WriteFile(filepath.Join(data, "bin", "parley"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	linkPath = filepath.Join(home, ".statefs-ai", "bin", "parley")
	if err := os.Symlink(filepath.Join(data, "bin", "parley"), linkPath); err != nil {
		t.Fatal(err)
	}

	return root, data, home, linkPath
}

func runLauncher(t *testing.T, root, home string, extra ...string) (string, error) {
	t.Helper()
	// No network in tests: a release download fails at once.
	fake := t.TempDir()
	if err := os.WriteFile(filepath.Join(fake, "curl"), []byte("#!/bin/sh\nexit 22\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("sh", filepath.Join(root, "scripts", "parley"), "mcp")
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + fake + ":/usr/bin:/bin"}, extra...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// The MCP server is started without CLAUDE_PLUGIN_DATA, so the launcher looks
// for the binary at ~/.statefs-ai/bin/parley, which is already the link.
// Linking the binary to itself turned it into a loop that broke every session.
func TestLauncherWithoutPluginDataKeepsTheLinkIntact(t *testing.T) {
	root, data, home, link := launcherRig(t)
	want := filepath.Join(data, "bin", "parley")

	out, err := runLauncher(t, root, home)
	if err != nil || out != "ran mcp" {
		t.Fatalf("the launcher must run the binary through the existing link: %q, %v", out, err)
	}

	if got, _ := os.Readlink(link); got != want {
		t.Fatalf("the link must still point at the plugin data binary, got %q want %q", got, want)
	}

	if out, err := exec.Command(link, "version").CombinedOutput(); err != nil || !strings.Contains(string(out), "9.9.9") {
		t.Fatalf("the link must still resolve for everyone else: %q, %v", out, err)
	}
}

func TestLauncherWithPluginDataStillLinksTheBinary(t *testing.T) {
	root, data, home, link := launcherRig(t)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data)
	if err != nil || out != "ran mcp" {
		t.Fatalf("the launcher must run the cached binary: %q, %v", out, err)
	}

	if got, _ := os.Readlink(link); got != filepath.Join(data, "bin", "parley") {
		t.Fatalf("a hook run must (re)create the user link to the data binary, got %q", got)
	}
}

// Each hook of each session runs the launcher. ln -sf removes the link before
// it makes it again, so a link that is right must not be made again: another
// process would find no parley for that moment. A wrong one is put right.
func TestLauncherLeavesARightLinkAlone(t *testing.T) {
	root, data, home, link := launcherRig(t)
	before, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}

	if out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data); err != nil || out != "ran mcp" {
		t.Fatalf("%q, %v", out, err)
	}

	after, err := os.Lstat(link)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("the link was made again (%v)", err)
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join(home, "gone"), link); err != nil {
		t.Fatal(err)
	}

	if out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data); err != nil || out != "ran mcp" {
		t.Fatalf("%q, %v", out, err)
	}

	if got, _ := os.Readlink(link); got != filepath.Join(data, "bin", "parley") {
		t.Fatalf("a wrong link stayed: %q", got)
	}
}

func TestLauncherUsesHomeBinWhenPluginDataIsEmpty(t *testing.T) {
	root, data, home, link := launcherRig(t)
	if err := os.Remove(filepath.Join(data, "bin", "parley")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 9.9.9'; else echo \"home $*\"; fi\n"
	if err := os.WriteFile(link, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data)
	if err != nil || out != "home mcp" {
		t.Fatalf("an empty plugin data dir must use ~/.statefs-ai/bin/parley: %q, %v", out, err)
	}
}

// A binary older than the plugin is never preferred: the launcher builds or
// downloads this version first, and runs the stale one only when neither
// works, with a note.
func TestLauncherUsesAStaleHomeBinOnlyAsALastResort(t *testing.T) {
	root, data, home, link := launcherRig(t)
	if err := os.Remove(filepath.Join(data, "bin", "parley")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 0.0.0'; else echo \"stale $*\"; fi\n"
	if err := os.WriteFile(link, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data)
	if err != nil || !strings.Contains(out, "0.0.1 could not be built or downloaded; running the installed parley 0.0.0") || !strings.HasSuffix(out, "stale mcp") {
		t.Fatalf("a binary older than the plugin runs only as a last resort, with a note: %q, %v", out, err)
	}
}

func TestLauncherKeepsANewerRealInstall(t *testing.T) {
	root, data, home, link := launcherRig(t)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	// curl install leaves a real binary, newer than the plugin VERSION in this rig (0.0.1).
	if err := os.WriteFile(link, []byte("#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 9.9.9'; else echo \"install $*\"; fi\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runLauncher(t, root, home, "CLAUDE_PLUGIN_DATA="+data)
	if err != nil || out != "ran mcp" {
		t.Fatalf("hooks still run the plugin-data binary: %q, %v", out, err)
	}

	if _, err := os.Readlink(link); err == nil {
		t.Fatal("must not replace a newer real install with a symlink to the plugin cache")
	}
	if out, err := exec.Command(link, "version").CombinedOutput(); err != nil || !strings.Contains(string(out), "9.9.9") {
		t.Fatalf("PATH parley must still be the install: %q, %v", out, err)
	}
}

// A plugin update over an older cached binary, with the ~/.local/bin
// launcher on PATH: the wrapper probes the launcher's version, the launcher
// execs the wrapper again, and before the probe guard that recursed without
// end (2026-12-04, thousands of processes; every parley command hung). The
// probe must fail fast and the outer run fall through to build/download,
// then, with nothing to fetch, to the newest parley installed here.
func TestLauncherProbeOfAPathLauncherDoesNotRecurse(t *testing.T) {
	root, data, home, link := launcherRig(t)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	stale := "#!/bin/sh\nif [ \"$1\" = version ]; then echo 'parley 0.0.0'; else echo \"stale $*\"; fi\n"
	if err := os.WriteFile(filepath.Join(data, "bin", "parley"), []byte(stale), 0o755); err != nil {
		t.Fatal(err)
	}

	pathDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(pathDir, 0o755); err != nil {
		t.Fatal(err)
	}

	launcher := "#!/bin/sh\nexec sh " + filepath.Join(root, "scripts", "parley") + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(pathDir, "parley"), []byte(launcher), 0o755); err != nil {
		t.Fatal(err)
	}

	// No network in tests: the release download fails at once.
	if err := os.WriteFile(filepath.Join(pathDir, "curl"), []byte("#!/bin/sh\nexit 22\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", filepath.Join(root, "scripts", "parley"), "mcp")
	cmd.Env = []string{"HOME=" + home, "PATH=" + pathDir + ":/usr/bin:/bin", "CLAUDE_PLUGIN_DATA=" + data}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("the wrapper recursed through the PATH launcher")
	}

	if err != nil || !strings.Contains(string(out), "running the installed parley 0.0.0") || !strings.Contains(string(out), "stale mcp") {
		t.Fatalf("with no current binary and nothing to fetch, the wrapper must say so and run the installed one: %q, %v", out, err)
	}
}
