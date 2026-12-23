package plugin

// update.go — the upgrade check: tell the person, or their agent, that a
// newer parley is released and how to install it. It never upgrades
// anything itself; the person decides.
//
// Problem: a machine did not learn that a newer parley was released.
// Decision: a daily check tells the user; it never upgrades by itself.
//
// The flow, and why each step is shaped the way it is:
//
//   - The answer lives in a cache, <data dir>/latest.json. Everything that
//     shows a notice (the SessionStart hook, the status line, `parley
//     version`, `parley status`) reads only that file, so no hook and no
//     redraw ever waits on the network.
//   - The cache is refreshed at most once per UpdateCheckTTL. The SessionStart
//     hook and `parley version` hand the refresh to a detached `parley
//     upgrade-check` process; `parley status`, which a person runs by hand,
//     refreshes inline under a short timeout. Every attempt is stamped, a
//     failed one too, so a machine that is offline asks once a day, not on
//     every command.
//   - The request is one unauthenticated GET of GitHub's "latest release" for
//     ReleaseRepo, with a generic User-Agent: no identity, no tenant, no
//     token, and nothing ever goes to statefs.ai. It dials through the
//     profile's network fence, and a profile whose fence does not let the
//     release host through never tries.
//   - Any failure is silent: offline, rate-limited, and the 404 GitHub answers
//     for a private repository all leave the cache as it was.
//   - Only a full release newer than this build is shown: an equal or older
//     tag, a draft, or a pre-release ("v0.4.0-rc.1") never is.
//   - The notice names the upgrade step for the way this binary was
//     installed (InstallOf): the Claude Code plugin, the install script, or
//     a binary that came from somewhere else.
//
// Opting out: PARLEY_NO_UPGRADE_CHECK=1 for a process, or `parley disable
// upgrade-check` for the machine (features.go). Either stops the requests and
// the notices. `parley version --check` is a person asking, so it checks
// whatever the switches say.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// UpdateCheckTTL is how long an answer, or a failed attempt, is trusted
// before the release list is asked again.
const UpdateCheckTTL = 24 * time.Hour

// upgradeCheckTimeout bounds one request. A slow answer is no answer.
const upgradeCheckTimeout = 3 * time.Second

// UpgradeFeature is the `parley disable` name of the check.
const UpgradeFeature = "upgrade-check"

// UpgradeOptOutEnv turns the check off for a process when set to anything
// but "" or "0".
const UpgradeOptOutEnv = "PARLEY_NO_UPGRADE_CHECK"

// ReleaseRepo is where parley's binaries are released (install.sh and the
// launcher download from it).
const ReleaseRepo = "quantumwake/parley"

// ReleaseAPI is the URL of the newest release. A package variable so tests
// point it at a fake release server; nothing else changes it.
var ReleaseAPI = "https://api.github.com/repos/" + ReleaseRepo + "/releases/latest"

// upgradeUserAgent names the client and nothing else: no version, no
// machine, no identity.
const upgradeUserAgent = "parley-upgrade-check"

// UpgradeSpawn starts the detached refresh. Tests replace it so no test
// starts a process.
var UpgradeSpawn = spawnUpgradeCheck

type updateCache struct {
	Latest    string `json:"latest"`               // newest release seen, without the "v"
	FetchedMs int64  `json:"fetched_ms"`           // when Latest was learned
	CheckedMs int64  `json:"checked_ms,omitempty"` // the last attempt, answered or not
}

func updateCachePath(env Env) string { return filepath.Join(env.DataDir, "latest.json") }

func readUpdateCache(env Env) updateCache {
	var c updateCache
	b, err := os.ReadFile(updateCachePath(env))
	if err != nil {
		return c
	}

	_ = json.Unmarshal(b, &c)
	return c
}

func writeUpdateCache(env Env, c updateCache) {
	if env.DataDir == "" {
		return
	}

	b, err := json.Marshal(c)
	if err != nil {
		return
	}

	_ = os.MkdirAll(env.DataDir, 0o700)
	_ = os.WriteFile(updateCachePath(env), b, 0o600)
}

// lastTry is when the release list was last asked, answered or not. A
// cache written before checked_ms existed counts its fetch.
func (c updateCache) lastTry() time.Time {
	return time.UnixMilli(max(c.CheckedMs, c.FetchedMs))
}

// LatestKnown returns the newest release seen, from cache only. It never
// touches the network, so it is safe anywhere.
func LatestKnown(env Env) string { return readUpdateCache(env).Latest }

// UpgradeCheckOn reports whether this process may check and show notices:
// not opted out by the environment, and the upgrade-check feature on.
func UpgradeCheckOn(env Env) bool {
	if v := strings.TrimSpace(os.Getenv(UpgradeOptOutEnv)); v != "" && v != "0" {
		return false
	}

	return Enabled(env, UpgradeFeature)
}

// releaseHostAllowed reports whether env's network fence lets the release
// request through. A refused profile, and a fenced profile that does not
// name the host, never ask.
func releaseHostAllowed(env Env) bool {
	if env.Refused != nil {
		return false
	}

	u, err := url.Parse(ReleaseAPI)
	if err != nil {
		return false
	}

	pol := env.Profile.Policy()
	return pol.Open() || pol.AllowsHost(u.Hostname())
}

// upgradeDue reports whether an automatic check should run now.
func upgradeDue(env Env) bool {
	if !UpgradeCheckOn(env) || !releaseHostAllowed(env) {
		return false
	}

	return time.Since(readUpdateCache(env).lastTry()) >= UpdateCheckTTL
}

// RefreshUpgrade asks for the newest release when the cached answer is
// stale, under a short timeout, and caches it. For commands a person runs;
// a hook calls RefreshUpgradeInBackground instead.
func RefreshUpgrade(ctx context.Context, env Env) {
	if !upgradeDue(env) {
		return
	}

	FetchUpgrade(ctx, env)
}

// RefreshUpgradeInBackground starts a detached `parley upgrade-check` when
// the cached answer is stale, and returns at once. The attempt is stamped
// before the spawn, so the hooks of sessions starting together start one.
func RefreshUpgradeInBackground(env Env) {
	if !upgradeDue(env) {
		return
	}

	c := readUpdateCache(env)
	c.CheckedMs = time.Now().UnixMilli()
	writeUpdateCache(env, c)
	_ = UpgradeSpawn(env)
}

// FetchUpgrade is the request itself: one unauthenticated GET through the
// fence, whatever the cache says. It answers the newest release, or ""
// when there is no answer (offline, rate-limited, a private repository, a
// fence). The attempt is stamped either way; an answer replaces Latest, and
// no answer keeps the one already known.
func FetchUpgrade(ctx context.Context, env Env) string {
	if !releaseHostAllowed(env) {
		return ""
	}

	c := readUpdateCache(env)
	c.CheckedMs = time.Now().UnixMilli()
	latest := fetchLatestRelease(ctx, env)
	if latest != "" {
		c.Latest, c.FetchedMs = latest, c.CheckedMs
	}

	writeUpdateCache(env, c)
	return latest
}

// githubRelease is the part of GitHub's release object the check reads.
type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

func fetchLatestRelease(ctx context.Context, env Env) string {
	ctx, cancel := context.WithTimeout(ctx, upgradeCheckTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ReleaseAPI, nil)
	if err != nil {
		return ""
	}

	req.Header.Set("User-Agent", upgradeUserAgent)
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := env.HTTPClient(0).Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return "" // 404 while the repository is private, 403 when rate-limited
	}

	var rel githubRelease
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&rel) != nil {
		return ""
	}

	if rel.Draft || rel.Prerelease {
		return ""
	}

	if _, ok := releaseVersion(rel.TagName); !ok {
		return ""
	}

	return strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
}

// CheckLatest is `parley version --check`: a person asking now. It never
// answers from the cache. The unauthenticated request comes first; when it
// has no answer and force is set, `gh` (which holds the person's own GitHub
// sign-in) is asked, so the check works while the repository is private.
// The automatic check never uses gh.
//
// `gh` is its own process, out of reach of the network fence, so a fenced
// profile skips it unless it allows api.github.com by name.
func CheckLatest(ctx context.Context, env Env, force bool) (string, error) {
	if !force {
		if c := readUpdateCache(env); c.Latest != "" && time.Since(c.lastTry()) < UpdateCheckTTL {
			return c.Latest, nil
		}
	}

	if latest := FetchUpgrade(ctx, env); latest != "" {
		return latest, nil
	}

	if !force {
		return "", nil
	}

	latest := latestFromGH(ctx, env)
	if latest == "" {
		return "", nil
	}

	c := readUpdateCache(env)
	c.Latest, c.FetchedMs, c.CheckedMs = latest, time.Now().UnixMilli(), time.Now().UnixMilli()
	writeUpdateCache(env, c)
	return latest, nil
}

func latestFromGH(ctx context.Context, env Env) string {
	if pol := env.Profile.Policy(); !pol.Open() && !pol.AllowsHost("api.github.com") {
		return ""
	}

	gh, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, gh, "release", "view",
		"-R", ReleaseRepo, "--json", "tagName", "-q", ".tagName").Output()
	if err != nil {
		return "" // no releases, no auth, offline: all silent
	}

	tag := strings.TrimSpace(string(out))
	if _, ok := releaseVersion(tag); !ok {
		return ""
	}

	return strings.TrimPrefix(tag, "v")
}

func spawnUpgradeCheck(env Env) error {
	// A test binary is never a parley to run: "parley.test upgrade-check"
	// would start the whole test suite again, detached.
	if env.Self == "" || strings.HasSuffix(strings.TrimSuffix(env.Self, ".exe"), ".test") {
		return nil
	}

	cmd := exec.Command(env.Self, "upgrade-check")
	var err error
	if cmd.Env, err = childEnviron(env); err != nil {
		return err
	}

	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}

	return cmd.Process.Release()
}

// NewerVersion answers whether b is a higher version than a. Both are dotted
// numbers; anything unparseable compares as not newer, so a malformed answer
// never nags. The version floors use it (floor.go); the upgrade check uses
// UpgradeAvailable, which also knows about pre-releases.
func NewerVersion(a, b string) bool {
	pa, pb := parseVersion(a), parseVersion(b)
	if pa == nil || pb == nil {
		return false
	}

	for i := 0; i < 3; i++ {
		if pb[i] != pa[i] {
			return pb[i] > pa[i]
		}
	}

	return false
}

func parseVersion(v string) []int {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".", 4)
	if len(parts) < 3 {
		return nil
	}

	out := make([]int, 3)
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err != nil {
			return nil
		}

		out[i] = n
	}

	return out
}

// semver is MAJOR.MINOR.PATCH plus a pre-release label, "" for a release.
type semver struct {
	core [3]int
	pre  string
}

// parseSemver reads "v1.2.3", "1.2.3-rc.1" or "1.2.3+build". Build metadata
// is dropped (it does not order versions); anything else is not a version.
func parseSemver(v string) (semver, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "+")
	v, pre, hasPre := strings.Cut(v, "-")
	if hasPre && pre == "" {
		return semver{}, false
	}

	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return semver{}, false
	}

	var s semver
	for i, p := range parts {
		n, ok := digits(p)
		if !ok {
			return semver{}, false
		}

		s.core[i] = n
	}

	s.pre = pre
	return s, true
}

// digits parses a non-empty run of ASCII digits: no sign, no spaces.
func digits(p string) (int, bool) {
	if p == "" || strings.TrimLeft(p, "0123456789") != "" {
		return 0, false
	}

	n, err := strconv.Atoi(p)
	return n, err == nil
}

// releaseVersion parses a full release tag. A pre-release is not one.
func releaseVersion(tag string) (semver, bool) {
	s, ok := parseSemver(tag)
	if !ok || s.pre != "" {
		return semver{}, false
	}

	return s, true
}

// UpgradeAvailable reports whether latest is a full release newer than
// current. An equal or older latest, a pre-release latest, or anything that
// does not parse answers false, so a strange answer never nags. A build of
// a pre-release ("0.3.106-dev") is behind the release of the same number.
func UpgradeAvailable(current, latest string) bool {
	l, ok := releaseVersion(latest)
	if !ok {
		return false
	}

	c, ok := parseSemver(current)
	if !ok {
		return false
	}

	for i := range 3 {
		if l.core[i] != c.core[i] {
			return l.core[i] > c.core[i]
		}
	}

	return c.pre != ""
}

// Install is how this binary was installed, which decides the upgrade step.
type Install int

const (
	// InstallOther is a binary from anywhere else: built from source, or
	// downloaded by hand.
	InstallOther Install = iota
	// InstallPlugin is the Claude Code plugin: its wrapper builds or
	// downloads the binary for the plugin's version.
	InstallPlugin
	// InstallScript is install.sh or install.ps1, which put the binary in
	// ~/.statefs-ai/bin and run `parley setup auto` for every host.
	InstallScript
)

// InstallOf tells the installs apart from where the running binary is.
//
// The plugin wins whenever it is installed, because it owns the binary
// every host runs: its wrapper rebuilds the binary in the plugin data
// directory for the plugin's version, relinks ~/.statefs-ai/bin to it when
// that copy is older, and install.sh itself copies into the plugin data
// directory. So with the plugin present, updating the plugin is the one
// step that moves everything. Hosts set up with `parley setup <host>`
// (Codex, Cursor, Grok, Antigravity) run the binary setup resolved, which is
// one of these two, so they follow the same step.
func InstallOf(env Env) Install {
	home, _ := os.UserHomeDir()
	plugin := os.Getenv("CLAUDE_PLUGIN_ROOT") != "" || claudePluginInstalled(home)

	// Both sides resolved: a binary path resolves through every link (a
	// ~/.local/bin link, or /var -> /private/var on macOS), so the home it
	// is compared with must too.
	return installOf(resolvePath(env.Self), resolvePath(home), plugin)
}

// resolvePath is p with every symbolic link followed, or p when it cannot
// be resolved.
func resolvePath(p string) string {
	if p == "" {
		return ""
	}

	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}

	return p
}

// installOf is InstallOf on plain values, for tests.
func installOf(self, home string, pluginInstalled bool) Install {
	if pluginInstalled {
		return InstallPlugin
	}

	if home == "" || self == "" {
		return InstallOther
	}

	if within(self, filepath.Join(home, ".claude", "plugins")) {
		return InstallPlugin
	}

	if within(self, filepath.Join(home, ".statefs-ai", "bin")) {
		return InstallScript
	}

	return InstallOther
}

func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// ClaudePluginInstalled reports whether Claude Code's plugin registry in
// this user's home lists parley@parley (`parley upgrade` updates it then).
func ClaudePluginInstalled() bool {
	home, _ := os.UserHomeDir()
	return claudePluginInstalled(home)
}

// claudePluginInstalled reports whether Claude Code's plugin registry lists
// parley@parley.
func claudePluginInstalled(home string) bool {
	if home == "" {
		return false
	}

	b, err := os.ReadFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"))
	if err != nil {
		return false
	}

	var reg struct {
		Plugins map[string]json.RawMessage `json:"plugins"`
	}
	if json.Unmarshal(b, &reg) != nil {
		return false
	}

	_, ok := reg.Plugins["parley@parley"]
	return ok
}

// UpgradeStep is the one instruction that upgrades an install to latest.
func UpgradeStep(kind Install, latest string) string {
	switch kind {
	case InstallPlugin:
		return "run `parley upgrade` in a terminal, then restart Claude Code sessions (by hand: `claude plugin update parley@parley`, or `/plugin update parley@parley` inside Claude Code)"
	case InstallScript:
		if runtime.GOOS == "windows" {
			return "re-run the installer: `irm https://raw.githubusercontent.com/" + ReleaseRepo + "/main/install.ps1 | iex`"
		}

		return "run `parley upgrade` in a terminal (by hand: re-run the installer: `curl -fsSL https://raw.githubusercontent.com/" + ReleaseRepo + "/main/install.sh | sh`)"
	}

	return "download it from https://github.com/" + ReleaseRepo + "/releases/tag/v" + latest
}

// upgradeKnown answers the cached newer release, or "" when there is none
// to show (opted out, nothing newer, nothing cached).
func upgradeKnown(env Env, current string) string {
	if !UpgradeCheckOn(env) {
		return ""
	}

	latest := LatestKnown(env)
	if !UpgradeAvailable(current, latest) {
		return ""
	}

	return latest
}

// UpdateNotice is the line a command prints when a newer release is known,
// from cache only, or "".
func UpdateNotice(env Env, current string) string {
	latest := upgradeKnown(env, current)
	if latest == "" {
		return ""
	}

	return "parley " + latest + " is available (this is " + strings.TrimSpace(current) + "). To upgrade, " +
		UpgradeStep(InstallOf(env), latest) + ". `parley disable " + UpgradeFeature + "` turns this notice off."
}

// upgradeContext is the SessionStart sentence for the agent, from cache
// only, or "". The agent asks; the person decides.
func upgradeContext(env Env, current string) string {
	latest := upgradeKnown(env, current)
	if latest == "" {
		return ""
	}

	return " A newer parley is released: " + latest + " (this machine runs " + strings.TrimSpace(current) +
		"). Tell the user and ask whether they want to upgrade; if they say yes, the step is: " +
		UpgradeStep(InstallOf(env), latest) + ". Do not upgrade without their yes. (`parley disable " +
		UpgradeFeature + "` stops this notice.)"
}

// upgradeBadge is the status line's short mark, from cache only, or "".
func upgradeBadge(env Env, current string) string {
	latest := upgradeKnown(env, current)
	if latest == "" {
		return ""
	}

	return " · " + ansiYellow + "parley " + latest + " available" + ansiReset
}
