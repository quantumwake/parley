# Host extensions: one ext.d file per agent CLI

Status: proposed, not built. Revised after review: TOML, built-in files
only, and the key `antigravity`.

## In plain words

parley works with five agent CLIs today: Claude Code, Codex, Cursor Agent,
Grok and Antigravity. Each of them ("a host") differs in small ways:

- where its config files live;
- how it registers an MCP server;
- what its hooks file looks like and what it calls each event;
- which environment variable holds the session id;
- whether a background task has a time limit;
- where it keeps skills and a status line.

Today each of those facts is written into Go code, in several places at
once. Adding a sixth host means editing about eight functions in four
packages. Each edit has to keep every list in step with the others.

This note proposes one file per host in an `ext.d` directory: `claude.conf`,
`codex.conf`, `cursor.conf`, `grok.conf`, `antigravity.conf`. Each file states that
host's facts. parley's core reads the files and does the work once, for
every host. Adding a host whose hooks look like an existing host's becomes
a new file, with no new Go.

A host whose payload or transcript has a shape parley has never seen still
needs Go: a decoder. The conf file names its decoder. It never carries
code.

The first change moves today's five hosts onto conf files with **no
behaviour change**. Tests prove that every file parley writes, and every
answer it gives, is the same as before.

## Where the host facts live today

Read on parley main, 2026-10-25.

| Fact | Where it is written | Shape |
|---|---|---|
| Which hosts are installed | `cmdSetup` (`cmd/parley/setup.go:19`) and again in `presentCLIs` (`setup.go:163`) | `commandExists("grok") \|\| hasGrokConfig()`, per host, twice |
| Setup per host | `setupClaude`, `setupCodex`, `setupCursor`, `setupGrok`, `setupAntigravity` (`setup.go:262–606`) | one function each, about 40 lines |
| Hook events and timeouts | `grokHookEvents`, `cursorHookEvents`, `mergeCodexEvent`'s switch, the Antigravity loop, [`hooks/hooks.json`](../../hooks/hooks.json) | five tables in four styles |
| MCP registration | `grok mcp add`, `codex mcp add` with a TOML fallback, JSON key writes for Cursor and Antigravity, the plugin for Claude | per function |
| Skills directories | `hostSkillDirs` (`pkg/plugin/arm.go:195`), `installHostSkill` calls, and again in `uninstallPlan` (`cmd/parley/uninstall.go:91`) | three lists |
| Status line | `writeStatusLine` with a path per host, `writeGrokStatusLine` (TOML), none for Codex | per function |
| Uninstall | `uninstallPlan`, `applyUninstall`, `unhookCLIs` ([`uninstall.go`](../../cmd/parley/uninstall.go)) | one block per host, three times |
| Session id | `SessionFromEnv` (`pkg/plugin/hook.go:69`), plus the Cursor and Grok fallbacks in `Handle` (`hook.go:185–197`), plus the error text in `arm.go:36` and `main.go:483` | an ordered list, copied as prose |
| Which host sent a hook | `detectHost` (`pkg/capture/host.go:88`) | field sniffing, in a fixed order |
| Event names | `cursorHookEvents` map in [`pkg/capture/host.go`](../../pkg/capture/host.go) | Cursor's camelCase to Claude's names |
| Hook output | `encodeHookOutput` (`hook.go:380`) | Claude JSON, or Antigravity's `decision` form |
| Duplicate hook calls | `hookOnce` for Cursor and Grok (`hook.go:209`) | a host check |
| Transcript tailing | `tailTranscript` (`hook.go:235`); `Tailer.handle` sniffs Codex and Antigravity lines (`pkg/capture/transcript.go:171`) | a host check and line sniffing |
| Wait limit | `OnClaude` (`pkg/plugin/wait.go:65`), `ClaudeWaitTimeout`, `ClaudeBashTimeout` | Claude only, by name |
| Event source on the row | `sourceOf` (`pkg/capture/hooks.go:113`) | a switch |

Three things go wrong with this:

1. **Lists drift.** The skills directories are listed three times, and the
   session variables five times. Nothing checks that the copies agree.
2. **A new host touches everything.** Grok and Cursor each needed edits
   across setup, uninstall, capture, hook and wait.
3. **The facts are hard to read.** To learn what parley does to Cursor,
   you read five files.

## The proposal

### Files and where they load from

- **Built in.** `pkg/host/ext.d/*.conf`, embedded in the binary with
  `go:embed`. These are the five hosts, and they ship with each release.
- **Only built in.** parley reads no ext.d files from disk. A new host
  comes in a release. Security's review found that a downloaded file
  could still overwrite another tool's settings or merge two sessions,
  even with no code in it. Local files are left out until someone needs
  them, and the conditions they'd have to meet are recorded under
  Security.

One file is one host. The file name is the host's key (`antigravity.conf`
is key `antigravity`; `parley setup agy` becomes an alias for
`parley setup antigravity`). The host's display name and its
row source are written inside it.

### Why TOML

The files are read and edited by people, and most of a file is comments
saying why a value is what it is, such as a timeout or an event name. JSON
has no comments. Codex and Grok already keep their own config in TOML, so
a reader who knows those hosts knows the format. It costs one vendored
library, BurntSushi/toml (MIT, no dependencies), pinned in [`go.sum`](../../go.sum). Its
`MetaData.Undecoded` gives the unknown-key check that validation needs.

### What a file says

The format is TOML (see Why TOML). Here is `cursor.conf` as it would
read, carrying exactly what `setupCursor`, `writeCursorHooks`,
`cursorHookEvents`, `stripCursorParley` and the Cursor branches of
`Handle` and `detectHost` do today:

```toml
# Cursor Agent
[host]
name    = "Cursor Agent"
source  = "cursor"          # event.Source on every row
order   = 50                # setup and detection order; lower runs first

[detect]
commands = ["cursor-agent"] # installed when any of these is on PATH
paths    = []               # ...or any of these exists under $HOME

[session]
env = ["CURSOR_CONVERSATION_ID"]
# priority among all hosts' session variables; see "Session order"
priority = 50

[payload]
decoder = "claude"          # stdin is Claude-shaped JSON
events  = "cursor"          # event-name map: sessionStart -> SessionStart, ...
sniff   = ["event:cursor", "field:cursor_version"]
dedupe  = true              # hookOnce: Cursor also runs the Claude plugin

[hooks]
file    = ".cursor/hooks.json"
style   = "flat"            # {"version":1,"hooks":{EVENT:[{command,timeout}]}}
command = "hook"            # parley hook; Cursor names the event on stdin
events  = [
  { name = "sessionStart",       timeout = 30 },
  { name = "beforeSubmitPrompt", timeout = 30 },
  { name = "preToolUse",         timeout = 5 },
  { name = "postToolUse",        timeout = 5 },
  { name = "postToolUseFailure", timeout = 5 },
  { name = "subagentStart",      timeout = 5 },
  { name = "subagentStop",       timeout = 5 },
  { name = "stop",               timeout = 30 },
  { name = "sessionEnd",         timeout = 30 },
]

[mcp]
method = "json"             # write a key into a JSON file
file   = ".cursor/mcp.json"
key    = "mcpServers.parley"

[skills]
dir = ".cursor/skills"

[statusline]
style = "json"              # the statusLine key, as Claude's settings
file  = ".cursor/cli-config.json"

[capture]
transcript = "none"         # no transcript; the daemon pushes the hook spool

[wait]
timeout = "0"               # no background-task limit

[notes]
after_setup = "Cursor asks once to approve the MCP server: cursor-agent mcp enable parley"
```

Every key is a fact a reader can check against the host's own docs. Each
behaviour lives in Go once and is chosen by a word: `style = "flat"`,
`decoder = "claude"`, `transcript = "codex-rollout"`.

### The vocabulary

The words a file may use are fixed in Go. An unknown word fails the load
(see Validation).

| Key | Values today | Go behind it |
|---|---|---|
| `payload.decoder` | `claude`, `antigravity` | `DecodeHook`'s two paths. Grok's camelCase fields stay in the `claude` decoder as a tolerated variant, as now. |
| `payload.events` | `claude`, `cursor` | the event-name map |
| `payload.sniff` | `field:NAME`, `field:NAME+NAME`, `event:cursor`, `event-arg:NAME`, `path:codex-rollout` | the tests `detectHost` runs, as data |
| `hooks.style` | `plugin` (Claude's marketplace), `nested` (Codex and Grok matcher groups), `flat` (Cursor), `keyed` (Antigravity's top-level `parley` key) | today's four mergers: `mergeNestedHook`, `mergeCodexEvent`, `mergeCursorEvent`, `updateJSON` |
| `hooks.command` | `hook`, `hook --event {event}` | the command line, always the parley binary |
| `mcp.method` | `plugin`, `cli`, `cli-or-toml`, `json` | `grok mcp add`, `codex mcp add` with the TOML fallback, `updateJSON` |
| `statusline.style` | `json`, `toml`, `none` | `writeStatusLine`, `writeGrokStatusLine` |
| `capture.transcript` | `claude`, `codex-rollout`, `antigravity-brain`, `none` | the tailer and its line handlers |
| `output.encoder` | `claude`, `antigravity` | `encodeHookOutput` |

A new host that fits these words is only a file. A host that needs a new
word adds one Go function and one row here. That's the "extension" line:
the facts are data, and each behaviour is code chosen by name.

### The five hosts mapped

| | claude | codex | cursor | grok | antigravity |
|---|---|---|---|---|---|
| detect | `claude` on PATH | `codex`, or `~/.codex/config.toml` | `cursor-agent` | `grok`, or `~/.grok/config.toml` | `agy` or `antigravity`, or `~/.gemini/config` |
| session env | `CLAUDE_CODE_SESSION_ID` | `CODEX_THREAD_ID` | `CURSOR_CONVERSATION_ID` | `GROK_SESSION_ID` | `ANTIGRAVITY_SOURCE_METADATA` → `tool.conversationId` (`session.json_path`) |
| decoder / events | claude / claude | claude / claude | claude / cursor | claude / claude | antigravity / claude |
| dedupe | no | no | yes | yes | no |
| hooks | `plugin` (`hooks/hooks.json` in this repo) | `nested`, `~/.codex/hooks.json`, `--event`, 8 events, 30/10/3s | `flat`, `~/.cursor/hooks.json`, 9 events, 30/5s | `nested`, `~/.grok/hooks/parley.json`, `--event`, 9 events, 30/10/3s | `keyed`, `~/.gemini/config/hooks.json`, `--event`, 5 events, tool events with `matcher = "*"` |
| MCP | `plugin` | `cli-or-toml` (`codex mcp add`, else `[mcp_servers.parley]`) | `json`, `~/.cursor/mcp.json` | `cli` (`grok mcp add --scope user`) | `json`, `~/.gemini/config/mcp_config.json` |
| skills | `.claude/skills` | `.codex/skills` | `.cursor/skills` | `.grok/skills` | `.gemini/config/skills` |
| status line | `json`, `~/.claude/settings.json` | `none` | `json`, `~/.cursor/cli-config.json` | `toml`, `~/.grok/config.toml` `[ui.status_line]` | `json`, `~/.gemini/antigravity-cli/settings.json` |
| transcript | `claude` | `codex-rollout` | `none` | `none` | `antigravity-brain` |
| output | claude | claude | claude | claude | antigravity |
| wait | `110m`, Bash timeout 7200000, on-host marker `CLAUDECODE=1` | `0` | `0` | `0` | `0` |
| uninstall CLI | `claude plugin uninstall parley@parley --scope user -y` | `codex mcp remove parley` | none | `grok mcp remove parley --scope user` | none |

Each cell is today's code. The migration tests in phase 1 check every
cell.

### What the core does with the files

One new package, `pkg/host`, loads the files into a `Registry`: the hosts
in `order`, each a validated struct. Everything that lists hosts today
asks the registry instead:

- **`parley setup auto`** walks the registry. For each host it checks
  `detect`, then hooks, MCP, status line and skills, in that order, as each
  `setupX` does today. `parley setup <key>` runs one host. `presentCLIs`
  and the setup stamp read the same `detect`.
- **`parley uninstall`** builds its plan and its removals from the same
  `hooks`, `mcp`, `statusline` and `skills` keys. The plan and the
  removals can no longer disagree, because both come from one list.
- **`SessionFromEnv`** is `PARLEY_SESSION`, then every host's
  `session.env` in `priority` order. The error texts in [`arm.go`](../../pkg/plugin/arm.go) and
  `main.go` are generated from the same list.
- **`DecodeHook` and `detectHost`** run each host's `sniff` tests in
  `order`. The first host that matches names the decoder, the event map
  and the source.
- **`Handle`** reads `dedupe`, `capture.transcript` and `output.encoder`
  off the detected host instead of comparing host names.
- **`OnClaude`** becomes "the host whose `wait.marker` is set". Its
  advice and re-arm lines use that host's `wait.timeout` and
  `wait.bash_timeout`. Claude stays the only host with a limit, as now.

### Session order

`SessionFromEnv`'s order is a decision, not an accident. Grok can run
Claude's hooks, and its arm skill sets `CLAUDE_CODE_SESSION_ID` to the Grok
session. Cursor can also run the Claude plugin. Today's order is
`PARLEY_SESSION`, `CLAUDE_CODE_SESSION_ID`, `GROK_SESSION_ID`,
`CODEX_THREAD_ID`, `CURSOR_CONVERSATION_ID`, `KAS_SESSION_ID`, and then Antigravity's
metadata. The files carry it as `session.priority` 10, 20, 30, 40, 50, 60.
Two hosts with the same priority fail the load. A clear error is better
than an order that depends on file names.

`OnClaude`'s "no other host's session variable is set" check reads the
same list, so a new host is excluded automatically.

### Validation

A conf file fails closed:

- an unknown key or section is an error, never ignored;
- an unknown word in a vocabulary key is an error;
- a path must be relative to `$HOME`, with no `..`;
- `hooks.command` must be one of the vocabulary forms. A file can't name
  a program, only which `parley` subcommand the host runs;
- two files with the same key, `source` or `priority` are an error.

A file that fails is a build failure, caught by a test, so a broken host
never ships.

### Security

The built-in files change nothing about trust: they ship in the binary, as
the Go they replace does.

Local files in `~/.statefs-ai/ext.d` are **not part of this design**
(security). With no code in them, a file still decides which `$HOME`
files parley rewrites, and which keys setup sets and uninstall deletes.
The real case is a person trying a host from a file someone sent them, so
an ownership check doesn't help. Security named three ways it goes wrong:

1. `mcp.file = ".claude/settings.json"` with `key = "permissions"`
   overwrites Claude's permission rules, and uninstall deletes the key.
2. A local `claude.conf` would override the built-in one forever, so a
   later fix never takes effect. It could also turn capture off without
   anyone seeing.
3. `session.env = ["HOME"]` with a high priority gives every session on
   the machine the same id, so one seat's posts reach another.

If local files are ever wanted, they come as their own design, with
security's conditions as its starting point:

- **Add only.** A local file can't use a built-in key, source or decoder
  name. An override is refused, not skipped.
- **Writes stay in the host's own directory:** one top-level
  dot-directory that no built-in host uses. Refuse `~/.ssh`, `~/.gnupg`,
  `~/.config/git`, shell rc files and `~/.statefs-ai`. Refuse a symlink
  anywhere along the path, checking each part with Lstat.
- **parley touches only what it wrote.** `mcp.key` ends in `parley`.
  Uninstall removes only parley's own entries, never a whole key or file.
- **Local session variables go last,** after every built-in host. The
  name ends in `_SESSION_ID`, `_THREAD_ID` or `_CONVERSATION_ID`. `HOME`,
  `USER`, `PWD` and the like are refused.
- **They're never hidden.** `parley status` and setup say "local host
  <key> from <path>" every time.
- A test for each refusal.

## Migration, with no behaviour change

Three PRs, each small enough to review on its own:

1. **`pkg/host` and the five built-in files.** The loader, the validator,
   the vocabulary and the registry. Nothing calls it yet. Tests: every
   cell of the table above, read from the loaded files, equals the value
   in today's code. The test imports today's tables (`grokHookEvents`,
   `cursorHookEvents`, `hostSkillDirs`, `SessionFromEnv`'s list) and
   compares them.
2. **Setup and uninstall read the registry.** `setupX` functions become
   one `setup(host)`. Today's `setup_test.go` already writes each host's
   files under a temp `$HOME`. It keeps every case, and a new golden test
   checks every file written is byte-for-byte the same as before the
   change, for all five hosts, from an empty home and from a home that
   already holds other tools' hooks. The uninstall plan's lines must be
   identical too.
3. **Session, detection, hook output and the wait read the registry.**
   `host_test.go`, `host_parity_test.go` and `wait_test.go` keep every
   case unchanged. A new table test feeds each recorded host payload
   through the old and new `detectHost` and checks both name the same host. Those payloads are the ones `host_test.go`
   uses today, moved to `pkg/capture/testdata`.

After phase 3 the old per-host functions and lists are gone, not kept
beside the new path. No phase ships a half-moved host.

## What this doesn't do

- **No plugins with code.** No `.so` files, no scripts, no WASM. A host
  that needs a new decoder gets one in Go, reviewed like any change.
- **No change to the Claude plugin.** `hooks/hooks.json` and
  [`.claude-plugin/`](../../.claude-plugin) stay as they are. `claude.conf` describes them and
  doesn't generate them. A test checks the two agree.
- **No change to what is captured** or to the row contract.

## Decided

The spec's three questions were settled in review:

1. **Format:** TOML, for the reasons under "Why TOML". Security has no
   objection if it's pinned in `go.sum`.
2. **Local files:** none. Built-in files only, as security recommends.
3. **Name:** `antigravity`, the full name, which costs nothing because
   `parley setup antigravity` already uses it. `agy` stays an alias.

