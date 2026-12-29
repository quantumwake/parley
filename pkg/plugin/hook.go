// Package plugin is the agent-CLI side of the product: it reads hook JSON on
// stdin (Claude Code, and mapped Antigravity/Codex payloads), decides what
// to do, and answers with the JSON that host expects. On SessionStart it
// makes sure this machine holds an enrolled identity, tells the agent the
// state, and records every hook it saw in a log.
package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/quantumwake/parley/pkg/profile"
	"github.com/quantumwake/statefs/pkg/identityfile"

	"github.com/quantumwake/parley/pkg/capture"
	"github.com/quantumwake/parley/pkg/clientver"
	"github.com/quantumwake/parley/pkg/enroll"
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/netfence"
	"github.com/quantumwake/parley/pkg/oidcauth"
	"github.com/quantumwake/parley/pkg/procsession"
	"github.com/quantumwake/parley/pkg/scope"
	"github.com/quantumwake/parley/pkg/spool"
)

// Input is the hook stdin document (S4), shared with capture.
type Input = capture.HookInput

// Output is what the plugin prints for hooks declared with outputFormat
// json. additionalContext is honored on SessionStart and UserPromptSubmit;
// encodeHookOutput places it in the fields the host accepts. Decision
// "block" with a Reason on Stop keeps the agent working, the reason being
// what it is told.
type Output struct {
	AdditionalContext  string         `json:"additionalContext,omitempty"`
	HookSpecificOutput map[string]any `json:"hookSpecificOutput,omitempty"`
	Decision           string         `json:"decision,omitempty"`
	Reason             string         `json:"reason,omitempty"`
}

// Env is everything the plugin takes from its environment.
type Env struct {
	Directory    string   // STATEFS_DIRECTORY; also derived from the enrollment URL
	StatefsAI    string   // STATEFS_AI_APP, else the config's statefs_ai; "" = no statefs.ai traffic (a named profile reads only its own statefs_ai block)
	EnrollURL    string   // STATEFS_ENROLL_URL: auto-enroll on first start
	IdentityPath string   // STATEFS_KEY_FILE or the SDK default
	DataDir      string   // CLAUDE_PLUGIN_DATA or ~/.statefs-ai
	Tenant       string   // STATEFS_TENANT
	Self         string   // path of this binary, for spawning the daemon
	Thinking     bool     // capture thinking blocks (STATEFS_AI_THINKING != "off")
	Session      string   // this process's client session: SessionFromEnv, or the hook input's session_id
	HookEvent    string   // optional: parley hook --event NAME (Antigravity omits the name on stdin)
	Gates        []Gate   // the configured last-stage delivery gates; none by default
	Features     []string // optional paths turned on for this machine (features.go)
	FeaturesOff  []string // optional paths turned off for this machine

	// The profile this process acts for (profile.go). The zero value is
	// legacy, which is every Env built before profiles existed.
	Profile   Profile
	Refused   error  // the profile could not be used: nothing may leave the machine
	Presence  bool   // named profile: statefs_ai.presence (legacy: always on)
	TokenRoot string // where tokens/ lives; "" = DataDir
	FileStore string // named profile: STATEFS_AI_STORE when allow_env_override

	// Rewake: parley hook --rewake. The host runs parley's asyncRewake
	// hook beside this one (hooks/hooks.json), so on Claude Code the hook
	// is the session's listener and nobody is told to run `parley wait`.
	Rewake bool
	// RecordOnly: parley hook --record-only, for a background agent. The hook
	// records and gives the agent nothing: pkg/seat says which post it gets.
	RecordOnly bool
	// Reindex hears when a read rebuilds a channel's work from its posts
	// (reindex.go). nil, the default, reports nothing: hooks and waits
	// leave it unset, because their output is an agent's context.
	Reindex ReindexReporter
	// listener is the per-identity listener (rewake.go): it serves every
	// session waiter and is not a waiter itself.
	listener bool

	// IdentityFlag is the command's own --identity, when one named the
	// identity: a switch away from the session's own (actas.go).
	IdentityFlag string
	// Via is set by GuardWrite when an agent session writes as another
	// identity on an explicit allow. Post stamps it on the row.
	Via *event.Via
	// guarded: GuardWrite already passed this env.
	guarded bool
	// once is a person's sign-in in memory (SignInOnce): it answers the
	// id_token, and nothing of it is on disk.
	once *oidcauth.Client
}

// SessionFromEnv is the session this process belongs to. Every process
// has one: the host's when a host exported it (HostSessionFromEnv),
// otherwise one derived from the process that owns this run, a terminal
// tab's shell or a cron job's (pkg/procsession). A derived session is a
// viewer (viewer.go).
func SessionFromEnv() string {
	if id := HostSessionFromEnv(); id != "" {
		return id
	}

	return derivedSession()
}

// derivedSession is this process's derived session id. Tests replace it.
var derivedSession = func() string {
	id, _ := procsession.Self()
	return id
}

// sessionVars are the variables a host names its session in, in the
// order they win.
var sessionVars = []string{
	"PARLEY_SESSION",
	"CLAUDE_CODE_SESSION_ID",
	"GROK_SESSION_ID",
	"CODEX_THREAD_ID",
	"CURSOR_CONVERSATION_ID",
	"KAS_SESSION_ID",
}

// HostSessionFromEnv is the session a host or the user named for this
// process. A process is in one harness: the first of these that is set
// wins. PARLEY_SESSION is the product name; harness-specific names follow.
// Codex puts the rollout id in CODEX_THREAD_ID, and that is the session_id
// on its hooks. Cursor Agent puts the conversation id in
// CURSOR_CONVERSATION_ID. Two harness ids are never combined. Empty: no
// host named one, and SessionFromEnv derives it.
func HostSessionFromEnv() string {
	id, _ := hostSession()
	return id
}

// AgentSessionFromEnv is the session that the agent host itself names, and
// never PARLEY_SESSION. "" when no host names one.
func AgentSessionFromEnv() string {
	for _, k := range sessionVars {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" && k != "PARLEY_SESSION" {
			return v
		}
	}

	return antigravityConversationID(os.Getenv("ANTIGRAVITY_SOURCE_METADATA"))
}

// hostSession is HostSessionFromEnv and the variable it came from.
func hostSession() (string, string) {
	for _, k := range sessionVars {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v, k
		}
	}
	if id := antigravityConversationID(os.Getenv("ANTIGRAVITY_SOURCE_METADATA")); id != "" {
		return id, "ANTIGRAVITY_SOURCE_METADATA"
	}
	return "", ""
}

// SessionSource says how this process's session was chosen, for `parley
// whoami` and `parley status`: the variable a host set, or which process
// it was derived from.
func SessionSource() string {
	if _, k := hostSession(); k != "" {
		return "from " + k
	}

	_, o := procsession.Self()
	return o.Describe()
}

// antigravityConversationID reads the session out of Antigravity's
// ANTIGRAVITY_SOURCE_METADATA. The value is JSON. A missing or empty
// conversationId is no session, not a parse of the raw string.
func antigravityConversationID(meta string) string {
	meta = strings.TrimSpace(meta)
	if meta == "" {
		return ""
	}
	var body struct {
		Tool struct {
			ConversationID string `json:"conversationId"`
		} `json:"tool"`
	}
	if err := json.Unmarshal([]byte(meta), &body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.Tool.ConversationID)
}

// newMachine says that nothing on this machine says who it acts as: no
// profile, no choice of one, and no key. Only there does the start of a
// session enroll itself, as a new container does. A person's machine is set
// up by the person, and an agent cannot use the hook to set it up instead.
func newMachine(env Env) bool {
	if env.Profile.Named() || len(profile.List()) > 0 {
		return false
	}

	for _, p := range []string{profile.DefaultPinPath(), env.IdentityPath, identityfile.DefaultPath()} {
		if _, err := os.Stat(p); p != "" && err == nil {
			return false
		}
	}

	// The layout from before profiles: more keys, or a directory that a person
	// chose. STATEFS_DIRECTORY of a container is not a choice of this machine.
	if keys, _ := os.ReadDir(legacyIdentitiesRoot()); len(keys) > 0 {
		return false
	}

	var c Config
	b, err := os.ReadFile(legacyConfigPath())
	return err != nil || json.Unmarshal(b, &c) != nil || c.Directory == ""
}

// EnvFromProcess reads the environment, then the config file written by
// `parley enroll` for anything the environment leaves unset. Product
// state (spool, names, subscriptions, logs) always lives in ~/.statefs-ai
// so the command line and the hooks see the same thing and a plugin
// uninstall never deletes it; CLAUDE_PLUGIN_DATA only caches the binary.
//
// A named profile (profile.go) answers from its own profile.json and
// directories instead. With no profile chosen, this is the legacy profile
// and everything below runs exactly as it did before profiles.
func EnvFromProcess() Env { return envFromProfile(CurrentProfile()) }

// envFromProfile is EnvFromProcess for profile p, legacy or named. The
// floor its directory is known to have is noted for every client
// (floor.go), so a command too old for it stops before it sends anything.
func envFromProfile(p Profile) Env {
	e := envFromProfileOnly(p)
	noteFloor(e)
	return e
}

func envFromProfileOnly(p Profile) Env {
	if p.Named() || p.Err != nil {
		return envForProfile(p)
	}

	netfence.Set(p.Policy())
	cfg := LoadConfig()
	e := Env{
		Profile:      p,
		Directory:    strings.TrimRight(os.Getenv("STATEFS_DIRECTORY"), "/"),
		EnrollURL:    os.Getenv("STATEFS_ENROLL_URL"),
		IdentityPath: os.Getenv("STATEFS_KEY_FILE"),
		DataDir:      os.Getenv("STATEFS_AI_DATA"),
		Tenant:       os.Getenv("STATEFS_TENANT"),
		Thinking:     os.Getenv("STATEFS_AI_THINKING") != "off",
		Session:      SessionFromEnv(),
	}
	e.Self, _ = os.Executable()
	if e.Directory == "" {
		e.Directory = strings.TrimRight(cfg.Directory, "/")
	}

	if e.Directory == "" && os.Getenv("STATEFS_AI_STORE") == "" {
		e.Directory = DefaultDirectory
	}

	e.StatefsAI = strings.TrimRight(os.Getenv("STATEFS_AI_APP"), "/")
	if e.StatefsAI == "" {
		e.StatefsAI = strings.TrimRight(cfg.StatefsAI, "/")
	}

	if e.IdentityPath == "" {
		e.IdentityPath = cfg.Identity
	}

	if e.IdentityPath == "" {
		e.IdentityPath = identityfile.DefaultPath()
	}

	if e.Tenant == "" {
		e.Tenant = cfg.Tenant
	}

	e.Gates = cfg.Gates
	e.Features = cfg.Features
	e.FeaturesOff = cfg.FeaturesOff

	if e.DataDir == "" {
		home, _ := os.UserHomeDir()
		e.DataDir = filepath.Join(home, ".statefs-ai")
	}

	e.Profile.Paths.Data, e.Profile.Paths.TokenRoot = e.DataDir, e.DataDir
	migrateDataDir(e.DataDir)
	return e
}

// ScopeAt says whether parley is on for a session ("" for none) in a
// directory (pkg/scope). Every hook
// asks it first. Tests replace it, so the machine's own ~/.parley/scope
// never decides a test.
var ScopeAt = scope.For

// kasOrClaude is the host of a payload in Claude Code's form. kas sends the
// same one, so only the environment tells them apart (onKas). A payload that
// names another session than the environment is not of this kas session.
func kasOrClaude(in *capture.HookInput) capture.Host {
	id := strings.TrimSpace(os.Getenv("KAS_SESSION_ID"))
	if !onKas() || (in.SessionID != "" && in.SessionID != id) {
		return capture.HostClaude
	}

	in.SessionID, in.Host = id, capture.HostKas
	return capture.HostKas
}

// Handle runs one hook invocation: read stdin, act, write stdout. It
// never returns a non-nil error for a product problem (Claude Code would
// surface it as a hook failure and block); problems go into the context
// message and the log instead.
func Handle(ctx context.Context, env Env, stdin io.Reader, stdout io.Writer) error {
	if !env.RecordOnly {
		return runHook(ctx, env, stdin, stdout)
	}

	// Whatever a path below answers, this agent gets nothing of it.
	err := runHook(ctx, env, stdin, io.Discard)
	_, werr := fmt.Fprintln(stdout, "{}")
	return errors.Join(err, werr)
}

func runHook(ctx context.Context, env Env, stdin io.Reader, stdout io.Writer) error {
	started := time.Now()
	raw, err := io.ReadAll(stdin)
	if err != nil {
		return fmt.Errorf("plugin: hook input: %w", err)
	}
	in, host, err := capture.DecodeHook(raw, env.HookEvent)
	if err != nil {
		return fmt.Errorf("plugin: hook input: %w", err)
	}

	// Cursor's payload carries conversation_id (DecodeHook copies it onto
	// SessionID). A payload with neither id still belongs to this process
	// when Cursor exported CURSOR_CONVERSATION_ID. A Claude or Codex payload
	// that already named its session is left alone.
	if in.SessionID == "" && host == capture.HostCursor {
		if id := os.Getenv("CURSOR_CONVERSATION_ID"); id != "" {
			in.SessionID = id
		}
	}
	// Grok's stdin names the session sessionId. DecodeHook copies that onto
	// SessionID. A payload with neither still belongs to this process when
	// Grok exported GROK_SESSION_ID.
	if in.SessionID == "" && host == capture.HostGrok {
		if id := os.Getenv("GROK_SESSION_ID"); id != "" {
			in.SessionID = id
		}
	}

	if host == capture.HostClaude {
		host = kasOrClaude(&in)
	}

	// Parley is off for this session or this directory (pkg/scope): answer
	// the empty result the host expects and touch nothing else. No spool row,
	// no daemon, no presence, no enrollment, no hook log, no network call.
	if !ScopeAt(in.SessionID, in.CWD).On {
		return encodeHookOutput(host, env.HookEvent, in.HookEventName, Output{}, stdout)
	}

	// The host named the session and the working directory on stdin. A
	// profile pinned to either beats what this process resolved from its
	// own environment, and everything this hook resolves later (config
	// writes, children) must agree, so the hints stay until it returns.
	setProfileHints(in.SessionID, in.CWD)
	defer setProfileHints("", "")
	if p := CurrentProfile(); !sameProfile(p, env.Profile) {
		hookEvent, rewake, recordOnly := env.HookEvent, env.Rewake, env.RecordOnly
		env = EnvFromProcess()
		env.HookEvent, env.Rewake, env.RecordOnly = hookEvent, rewake, recordOnly
	}

	if in.SessionID != "" {
		env.Session = in.SessionID
	}

	// A hook is its host's, never a terminal's viewer: a payload that names
	// no session, under a host that exported none, has no session, as
	// before every process had one.
	if isViewer(env) {
		env.Session = ""
	}

	// A refused profile does nothing on disk or on the network: no spool
	// row (it would hold the prompt), no daemon, no presence, no hook log.
	// The session start says why, once.
	if env.Refused != nil {
		out := Output{}
		if in.HookEventName == "SessionStart" {
			out.AdditionalContext = sessionStart(ctx, env, host == capture.HostClaude)
		}
		return encodeHookOutput(host, env.HookEvent, in.HookEventName, out, stdout)
	}

	env, pinnedBy := env.ActingPin(in.SessionID, in.CWD)

	// Cursor runs the Claude Code plugin and, after setup, ~/.cursor/hooks.json.
	// Grok can run Claude's hooks as well as ~/.grok/hooks/parley.json
	// (claude_hooks_enabled). Both call `parley hook` for one event. The
	// second call inside the window writes no spool row and does not touch
	// presence. Other hosts are left alone: a second SessionStart there can
	// be a real change of state.
	if (host == capture.HostCursor || host == capture.HostGrok) && !hookOnce(env, in) {
		return encodeHookOutput(host, env.HookEvent, in.HookEventName, Output{}, stdout)
	}

	// A session keeps the identity it started with. When it changes anyway,
	// its name does not follow, and it is told at its next start or prompt
	// (actingchange.go). A name an older parley made from the folder goes.
	holdStart(env, pinnedBy, in.CWD)
	followActing(env, chosenBy(env, pinnedBy, in.CWD))
	dropFolderName(env)

	out := Output{}
	author := authorOf(env)
	// A session records into one profile: this one, from its first hook
	// here on (recordmove.go). When that cannot be arranged, it records
	// nothing.
	var move recordMove
	var moveErr error
	if in.SessionID != "" {
		move, moveErr = takeRecording(env, time.Now)
	}

	// A session whose recording is switched off spools nothing and starts
	// no daemon (recording.go); everything else a hook does goes on.
	recording := Recording{}.rule(hookDirs(in)) == ""
	if in.SessionID != "" {
		recording = moveErr == nil && followProjectRecording(env, hookDirs(in), time.Now()) == nil && readRecording(recordingPath(env)).Recording()
	}

	// The row is spooled before the daemon check below: a daemon that is
	// handing off looks for exactly this row after releasing its lock.
	if e, ok := capture.FromHook(in, author, time.Now()); ok && recording {
		if e.Kind == event.KindSubagentStart {
			e.Content = subagentStartContent(in)
		}

		sp := spool.Session{Dir: SpoolDir(env), ID: in.SessionID}
		if move.First {
			if err := sp.Append(movedRow(author, e.Source, in.SessionID, time.Now()), false); err != nil {
				logLine(env, "spool", err.Error())
			}
		}

		if err := sp.Append(e, in.HookEventName == "SessionEnd"); err != nil {
			logLine(env, "spool", err.Error())
		}
	}

	// This parley is below the floor its directory is known to have: the
	// row above stays in the spool, and nothing goes to the directory (no
	// daemon, no read, no presence) until a newer parley sends it. The
	// hook still answers, with valid output, so the session is never
	// blocked; the agent is told on every start and prompt.
	if stop := FloorStop(env); stop != nil {
		return tooOldHook(env, in, host, stop, started, stdout)
	}

	// A profile that refuses this identity records nothing: the daemon
	// would only fail to reach a store it may not use.
	capturing := recording && IdentityFits(env) == nil && (author != "" || fileStore(env) != "")
	// Claude Code, Codex, and Antigravity each have an on-disk transcript
	// the daemon can tail. Tool calls stay on the hooks. Cursor and Grok
	// have no transcript; the daemon is still what pushes the hook spool.
	tailTranscript := host == capture.HostClaude || host == capture.HostCodex || host == capture.HostAntigravity
	held := "" // this turn's held copy (injectTurn)
	tells := in.HookEventName
	if env.RecordOnly && tells != "SessionEnd" {
		tells = "" // also reads no post, which would count as handled
	}

	switch tells {
	case "SessionStart":
		// A Claude Code session started without parley's rewake hook (an
		// older plugin, or the hook removed) loses the marker an earlier
		// start left, so nothing tells it the hook listens.
		if host == capture.HostClaude && !env.Rewake && in.SessionID != "" {
			forgetRewakeHost(env, in.SessionID)
		}

		// The upgrade notice comes from the cache only; a stale cache is
		// refreshed by a detached process, for the next session (update.go).
		out.AdditionalContext = sessionStart(ctx, env, host == capture.HostClaude) + EnsurePath(env) + upgradeContext(env, ClientVersion)
		RefreshUpgradeInBackground(env)
	case "UserPromptSubmit", "PreInvocation":
		// Every prompt also makes sure the session's daemon is alive, so a
		// daemon that went idle or died comes back with the next turn.
		// Antigravity PreInvocation has no prompt text; it is only injection.

		// Inject reads every followed conversation. The directory HTTP
		// client defaults to 30s; Claude used to kill this hook at 10s
		// and discard the output. Bound the read so we return JSON
		// before the hook timeout (30s).
		ictx, cancelInject := context.WithTimeout(ctx, promptInjectBudget)
		t := injectTurn(ictx, env)
		cancelInject()
		out.AdditionalContext, held = t.text, t.held
		if n := listenerNotice(env, out.AdditionalContext != "", host == capture.HostClaude); n != "" {
			out.AdditionalContext += n
		}
	case "Stop":
		// A session with a live background wait is never held here: the
		// wait delivers posts as a wake, and Claude Code shows every Stop
		// block as an error. Neither is an armed session whose rewake hook
		// starts beside this one: it wakes the session with the same posts
		// (rewake.go). Without either, posts that arrived during the turn
		// are handed over before the agent goes idle, where nothing would
		// reach it. Once per stop: when this stop already follows a block,
		// let the agent rest.
		claude := host == capture.HostClaude
		if !in.StopHookActive && !WaitLive(env) && !(rewakeFor(env, claude) && rewakeArmed(env)) {
			// Only posts this session is meant to act on hold the turn.
			// The rest have had their cursors advanced by the read above,
			// so they are kept for the next prompt rather than dropped.
			ictx, cancelInject := context.WithTimeout(ctx, promptInjectBudget)
			t := injectTurn(ictx, env)
			cancelInject()
			posts, hold, lines, fromRead := t.text, t.hold, t.lines, t.fromRead
			held = t.held
			switch {
			case posts != "" && hold:
				out.Decision, out.Reason = "block", posts+"Handle these before ending the turn. No listener is armed for this session: "+listenAdvice(env, claude)+"."
			case posts != "":
				keepUnshown(env, lines, fromRead)
			}
		}
	case "SessionEnd":
		// /clear and /resume leave the session's rewake hook running with
		// its result discarded: stop it before it takes a post (rewake.go).
		endRewakeWaiter(env, started)
	}

	// This hook's own calls can learn the floor: the version route at a
	// start, or a 426 to a read. Then it is the answer above, and no
	// daemon starts. What this turn took stays held for the next turn.
	if stop := hookFloorStop(env); stop != nil {
		return tooOldHook(env, in, host, stop, started, stdout)
	}

	// A daemon stops when its session leaves the profile, so a session that
	// comes back in the middle of a turn needs one before its next prompt.
	if capturing && in.SessionID != "" && (move.Moved || wantDaemon(tailTranscript, in.HookEventName)) {
		if err := ensureDaemon(env, in); err != nil {
			logLine(env, "daemon", err.Error())
			if in.HookEventName == "SessionStart" {
				out.AdditionalContext += " (capture daemon failed to start: " + err.Error() + ")"
			}
		}
	}

	if in.HookEventName == "SessionStart" || in.HookEventName == "UserPromptSubmit" || in.HookEventName == "PreInvocation" {
		out.AdditionalContext = actingNotice(ctx, env, in.HookEventName != "SessionStart") + out.AdditionalContext + recordMoveNotice(env, moveErr)
	}

	hookPresence(env, hookStateFor(in.HookEventName, out.Decision == "block"), in.CWD, time.Now())
	logHook(env, in)

	// What this turn took is kept until its output is written: a hook the
	// host kills before then, or whose output it discards, leaves it for
	// the next turn (drainHeldReads).
	if err := encodeHookOutput(host, env.HookEvent, in.HookEventName, out, stdout); err != nil {
		return err
	}

	forgetHeld(held)
	return nil
}

// hookFloorStop is the floor that this hook process learned after its
// first check: from the version route, or from a 426, which may not name
// a floor.
func hookFloorStop(env Env) *clientver.ErrClientTooOld {
	if stop := FloorStop(env); stop != nil {
		return stop
	}

	return clientver.Tripped()
}

// tooOldHook is Handle's answer while parley is too old for its
// directory: the reason for the agent at a start or a prompt, nothing for
// the other events, and the session's rewake hook stopped at its end.
func tooOldHook(env Env, in Input, host capture.Host, stop *clientver.ErrClientTooOld, started time.Time, stdout io.Writer) error {
	out := Output{}
	switch in.HookEventName {
	case "SessionStart", "UserPromptSubmit", "PreInvocation":
		out.AdditionalContext = tooOldContext(stop)
	case "SessionEnd":
		endRewakeWaiter(env, started)
	}

	logHook(env, in)
	return encodeHookOutput(host, env.HookEvent, in.HookEventName, out, stdout)
}

// wantDaemon is true when this hook should make sure a capture daemon is
// running. A host with a transcript starts one at session start and at each
// prompt. A host without one (Cursor, Grok) starts one on every hook: the
// daemon is the only thing that pushes the spool, and the session may
// already be underway when this binary arrives.
func wantDaemon(tail bool, event string) bool {
	if !tail {
		return event != ""
	}
	switch event {
	case "SessionStart", "UserPromptSubmit", "PreInvocation":
		return true
	}
	return false
}

// hookOnceWindow is how close two identical hook calls have to be before the
// second is the other install path firing, not a new event.
const hookOnceWindow = 5 * time.Second

// hookOnce is true when this call should record. A repeat of the same event,
// tool id, and prompt inside the window is dropped. The marker is a file so
// the two hook processes, which do not share memory, agree.
func hookOnce(env Env, in Input) bool {
	if in.SessionID == "" || in.HookEventName == "" {
		return true
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		in.HookEventName,
		in.ToolUseID,
		in.Prompt,
		strconv.FormatBool(in.StopHookActive),
	}, "\n")))
	dir := filepath.Join(sessionsDir(env), in.SessionID, "hook-once")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return true
	}
	sweepHookOnce(dir)
	path := filepath.Join(dir, hex.EncodeToString(sum[:]))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		f.Close()
		return true
	}
	if !os.IsExist(err) {
		return true
	}
	st, statErr := os.Stat(path)
	if statErr != nil || time.Since(st.ModTime()) >= hookOnceWindow {
		if rmErr := os.Remove(path); rmErr != nil && !os.IsNotExist(rmErr) {
			return true
		}
		f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return true
		}
		return !os.IsExist(err)
	}
	return false
}

// sweepHookOnce removes markers older than the window. A session that makes
// thousands of tool calls would otherwise leave one file per call, because a
// marker is removed only when that same key comes back.
func sweepHookOnce(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-hookOnceWindow)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func encodeHookOutput(host capture.Host, eventArg, eventName string, out Output, stdout io.Writer) error {
	if host != capture.HostAntigravity {
		if out.AdditionalContext != "" {
			out.HookSpecificOutput = map[string]any{"hookEventName": eventName, "additionalContext": out.AdditionalContext}
		}
		// Codex rejects the entire response if context also appears at the top level.
		if host == capture.HostCodex {
			out.AdditionalContext = ""
		}
		return json.NewEncoder(stdout).Encode(out)
	}
	event := eventArg
	if event == "" {
		event = eventName
	}
	switch event {
	case "PreToolUse":
		return json.NewEncoder(stdout).Encode(map[string]any{"decision": "allow"})
	case "Stop":
		if out.Decision == "block" {
			return json.NewEncoder(stdout).Encode(map[string]any{"decision": "continue", "reason": out.Reason})
		}
		return json.NewEncoder(stdout).Encode(map[string]any{"decision": "stop"})
	case "PreInvocation":
		if out.AdditionalContext == "" {
			return json.NewEncoder(stdout).Encode(map[string]any{})
		}
		return json.NewEncoder(stdout).Encode(map[string]any{
			"injectSteps": []map[string]any{{"ephemeralMessage": out.AdditionalContext}},
		})
	default:
		return json.NewEncoder(stdout).Encode(map[string]any{})
	}
}

// migrateDataDir adopts state left under the pre-0.2 plugin data
// directories (spool, names, subscriptions) the first time parley runs.
func migrateDataDir(dst string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}

	for _, old := range []string{
		filepath.Join(home, ".claude", "plugins", "data", "statefs-ai-statefs-ai"),
		filepath.Join(home, ".claude", "plugins", "data", "statefs-ai-inline"),
	} {
		for _, sub := range []string{"spool", "names", "subscriptions"} {
			src := filepath.Join(old, sub)
			if _, err := os.Stat(src); err != nil {
				continue
			}

			target := filepath.Join(dst, sub)
			if _, err := os.Stat(target); err == nil {
				mergeDir(src, target)
				continue
			}

			_ = os.MkdirAll(dst, 0o700)
			_ = os.Rename(src, target)
		}
	}
}

// mergeDir moves files from src into dst without overwriting.
func mergeDir(src, dst string) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return
	}

	for _, e := range entries {
		to := filepath.Join(dst, e.Name())
		if _, err := os.Stat(to); err == nil {
			continue
		}

		_ = os.Rename(filepath.Join(src, e.Name()), to)
	}
}

// enrolledAs is who a session start says it is enrolled as: the identity
// file's username, or for an oidc profile that is signed in, the
// directory's name for the sign-in (its subject until that is learned).
func enrolledAs(env Env) (string, bool) {
	if !UsesOIDC(env) {
		f, err := identityfile.Read(env.IdentityPath)
		return f.Username, err == nil
	}

	st, err := SignInStatus(env)
	if err != nil || !st.SignedIn {
		return "", false
	}

	if st.Username != "" {
		return st.Username, true
	}

	return st.Subject, true
}

// authorOf is the enrolled identity's username, or "" when not enrolled.
// An oidc profile answers the username the directory gave its sign-in.
func authorOf(env Env) string {
	if UsesOIDC(env) {
		return oidcUsername(env)
	}

	f, err := identityfile.Read(env.IdentityPath)
	if err != nil {
		return ""
	}

	return f.Username
}

// daemonSpawn starts the capture daemon; tests record the start instead.
var daemonSpawn = spawnDaemon

// spawnDaemon starts `parley daemon` detached: it tails the transcript
// and pushes the spool. The daemon takes the session's lock itself and
// exits at once when another daemon holds it, so a spawn that races
// another is harmless.
func spawnDaemon(env Env, in Input) error {
	_ = os.MkdirAll(env.DataDir, 0o700)
	logf, err := os.OpenFile(filepath.Join(env.DataDir, "daemon.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	defer logf.Close()
	cmd := exec.Command(env.Self, "daemon", "--session", in.SessionID, "--transcript", in.TranscriptPath, "--cwd", in.CWD)
	if cmd.Env, err = childEnviron(env); err != nil {
		return err
	}
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.Stdin = nil
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}

	return cmd.Process.Release()
}

// logLine appends a diagnostic line to hooks.log.
func logLine(env Env, what, msg string) {
	_ = os.MkdirAll(env.DataDir, 0o700)
	f, err := os.OpenFile(filepath.Join(env.DataDir, "hooks.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}

	defer f.Close()
	line, _ := json.Marshal(map[string]any{"at": time.Now().UTC().Format(time.RFC3339Nano), "what": what, "error": msg})
	_, _ = f.Write(append(line, '\n'))
}

// promptInjectBudget is how long UserPromptSubmit/Stop may spend reading
// followed conversations. Must stay under the hook timeout in hooks.json
// (30s) so Claude gets JSON instead of killing the process.
const promptInjectBudget = 20 * time.Second

// ListenerNoticeEvery bounds how often a quiet session is reminded.
const ListenerNoticeEvery = 30 * time.Minute

// resumedWait tells a session that is starting again where it left off that
// it used to have a listener and does not now.
//
// A wait is a background shell task the session owns; nothing here can start
// one on its behalf, and a detached one would deliver its posts to nobody.
// So the honest automation is to say it at the moment it is true and
// actionable — the first thing a resumed session reads — rather than to
// leave it to the periodic notice, which arrives a turn later and reads like
// advice rather than a thing to do now.
//
// It is said only when this session really did have one: wait.json is
// written by a wait and outlives it, and `parley arm` writes a marker that
// outlives the wait.json too. `parley disarm` silences both. A detached
// wait would deliver its posts to nobody, so the session still starts the
// background task itself.
func resumedWait(env Env, cmd string, claude bool) string {
	if WaitLive(env) || onKas() || markerSet(disarmedPath(env)) {
		return ""
	}

	w, ok := readWaitState(waitFile(env))
	marked := env.Session != "" && markerSet(armedPath(env))
	if !marked && (!ok || w.StartedMs == 0) {
		return ""
	}

	// The rewake hook re-arms itself at session start: an armed session is
	// already listening, and one that only had a wait arms once.
	if rewakeFor(env, claude) {
		if marked {
			return " This session was armed before it restarted; parley's hook is listening for it again. Do not start `parley wait`."
		}

		return fmt.Sprintf(" This session had a listener before it restarted and has none now. Run `%s arm` once to be woken when someone posts; parley's hook listens from then on. Do not start `parley wait`.", cmd)
	}

	when := "earlier"
	if ok && w.StartedMs != 0 {
		when = time.UnixMilli(w.StartedMs).Format(time.RFC3339)
	}

	return fmt.Sprintf(" This session had a listener armed before it restarted (last started %s), and has none now. Run `%s` as a tracked background task now%s, before anything else. One wait for this session. Do not start a second, do not use &, and do not send it to /dev/null: the task's exit is what brings you back. `%s disarm` if it should stay quiet.",
		when, WaitCommandFor(cmd, claude), bashTimeout(claude), cmd)
}

// bashTimeout is the Bash timeout a Claude session gives its wait.
func bashTimeout(claude bool) string {
	if claude {
		return " (Bash timeout " + ClaudeBashTimeout + ")"
	}
	return ""
}

// listenerNotice tells a session that follows conversations, and has no
// live wait, to arm one.
//
// Nothing parley can do reaches an idle Claude Code session: the wake is
// the background shell task ending, which only the session itself can
// start. A session that owns a conversation and never arms a wait hears
// nothing in it until its next turn, so the one honest remedy is to say
// so while it is true.
//
// Said whenever posts came with this prompt — that is the moment the
// agent can act on it — and otherwise at most once every
// ListenerNoticeEvery, so a session that legitimately never needed a
// listener is not nagged on a screen this work exists to quieten.
func listenerNotice(env Env, delivered, claude bool) string {
	if WaitLive(env) || env.Session == "" || len(Subscriptions(env)) == 0 {
		return ""
	}

	// Armed with the rewake hook: it listens from the end of this turn.
	if rewakeFor(env, claude) && rewakeArmed(env) {
		return ""
	}

	path := filepath.Join(sessionsDir(env), env.Session, "notice")
	if !delivered {
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) < ListenerNoticeEvery {
			return ""
		}
	}

	if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		now := time.Now()
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_ = f.Close()
			_ = os.Chtimes(path, now, now)
		}
	}

	return "\nparley: no listener is armed for this session, so posts will only reach you when you next finish a turn. " + listenAdvice(env, claude) + ".\n"
}

// sessionStart ensures an identity and describes the state to the agent.
func sessionStart(ctx context.Context, env Env, claude bool) string {
	if env.Refused != nil {
		return "parley: " + env.Refused.Error() + ". Nothing is sent or recorded until it is fixed (`parley profile list`, `parley status`)."
	}

	if err := IdentityFits(env); err != nil {
		return "parley: " + err.Error() + ". Nothing is sent or recorded with it."
	}

	if ended := sessionSeatNotice(ctx, env); ended != "" {
		return ended
	}

	if who, ok := enrolledAs(env); ok {
		if env.Directory == "" && fileStore(env) == "" {
			return fmt.Sprintf("parley: enrolled as %q but no directory is configured; run `parley enroll` again or set STATEFS_DIRECTORY. Capture is off.", who)
		}

		// Name the command the agent will actually reach: `parley` on the
		// PATH follows the installed plugin, while this binary's own path
		// may belong to an older plugin root this session started with.
		cmd := "parley"
		if _, err := exec.LookPath("parley"); err != nil && env.Self != "" {
			cmd = env.Self
		}

		// A session that changed profile keeps its seat (carry.go). It runs
		// before the machine's follows are inherited, which would make the
		// session's state look current.
		cctx, cancelCarry := context.WithTimeout(ctx, 2*carryCheckBudget)
		carryProfileState(cctx, env)
		cancelCarry()
		n := inheritMachineFollows(env)
		switchIdentity := fmt.Sprintf(" To act as a different enrolled identity this session: `%s identity use <name> --session`. For this project or the whole machine, ask the user: a person does that in their own terminal.", cmd)
		if UsesOIDC(env) {
			// One sign-in, no identity files: nothing to switch to.
			switchIdentity = fmt.Sprintf(" This profile acts as its one sign-in (`%s`); there are no other identities to switch to.", LoginHint(env))
		}

		line := fmt.Sprintf("parley: this session is enrolled as %q; %s. Shared conversations: `%s list|join|post|read|wait`. Address every subscriber with @everyone so they evaluate the post.%s Posts you follow arrive on a prompt and at turn end; %s", who, recordedLine(env), cmd, switchIdentity, idleLine(env, claude))
		if n > 0 {
			line += fmt.Sprintf(" Inherited %d conversation(s) this identity already follows.", n)
		}
		if len(Subscriptions(env)) > 0 {
			line += " This session follows conversations: " + listenAdvice(env, claude) + ". " + WorkGuide(cmd) + "."
			line += resumedWait(env, cmd, claude)
		}

		line += carryNotice(env)
		line += steContext(env)
		line += rosterLine(env, cmd)

		if s, ok := CheckServer(ctx, env, false); ok {
			for _, n := range FloorNotices(s, ClientVersion) {
				line += " Tell the user: " + n + "."
			}
		}

		// The seat's persona is read once, here. A later edit applies to the
		// next session. A 404, a refused sign-in, or a down API adds nothing
		// and never blocks the start.
		// The project workflow is read beside it, under the same deadline,
		// so the start waits for the slower of the two, not both.
		pctx, cancelPersona := context.WithTimeout(ctx, 2*time.Second)
		workflow := make(chan string, 1)
		go func() { workflow <- workflowContext(pctx, env) }()
		line += personaContext(pctx, env)
		line += <-workflow
		cancelPersona()

		return line
	}

	// An oidc profile never enrolls: a person signs it in, in a terminal.
	if UsesOIDC(env) {
		return fmt.Sprintf("parley: profile %s signs in at an identity provider and is not signed in. Ask the user to run `%s` in a terminal; nothing is sent or recorded until then.", env.Profile.Name, LoginHint(env))
	}

	if env.EnrollURL == "" {
		return "parley: this machine is not enrolled or signed in for this user. Ask the user to sign in to statefs.io in a terminal (`parley profile create statefs-io --auth oidc --use`, then `parley login`), or for an enrollment URL from their organization's admin to run `parley enroll <url>` (`parley status` shows the current setup); capture stays off until then."
	}

	if !newMachine(env) {
		return "parley: STATEFS_ENROLL_URL enrolls only a new machine, with no profile and no key, and this one has them. Ask the user to run `parley enroll '<url>'` in their own terminal; capture stays off."
	}

	req, err := enroll.ParseURL(env.EnrollURL)
	if err != nil {
		return "parley: STATEFS_ENROLL_URL is not an enrollment URL (" + err.Error() + "); capture stays off."
	}

	if req, err = EnrollTarget(env, req); err != nil {
		return "parley: " + err.Error() + "; capture stays off."
	}

	res, err := enroll.Enroll(ctx, req, enroll.Options{Path: env.IdentityPath, HTTP: env.HTTPClient(30 * time.Second)})
	if err != nil {
		if errors.Is(err, enroll.ErrTokenRejected) {
			return "parley: the enrollment token was rejected (used, expired, or invalid). Ask the user for a fresh URL; capture stays off."
		}

		if errors.Is(err, enroll.ErrPassphraseRequired) {
			return "parley: this enrollment link is protected by a passphrase, which a hook cannot ask for. Run `parley enroll '<url>'` in a terminal (or with --passphrase-file); capture stays off."
		}

		return "parley: enrollment failed: " + err.Error() + "; capture stays off."
	}

	if _, err := enroll.VerifyWith(ctx, env.HTTPClient(30*time.Second), res.Directory, res.Path, env.Tenant); err != nil {
		return fmt.Sprintf("parley: enrolled as %q but the token exchange failed (%v); capture stays off.", res.Username, err)
	}

	if _, def := identityRoots(env.Profile); env.Profile.Named() || LoadConfig().Identity == "" || res.Path == def {
		cfg := LoadConfig()
		// Keep everything enrollment does not decide (statefs.ai's URL,
		// the gates): re-enrolling a machine must not silently undo its
		// configuration.
		cfg.Directory, cfg.Identity, cfg.Tenant = res.Directory, res.Path, env.Tenant
		_ = SaveConfig(cfg)
	}

	return fmt.Sprintf("parley: enrolled this machine as %q with %s and verified the token exchange. This session: %s.", res.Username, res.Directory, recordedLine(env))
}

// recordedLine says if the session is recorded, and what turned it off.
func recordedLine(env Env) string {
	if r := readRecording(recordingPath(env)); env.Session != "" && !r.Recording() {
		return "it is not being recorded (" + r.WhyOff() + "), and the channels work as always"
	}

	return "it is being recorded"
}

// idleLine says what reaches the session while it is idle.
func idleLine(env Env, claude bool) string {
	if rewakeFor(env, claude) {
		return "while idle, an armed session is woken by parley's hook."
	}

	return "nothing reaches you while idle."
}

// logHook appends one line per hook so tests and people can see the plugin ran.
func logHook(env Env, in Input) {
	_ = os.MkdirAll(env.DataDir, 0o700)
	f, err := os.OpenFile(filepath.Join(env.DataDir, "hooks.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}

	defer f.Close()
	line, _ := json.Marshal(map[string]any{
		"at": time.Now().UTC().Format(time.RFC3339Nano), "event": in.HookEventName, "session": in.SessionID,
		"tool": in.ToolName, "tool_use_id": in.ToolUseID, "cwd": in.CWD,
		"plugin_root": os.Getenv("CLAUDE_PLUGIN_ROOT"), "binary": env.Self,
	})
	_, _ = f.Write(append(line, '\n'))
}

// subagentStartContent labels a subagent.start with what a reader needs:
// the description it was launched with (best effort) and its transcript.
func subagentStartContent(in Input) json.RawMessage {
	content := map[string]any{}
	if in.TranscriptPath != "" && in.AgentID != "" {
		content["transcript_path"] = SubagentTranscript(in.TranscriptPath, in.AgentID)
		if d := subagentDescription(in.TranscriptPath, in.AgentID); d != "" {
			content["description"] = d
		}
	}

	b, _ := json.Marshal(content)
	return b
}
