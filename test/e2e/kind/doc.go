// Command kind is parley's end-to-end harness against the open-source
// statefs running on a local kind cluster. Nothing it starts reaches
// statefs.io or statefs.ai.
//
// In plain words: it brings up (or reuses) a kind demo of statefs,
// builds parley from this checkout into a temp directory, enrols three
// throwaway identities (alice, bob, carol) in the demo tenant, and drives
// the real binary through the core flows: create, post, join, read, wait
// and wake (and that the doorbell rang it), what wakes a session and a
// terminal, leave, grants, kills of a wait while idle and mid-delivery,
// and ordering under concurrent posts. Each scenario prints one PASS,
// FAIL, SKIP or XFAIL line; the last line is PASS only when nothing
// failed. A skip that is not expected for the mode fails the run
// (-strict, on by default), and a known parley defect prints XFAIL with
// its file:line until it is fixed (then XPASS fails the run, so the entry
// goes with the fix).
//
//	make e2e-kind                          # env recipe (works today)
//	make e2e-kind MODE=profile PARLEY_REPO=<core/profiles checkout>
//	make e2e-kind MODE=profile AUTH=oidc
//	STATEFS_SRC=/path/to/statefs make e2e-kind
//
// # Isolation
//
// Every parley process runs under `env -i` with a throwaway HOME and its
// own config, data directory and identity file (the survey's env recipe:
// STATEFS_AI_CONFIG, STATEFS_AI_DATA, STATEFS_DIRECTORY, STATEFS_TENANT,
// STATEFS_KEY_FILE, and STATEFS_AI_APP pointed at a dead loopback port so
// presence goes nowhere). The real ~/.statefs-ai, ~/.statefs and ~/.parley
// are only ever listed (names, sizes, mtimes), never read or written.
//
// The isolation is enforced, not only asked for: every parley runs inside a
// sandbox (sandbox.go). On macOS that is sandbox-exec allowing outbound
// network to loopback only, denying reads and writes in the three real
// directories and writes anywhere in the real HOME; on Linux, a user,
// network and mount namespace with only loopback, the trap bridged in over
// a unix socket, and an empty tmpfs over each real directory. The sandbox
// scenario probes it from inside: a connect to 192.0.2.1 is denied (EPERM)
// rather than merely unreachable, and a write to a guarded path never
// lands. The Linux path has not been run where this was written.
//
// # Name resolution and the egress trap
//
// The demo serves http://directory.statefs.localhost:<port> and each
// member at <pod>.statefs.localhost:<port>. Neither Go resolver on macOS
// resolves *.localhost subdomains (the pure-Go one even asks the upstream
// DNS server), and editing /etc/hosts is off the table. So the harness
// runs a forward HTTP proxy on 127.0.0.1 and hands it to parley as
// HTTP_PROXY/HTTPS_PROXY. Go's transport sends a proxied request to the
// proxy without resolving the target host, so:
//
//   - a request for any *.statefs.localhost:<port> host is forwarded to the
//     kind ingress at 127.0.0.1:<port> with its Host header intact;
//   - every other request, and every CONNECT (HTTPS), is refused with 403
//     and recorded. The isolation scenario asserts that list is empty.
//
// Go never proxies a literal loopback address, which is why STATEFS_AI_APP
// at http://127.0.0.1:9 goes straight to a closed port. A control scenario
// first unsets STATEFS_AI_APP and asserts nothing reaches the trap
// (statefs.ai has no default), then sets it to https://app.statefs.ai and
// asserts the trap does see (and refuse) the presence sign-in: proof that
// the trap is in the path.
//
// # Modes
//
// -mode env is the recipe above. -mode profile creates one parley profile
// per identity (`parley profile create <name> --directory ... --tenant ...
// --network loopback`) and runs every scenario under PARLEY_HOME and
// PARLEY_PROFILE instead of the STATEFS_* variables; when this parley has
// no `profile` command the run says so and stops with NOT RUN.
//
// -auth oidc (with -mode profile) creates each profile with `--auth oidc
// --issuer http://idp.statefs.localhost:<port> --client-id parley --flow
// device` and replaces the enrollments with `parley login`: the harness
// reads the user code the command prints and approves it on the mock
// IdP's /device page, through the trap, as the actor's name, and the
// directory seats the sign-in on first sight as demo.<name> (oidc.go).
// That is the scope-seated model, with a mock provider that signs anyone
// in by username. A statefs whose demo has accounts (RFC-0031: registered
// users with passwords, sign-in as an account with no seat) is covered by
// test/e2e/accounts (make e2e-accounts) instead.
// Every scenario then runs as those seats. Its own scenarios:
//
//   - login-alice, login-bob, login-carol: the device flow, whoami, auth status;
//   - enroll-refused: `parley enroll` in an oidc profile refuses and sends nothing;
//   - oidc-refresh: a wait outlives the id_token it started with (the demo
//     this harness brings up gives two-minute id_tokens), the sign-in is
//     refreshed under it, and the posts after it arrive once each, in order;
//   - oidc-logout: a logout from another process ends a running wait with
//     exit 3 and a line saying to sign in; tokens/oidc.json,
//     data/oidc-seat.json and data/cache are gone; a command exits 3,
//     `parley auth id-token` exits 3 without a request to the provider,
//     and signing in again gives the same seat back, grants intact;
//   - oidc-switch: the profile signed in as another person under a running
//     wait stops that wait with a line saying so, and the next command
//     acts as the new person.
//
// Every mode also drives the Claude Code rewake hook (rewake.go), without
// a Claude session: `parley hook rewake` started as Claude Code starts it.
//
//   - rewake-hook: the hook starts `parley listen`, and a post wakes it
//     (exit 2, the post once on stderr); the next hook gets only the next
//     post; SIGTERM exits 0 quietly; parley's SessionEnd hook stops a
//     running hook, and the post after it goes to the resumed session's
//     next hook, once. SessionEnd runs twice: outside sandbox-exec (the
//     SIGTERM path, which needs the setuid ps) and inside it, where ps
//     cannot run and the ended marker alone must stop the hook;
//   - rewake-kill-taken: the hook is killed outright after it took its
//     wake, blocked writing it; the next hook adopts it and delivers once;
//   - rewake-clear-window: /clear with no resume while a post is in
//     flight: the hook is held still (SIGSTOP) while the listener hands it
//     a post, the session ends, and the hook hands the copy to the
//     terminal, which prints it once; a resume delivers nothing extra.
//
// The isolation scenarios (egress, trap-control, unproxied, fence,
// real-home, throwaway-home) run unchanged in every mode and auth.
//
// The cluster is left up after a run so it can be re-run; `make down
// NAME=parley-e2e` in the statefs checkout deletes it. kubectl is never
// called: the harness talks only HTTP to the demo's ingress.
package main
