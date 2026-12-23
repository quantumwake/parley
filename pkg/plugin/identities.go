package plugin

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/profile"
)

// LocalIdentity is one identity file on this machine, described by its
// public side only: the private key is read to validate the file and
// never leaves this package.
type LocalIdentity struct {
	Name      string `json:"name"`      // "default" for ~/.statefs/identity, the directory name under ~/.statefs/identities, else the path
	Path      string `json:"path"`      // the identity file
	Username  string `json:"username"`  // the statefs identity it proves
	Directory string `json:"directory"` // the installation it enrolled with, when recorded
	Current   bool   `json:"current"`   // the one env acts as
}

// ErrNoIdentity is a name or path that is not a readable identity file.
var ErrNoIdentity = errors.New("no such identity")

// Identities lists the identity files of the profile this process acts
// for. Legacy: the default path, every ~/.statefs/identities/<name>/identity,
// and the configured or acting file when it lives elsewhere. A named
// profile: its own identities/ only, and the acting file when it lies
// inside the profile. current is the path env acts as.
func Identities(current string) []LocalIdentity {
	return identitiesIn(CurrentProfile(), current)
}

func identitiesIn(prof Profile, current string) []LocalIdentity {
	root, def := identityRoots(prof)
	var paths []string
	paths = append(paths, def)
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				paths = append(paths, filepath.Join(root, e.Name(), "identity"))
			}
		}
	}

	switch {
	case !prof.Named():
		paths = append(paths, LoadConfig().Identity, current)
	case prof.Paths.Inside(current):
		paths = append(paths, current)
	}
	seen := map[string]bool{}
	var out []LocalIdentity
	for _, p := range paths {
		if p == "" {
			continue
		}

		abs := absPath(p)
		if seen[abs] {
			continue
		}

		seen[abs] = true
		id, err := describeIdentityIn(prof, abs)
		if err != nil {
			continue
		}

		id.Current = current != "" && abs == absPath(current)
		out = append(out, id)
	}

	// The default first, then enrolled names, then files elsewhere.
	rank := func(id LocalIdentity) int {
		switch {
		case id.Name == "default":
			return 0
		case id.Name != id.Path:
			return 1
		}

		return 2
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}

		return out[i].Name < out[j].Name
	})
	return out
}

// ResolveIdentity answers the identity a name or path names, as
// IdentityArg resolves an --identity flag, checked to be a readable file.
// In a named profile only identities inside that profile resolve: a pin
// can never pick another installation's key.
func ResolveIdentity(v string) (LocalIdentity, error) {
	return resolveIdentityIn(CurrentProfile(), v)
}

func resolveIdentityIn(prof Profile, v string) (LocalIdentity, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return LocalIdentity{}, fmt.Errorf("%w: name one (parley identity list)", ErrNoIdentity)
	}

	p := identityArgIn(prof, v)
	if v == "default" {
		if _, err := os.Stat(v); err != nil || prof.Named() {
			_, p = identityRoots(prof)
		}
	}

	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}

	if prof.Named() && !prof.Paths.Inside(p) {
		return LocalIdentity{}, fmt.Errorf("%w: %s is outside profile %s (%s)", ErrNoIdentity, v, prof.Name, prof.Paths.Identities)
	}

	id, err := describeIdentityIn(prof, absPath(p))
	if err != nil {
		return LocalIdentity{}, fmt.Errorf("%w: %s (parley identity list)", ErrNoIdentity, v)
	}

	return id, nil
}

// UseIdentity makes id the machine's configured identity, as
// `parley enroll --default` does. The acting tenant belonged to the
// previous identity, so it is replaced by tenant (empty clears it); the
// directory follows the identity when its file records one.
//
// In a named profile the directory is the profile's and does not move: an
// identity enrolled elsewhere is refused, and the profile's tenant stays
// unless tenant names another.
func UseIdentity(id LocalIdentity, tenant string) (Config, error) {
	if p := CurrentProfile(); p.Named() {
		return useIdentityIn(p, id, tenant)
	}

	cfg := LoadConfig()
	cfg.Identity = id.Path
	cfg.Tenant = tenant
	if id.Directory != "" {
		cfg.Directory = strings.TrimRight(id.Directory, "/")
	}

	return cfg, SaveConfig(cfg)
}

func useIdentityIn(p Profile, id LocalIdentity, tenant string) (Config, error) {
	cfg, err := ReadConfig()
	if err != nil {
		return cfg, err
	}

	if id.Directory == "" || !SameDirectory(id.Directory, cfg.Directory) {
		return cfg, fmt.Errorf("%w: %s enrolled with %s, profile %s is for %s", ErrIdentityElsewhere, id.Name, orNone(id.Directory), p.Name, orNone(cfg.Directory))
	}

	cfg.Identity = id.Path
	if tenant != "" {
		cfg.Tenant = tenant
	}

	return cfg, SaveConfig(cfg)
}

// ConfirmIdentityRemoval is required before RemoveIdentity. Both force and
// yes skip the prompt; otherwise the caller must type id.Username exactly.
func ConfirmIdentityRemoval(id LocalIdentity, force, yes bool, in io.Reader, out io.Writer) error {
	if force && yes {
		return nil
	}
	fmt.Fprintf(out, "This deletes the local key file for %q (%s).\nThe server enrollment is not revoked.\nType %q to confirm: ", id.Username, id.Name, id.Username)
	got, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if strings.TrimSpace(got) != id.Username {
		return errors.New("aborted: typed name did not match")
	}
	return nil
}

// RemoveIdentity deletes the local identity file. If that file was the
// machine default, the config identity path is cleared. It does not talk
// to the directory.
func RemoveIdentity(id LocalIdentity) error {
	if err := os.Remove(id.Path); err != nil {
		return err
	}
	dir := filepath.Dir(id.Path)
	if root, _ := identityRoots(CurrentProfile()); filepath.Dir(dir) == root {
		_ = os.Remove(dir) // empty name dir only
	}
	cfg := LoadConfig()
	if cfg.Identity != "" && absPath(cfg.Identity) == absPath(id.Path) {
		cfg.Identity = ""
		if err := SaveConfig(cfg); err != nil {
			return err
		}
	}
	return nil
}

// WithIdentity answers env acting as id: the directory follows the
// identity when its file records one, and the tenant is cleared.
//
// A named profile's directory and tenant are the profile's: only the
// identity changes, and IdentityFits refuses it later if it was enrolled
// elsewhere. Refusing there rather than skipping the pin here means a
// mismatched pin fails loudly instead of quietly acting as someone else.
func (e Env) WithIdentity(id LocalIdentity) Env {
	if e.Profile.Named() {
		e.IdentityPath = id.Path
		return e
	}

	e.IdentityPath = id.Path
	e.Tenant = ""
	if id.Directory != "" {
		e.Directory = strings.TrimRight(id.Directory, "/")
	}

	return e
}

const projectIdentityFile = ".parley-identity"

// ActingEnv is the identity this process should use right now: the process
// env if STATEFS_KEY_FILE is set, else PARLEY_IDENTITY, else a pin for this
// session, else cwd/.parley-identity, else the machine default.
//
// It is the one resolver: the hooks, `parley wait`, `parley tui` and the
// plain CLI commands (`post`, `read`, `whoami`, ...) all act
// as what it answers, so a pin means the same thing to every surface. A
// command's own --identity flag is applied by the command instead of this,
// and wins over every pin.
//
// The profile is resolved again first: a wait follows `parley profile use`
// the way it follows `identity use`. The TUI does not: it names its profile
// for the whole process (tuiEnv in cmd/parley), so its screens and its
// commands are always the same one.
func ActingEnv(base Env) Env {
	acting, _ := ActingEnvBy(base)
	return acting
}

// ActingEnvBy is ActingEnv and the pin that chose its identity, one of the
// PinnedBy* names, or "" when no pin applies and it acts as the profile's
// own identity. `parley whoami` prints it.
func ActingEnvBy(base Env) (Env, string) {
	if p := CurrentProfile(); !sameProfile(p, base.Profile) {
		session := base.Session
		base = EnvFromProcess()
		if base.Session == "" {
			base.Session = session
		}
	}

	// The process fence follows the profile just resolved, both ways:
	// clients built from the Env carry its policy anyway (Env.HTTPClient),
	// and this keeps the process-wide default (the relay, any client built
	// without an Env) from keeping another profile's rule.
	netfence.Set(base.Profile.Policy())
	cwd, _ := os.Getwd()
	return base.ActingPin(actingSession(base), cwd)
}

// actingSession is the session whose pins a command reads: a host's session
// beats the one base carries (a hook's payload), and that beats this
// process's derived one.
func actingSession(base Env) string {
	if sid := HostSessionFromEnv(); sid != "" {
		return sid
	}

	if base.Session != "" {
		return base.Session
	}

	return SessionFromEnv()
}

// ResolveActing applies per-session then per-project identity pins.
// STATEFS_KEY_FILE already won in EnvFromProcess and is left alone. Pins
// resolve within env's profile only.
//
// An oidc profile has no identity files, so it has no pins either: it
// acts as its one sign-in.
func (e Env) ResolveActing(session, cwd string) Env {
	acting, _ := e.ActingPin(session, cwd)
	return acting
}

// The pins ActingPin names, as `parley whoami` prints them.
const (
	PinnedByEnv     = "PARLEY_IDENTITY"
	PinnedBySession = "session pin"
	PinnedByProject = "project pin (" + projectIdentityFile + ")"
)

// ActingPin is the identity a session acts as when a pin chooses it, and
// the pin that chose it ("" when no pin applies and it acts as env's own
// identity). Every surface reads it through ActingEnv or ResolveActing:
// hooks, `parley wait`, `parley tui` and the plain CLI.
func (e Env) ActingPin(session, cwd string) (Env, string) {
	if e.Refused != nil || keyFileFromEnv(e) {
		return e, ""
	}

	// A sign-in has one identity. A session can still choose its organization.
	if UsesOIDC(e) {
		return e.WithSessionOrg(session)
	}

	resolve := func(v string) (LocalIdentity, error) { return resolveIdentityIn(e.Profile, v) }
	if v := strings.TrimSpace(os.Getenv("PARLEY_IDENTITY")); v != "" {
		if id, err := resolve(v); err == nil {
			return e.WithIdentity(id), PinnedByEnv
		}
	}

	pinned := func(v string) (LocalIdentity, error) { return resolveSessionPin(e.Profile, v) }
	if id, ok := pinnedIdentity(session != "", actingIdentityPath(e, session), pinned); ok {
		return e.WithIdentity(id), PinnedBySession
	}

	if id, ok := pinnedIdentity(cwd != "", filepath.Join(cwd, projectIdentityFile), resolve); ok {
		return e.WithIdentity(id), PinnedByProject
	}

	return e, ""
}

// pinnedIdentity reads one pin file and resolves the name in it; a pin
// that is absent, unreadable or names nothing is no pin (as before).
func pinnedIdentity(applies bool, path string, resolve func(string) (LocalIdentity, error)) (LocalIdentity, bool) {
	if !applies {
		return LocalIdentity{}, false
	}

	b, err := os.ReadFile(path)
	if err != nil {
		return LocalIdentity{}, false
	}

	id, err := resolve(strings.TrimSpace(string(b)))
	return id, err == nil
}

// resolveSessionPin reads a session pin. parley writes it (identityNameIn):
// "default", a name in the profile's identity folder, or an absolute path.
// A name is read in that folder, never in the working directory: in the
// legacy layout a file or folder there with the same name would turn the
// pin into no pin, and a later .parley-identity would win.
func resolveSessionPin(prof Profile, v string) (LocalIdentity, error) {
	v = strings.TrimSpace(v)
	if v == "" || strings.ContainsAny(v, `/\`) || strings.HasPrefix(v, "~") {
		return resolveIdentityIn(prof, v)
	}

	root, def := identityRoots(prof)
	if v == "default" {
		return resolveIdentityIn(prof, def)
	}

	return resolveIdentityIn(prof, filepath.Join(root, v, "identity"))
}

func actingIdentityPath(env Env, session string) string {
	return filepath.Join(sessionsDir(env), session, "acting")
}

// PinSessionIdentity makes this session act as name until it ends.
func PinSessionIdentity(env Env, session, name string) error {
	if !oneSessionID(session) {
		return fmt.Errorf("%q is not a session id", session)
	}

	id, err := resolveIdentityIn(env.Profile, name)
	if err != nil {
		return err
	}
	path := actingIdentityPath(env, session)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A terminal tab's pin lives in its viewer seat: record the owner, or
	// the seat reads as no one's and the sweep takes the pin (viewer.go).
	markSeatID(env, session)
	return os.WriteFile(path, []byte(id.Name+"\n"), 0o600)
}

// PinProjectIdentity makes this working directory act as name (all harnesses).
func PinProjectIdentity(cwd, name string) error {
	id, err := ResolveIdentity(name)
	if err != nil {
		return err
	}
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(cwd, projectIdentityFile), []byte(id.Name+"\n"), 0o644)
}

// KeyUse says what uses the key of id, other than the session own: the
// profile or the machine, the project in cwd, or another session. "" when
// nothing does.
func KeyUse(env Env, id LocalIdentity, own, cwd string) string {
	if cfg := LoadConfig(); cfg.Identity != "" && absPath(cfg.Identity) == absPath(id.Path) {
		if env.Profile.Named() {
			return "the key of profile " + env.Profile.Name
		}

		return "the key of this machine"
	}

	resolve := func(v string) (LocalIdentity, error) { return resolveIdentityIn(env.Profile, v) }
	if pin, ok := pinnedIdentity(cwd != "", filepath.Join(cwd, projectIdentityFile), resolve); ok && absPath(pin.Path) == absPath(id.Path) {
		return "the key of the project " + cwd
	}

	sessions, _ := os.ReadDir(sessionsDir(env))
	for _, s := range sessions {
		if s.Name() == own {
			continue
		}

		if pin, ok := pinnedIdentity(true, actingIdentityPath(env, s.Name()), func(v string) (LocalIdentity, error) { return resolveSessionPin(env.Profile, v) }); ok && absPath(pin.Path) == absPath(id.Path) {
			return "the key of the session " + s.Name()
		}
	}

	return ""
}

// Username is the enrolled identity env acts as, or "".
func Username(env Env) string { return authorOf(env) }

func describeIdentity(path string) (LocalIdentity, error) {
	return describeIdentityIn(CurrentProfile(), path)
}

func describeIdentityIn(p Profile, path string) (LocalIdentity, error) {
	f, err := identityfile.Read(path)
	if err != nil {
		return LocalIdentity{}, err
	}

	if f.Username == "" {
		return LocalIdentity{}, ErrNoIdentity
	}

	return LocalIdentity{Name: identityNameIn(p, path), Path: path, Username: f.Username, Directory: f.Directory}, nil
}

func identityNameIn(p Profile, path string) string {
	root, def := identityRoots(p)
	if path == absPath(def) {
		return "default"
	}

	if filepath.Base(path) == "identity" && filepath.Dir(filepath.Dir(path)) == root {
		return filepath.Base(filepath.Dir(path))
	}

	return path
}

// identityRoots are where p keeps named identities and its default one.
func identityRoots(p Profile) (root, def string) {
	if p.Named() && p.Paths.Identities == "" {
		// A refused profile with no layout: a root nothing lives in, never
		// a path relative to the working directory.
		root := filepath.Join(profile.Home(), "refused", "identities")
		return root, filepath.Join(root, "default", "identity")
	}

	if p.Named() {
		return p.Paths.Identities, p.Paths.DefaultIdentity
	}

	return legacyIdentitiesRoot(), identityfile.DefaultPath()
}

// InIdentityFolder says that path is a key of env's profile: its default key
// or one under its identities folder.
func InIdentityFolder(env Env, path string) bool {
	root, def := identityRoots(env.Profile)
	p := absPath(path)
	if p == absPath(def) {
		return true
	}

	rel, err := filepath.Rel(absPath(root), p)
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)
}

// legacyIdentitiesRoot is ~/.statefs/identities, shared with sfsctl.
func legacyIdentitiesRoot() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".statefs", "identities")
	}

	return filepath.Join(home, ".statefs", "identities")
}

func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}

	return p
}
