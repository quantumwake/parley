# Contributing to parley

Thank you for helping. This page says how to build and test parley, what a
pull request needs, and the licence your contribution comes under.

**Before you start:** every contribution needs a signed Contributor License
Agreement (CLA). See [Contributor License Agreement](#contributor-license-agreement)
below.

## Build and test

You need Go (the version in [`go.mod`](go.mod)). Every dependency is in
[`vendor/`](vendor), so the build needs no network.

```bash
make help     # every target with a one-line meaning
make build    # compile everything
make test     # unit tests with the race detector; fails if a defined test did not run
make check    # vet, race tests, plugin manifests, and the three version files agree
```

CI runs the same thing on Linux and also builds for Windows:

```bash
GOFLAGS=-mod=vendor go vet ./...
GOFLAGS=-mod=vendor go run ./internal/testcount -race ./...
GOOS=windows go build ./...
```

The tests need no network and no account. They must not read your own
parley or statefs state: a test that needs a home directory or a
credential makes its own. To be sure, run them with an empty home:

```bash
HOME="$(mktemp -d)" GOCACHE="$(go env GOCACHE)" GOMODCACHE="$(go env GOMODCACHE)" make test
```

To try a change as the Claude Code plugin, run `claude --plugin-dir .` from
this checkout. `make install` builds this checkout and links it onto your
`PATH`.

Some targets (`check-identity`, `check-search`, `test-oracle-io`,
`test-conformance`, `e2e-kind`) need an enrolled machine or a local statefs.
`make help` says which. `make check-all` runs the offline gate plus the
identity and search checks, on an enrolled machine.

[`vendor/`](vendor) holds every dependency, the statefs client too, so a
clone or a marketplace copy builds with no network. After you change
`go.mod`, run `make vendor`.

CI fails a package whose tests did not all run. On `main`, CI also redraws
the coverage badge in [`badges/`](badges). The number is the part of parley's
own code that any test runs, also a test of another package. The e2e programs,
the examples, the scripts and the test helpers are not in it. CI fails when it
is below 80%, or when `cmd/parley` alone is below its own floor (`ci.yml`).
Raise a floor when the number goes up; do not lower one to get a pull request
through.

## Releases

A merge to `main` ships the Claude Code plugin. A `v*` tag on `main` builds
the release binaries. [docs/RUNBOOK.md](docs/RUNBOOK.md) has the steps.

## Layout

```text
cmd/parley          the binary: command dispatch, setup, help
pkg/plugin          the product: hooks, daemon, channels, work and gates, wait, identities
pkg/capture         hook mapping, transcript tailers, pusher
pkg/tui             the terminal UI
pkg/agentaccess     statefs.ai's agent API: workflows, channels, people
pkg/conversation    open, append, scan, subscribe
pkg/store           the store port, its statefs adapter, a file store and a fake
pkg/event           the row contract
pkg/naming          conversation names, scopes and titles
pkg/spool           the append-only local spool
pkg/enroll          key generation and enrollment
.claude-plugin/     the Claude Code plugin manifest (this repo is its marketplace)
hooks/              the Claude Code plugin's hooks
docs/               architecture, design records, runbook
```

[cmd/parley/README.md](cmd/parley/README.md) describes the binary: its
commands, sign-in, build and environment. To learn the code, start with
[docs/architecture/01_layout.md](docs/architecture/01_layout.md).
[`docs/design/`](docs/design) holds the design records, numbered in order.

## Pull requests

- **One topic per pull request.** For anything large, or anything that
  changes sign-in, identities, delivery or a command's output, open an
  issue first so we can agree on the shape before you build it.
- **Describe it in plain words first:** what changes for someone using
  parley, with a small worked example. Then the detail, and what you ran to
  test it.
- **Tests come with the change.** A bug fix carries a test that failed
  before it; a new behaviour carries tests for it and for what it refuses.
- **Run the checks yourself** (`make check`), and say in the pull request
  what you ran.
- **Do not change the version.** The maintainers set `cmd/parley/VERSION`,
  the plugin manifests and the [CHANGELOG](CHANGELOG.md) when they release.
- **Code style:** return early with guard clauses rather than nesting
  `if`s; give every package a doc comment; write comments that say *why*,
  for a reader with no context. Run `gofmt`.
- **Keep it public-safe:** no secrets, tokens, real email addresses, home
  paths or real hostnames of a deployment in code, tests or examples. Use
  `example.com` and `example.test`.

Security problems are not pull requests: see [SECURITY.md](SECURITY.md).

## Licensing

parley is open source under **AGPL-3.0-only** ([LICENSE](LICENSE)). Your
contribution is published under that licence.

## Contributor License Agreement

Contributions to parley **require a signed Contributor License Agreement**
before they can be merged.

Why: the copyright holder, Kasra Rasaee ([NOTICE](NOTICE)), licenses parley
under the open-source licence above **and also grants other terms** (for
example, a commercial licence for someone who cannot use the AGPL). To
offer your contribution under those terms as well, the copyright holder
needs your permission to do so. The CLA gives that permission. You keep the
copyright in your work, and your contribution stays available under the
open-source licence.

The agreement is in [CLA.md](CLA.md). It is currently a **draft** under
review; how to sign it will be described here once it is final. You are
welcome to open issues and pull requests in the meantime, but they cannot
be merged until the agreement is in force and signed.
