// Package ext is parley's extension protocol: the one contract between
// the core and everything that is not the core.
//
// # Why it exists
//
// parley's core is identity, join, post, read and wait/wake over a statefs
// directory. Work claims, objectives, personas, presence, people search and
// delivery workflows are features of one product (statefs.ai), not of the
// core, but today they are compiled into the core's own functions. This
// package is the seam they move behind: the core calls a small set of
// ports, and each port answers with a built-in default (its null
// implementation) unless an enabled extension fills it.
//
// # One protocol, two transports
//
// An extension is a value of the Extension interface. The same interface
// is served two ways:
//
//   - In process: a Go value registered directly with a Host. Bundled
//     extensions and single-binary builds (a small main that imports the
//     core as a library and registers its own extensions, the way Caddy
//     modules are built in) need no fork and no plugin package.
//   - Out of process: package ext/stdio starts an executable and speaks
//     JSON-RPC 2.0 to it over stdin/stdout, one JSON object per line.
//     Package ext/sdk is the extension author's side of that wire: it
//     serves any Extension over stdio, so one Go type can be compiled in
//     or shipped as its own binary unchanged.
//
// The Host does not know which transport it is talking to. Deadlines, the
// bounded notification queue, crash handling and null fallbacks live here,
// in one place, so both transports behave identically; the conformance
// suite in ext/stdio runs one table against both to prove it.
//
// # Rules the Host enforces
//
//   - Nothing is routed that the extension did not declare in its
//     handshake manifest: a port, verb, tool, kind or hook it did not name
//     is never called on it.
//   - Every call has a deadline. A call that misses it, fails, or meets a
//     stopped extension gets the port's null answer; the core never waits
//     longer than the deadline and never fails because an extension did.
//   - Notifications (presence, the wait_round hook) are fire and forget,
//     through a bounded queue per extension that drops, and counts, when
//     the extension falls behind. The wait loop never blocks on them.
//   - An extension that crashes (exits, panics in process, or writes a
//     malformed frame), or keeps missing its deadlines (MaxTimeouts in a
//     row, or MaxStuck calls still running), is marked down for the rest
//     of the process: there is no restart (owner decision for version 1).
//     Its ports fall back to null, one warning goes to the Host's log
//     (never to the user's terminal), and Options.OnDown is told.
//   - Close delivers the notifications already queued (a hook's one
//     presence event is sent just before parley exits), within
//     FlushTimeout, closing every extension in parallel.
//   - Nothing secret crosses to an extension. The handshake carries the
//     profile name and directory URL; tokens flow from an extension (the
//     auth.token port), never to it.
//
// The wire contract, with every message and error code, is PROTOCOL.md
// next to this file.
package ext
