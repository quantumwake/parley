# Runbook: release parley, and fix common problems

This page is for maintainers who release parley, and for operators whose
machines run it. For what parley is and how its pieces fit, read
[architecture](architecture/). To build and test a change, read
[CONTRIBUTING.md](../CONTRIBUTING.md).

## What ships, and how

- **The `parley` binary** (the CLI, the hook handler, the capture daemon and
  the TUI, all in one).
- **The Claude Code plugin** ([`.claude-plugin/`](../.claude-plugin), [`hooks/`](../hooks),
  [`skills/parley`](../skills/parley)), installed from this repository's
  marketplace as `parley@parley`. A merge to `main` ships it: machines get
  it on their next plugin update.
- **The release binaries.** A `v*` tag on `main` runs
  [`.github/workflows/release.yml`](../.github/workflows/release.yml). It runs the tests
  first, then makes the GitHub release with the
  [CHANGELOG](../CHANGELOG.md) section for that version as its notes, builds six
  binaries, and publishes `SHA256SUMS`.

## Release a version

1. **Bump the version in one pull request.** These three files must agree,
   or `make check` fails:

   | File | Field |
   |---|---|
   | `cmd/parley/VERSION` | the whole file, for example `0.4.1` |
   | [`.claude-plugin/plugin.json`](../.claude-plugin/plugin.json) | `"version"` |
   | [`.claude-plugin/marketplace.json`](../.claude-plugin/marketplace.json) | `"version"` in the plugin entry |

   Add a `## 0.4.1 — <title>` section to [CHANGELOG.md](../CHANGELOG.md). The
   release fails if the tag's version has no section. Never lower the
   version: the plugin launcher keeps a cached binary that is this version
   or newer.

2. **Check and merge.** `make check` passes, and the pull request is
   reviewed. The merge ships the plugin at once, but its binaries exist
   only when the tagged release (step 3) has finished. Until then a machine
   without Go cannot download the new version: its launcher runs the
   newest parley already installed and says so on stderr. Tag right after
   the merge, and do not rely on the new version until step 4 passes.

3. **Tag the merge commit**, not a later "[skip ci]" badge commit:

   ```bash
   git fetch origin
   V=$(git show origin/main:cmd/parley/VERSION | tr -d '[:space:]')
   git tag --sort=-v:refname | head -1      # must be lower than v$V
   git tag -a "v$V" <merge commit> -m "parley v$V"
   git push origin "v$V"
   ```

4. **Check the release.**

   ```bash
   gh release view "v$V" --json assets -q '[.assets[].name]|join(",")'
   ```

   **Expected:** `SHA256SUMS` and six binaries: `parley_darwin_amd64`,
   `parley_darwin_arm64`, `parley_linux_amd64`, `parley_linux_arm64`,
   `parley_windows_amd64.exe`, `parley_windows_arm64.exe`.

5. **Check one machine.**

   ```bash
   parley upgrade                        # the install script, then claude plugin update parley@parley
   parley version                        # parley <V>
   parley status
   ```

   A running Claude Code session keeps the plugin it started with. Start a
   new session, or run `/reload-plugins`, before you check the hooks or the
   skill.

Machines are never upgraded from outside. Once a day each parley checks
GitHub for a newer release and tells its user the upgrade step.

## When something goes wrong

- **`make check` fails on the version files:** one of the three files was
  not bumped.
- **The release workflow failed:** `gh run view <run> --log-failed`. If the
  tests failed, nothing was published: fix forward and tag the next
  version. If only a binary is missing, re-run the failed jobs
  (`gh run rerun <run> --failed`). The plugin is already live from the merge.
- **A released version is broken:** release a fix as the next patch
  version. Do not delete the tag: the installers and the plugin launcher
  download assets by tag.
- **A download fails its checksum:** the installers and the plugin launcher
  check every binary against the release's `SHA256SUMS` and install
  nothing on a mismatch. Download again; if it still fails, report it as
  [SECURITY.md](../SECURITY.md) says.
- **A machine keeps an old binary:** the launcher uses a cached binary of
  this version or newer. Check `parley version`, then update the plugin or
  re-run the installer.
- **Upgrading from a parley before handled-once delivery:** restart each
  `parley wait` and let each agent session take a turn once the new binary
  is in place. Until a seat runs the new binary, it can handle a post that
  another seat here also handles, and its cursor can carry the terminal
  past posts it has not printed.
- **Rolling back past handled-once delivery:** an older parley does not
  read the files a failed print kept (`wake.q.*`, `wake.held.*`,
  `delivering.read.*` under `subscriptions/.sessions/<seat>/`). Before you
  roll back, run `parley wait` (or a session turn) once on the new binary
  in each seat, so anything kept is printed.
- **`parley wait` exits with `lost the directory`:** the statefs directory
  is unreachable. Run `parley wait` again when it answers.
