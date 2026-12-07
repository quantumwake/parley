# parley extension protocol, version 1

## In plain words

An extension is a program (or a Go value) that fills some of parley's
**ports**: questions the core asks while it works, such as "is there a
credential for this profile?", "should this post wake the reader?", or
"what does leaving this stage need?". Every port has a **null answer**, the
one parley gives when no extension fills it. An extension can also add
**post kinds**, **CLI verbs**, **MCP tools** and **hooks**.

parley starts an extension only when the active profile enables it by name
and gives the absolute path of its command. It never finds one on PATH. It
starts the extension at most once per parley process, and only when a
command reaches one of its ports: the manifest is cached. It sends `hello`,
and from then on calls only what the extension's answer declared. If the
extension crashes, or keeps missing its deadlines, its ports go back to
their null answers for the rest of the process. One warning goes to the
log; the person's terminal never sees it.

The same contract is a Go interface (`ext.Extension`). A bundled
extension, or a single-binary build that imports parley as a library,
registers a Go value with the host directly. The deadlines, fallbacks and
queueing are identical either way.

## Worked example

The sample extension [`examples/parley-ext-echo`](../../examples/parley-ext-echo), fed six lines on stdin
(`→` is what parley writes to the extension's stdin, `←` is what the
extension writes to stdout; one JSON object per line):

```
→ {"jsonrpc":"2.0","id":1,"method":"hello","params":{"protocol":1,"profile":"work","directory":"https://directory.example","host":{"name":"parley","version":"0.3.102"}}}
→ {"jsonrpc":"2.0","id":2,"method":"auth.token","params":{"actor":{"session":"s1","identity":"alice","participant":"reviewer"},"profile":"work"}}
→ {"jsonrpc":"2.0","id":3,"method":"wake.opinion","params":{"actor":{"session":"s1","identity":"alice"},"conversation":"c","posts":[{"position":7,"row":{"event_id":"01JX","kind":"post.question","content":{"text":"#hold can you look?"}},"addressed":false}]}}
→ {"jsonrpc":"2.0","id":4,"method":"kind.validate","params":{"conversation":"c","row":{"event_id":"01JY","kind":"echo.note","identity":"alice","content":{"text":"  hi  "}}}}
→ {"jsonrpc":"2.0","method":"presence","params":{"actor":{"session":"s1"},"state":"working"}}
→ {"jsonrpc":"2.0","id":5,"method":"secret.method","params":{}}
← {"jsonrpc":"2.0","id":1,"result":{"protocol":1,"name":"echo","version":"1.0.0",
     "kinds":[{"kind":"echo.note","description":"a note echo checks: content.text is required"}],
     "verbs":[{"name":"echo","summary":"print the arguments"}, … 15 more],
     "tools":[{"name":"echo","description":"returns its text","input_schema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}}],
     "hooks":["session_start","prompt_submit","stop","wait_round"],
     "ports":["auth.token","presence","wake","workflow","persona","fold"],
     "fold_kinds":["echo.note","post.question"]}}
← {"jsonrpc":"2.0","id":5,"error":{"code":-32601,"message":"method \"secret.method\" not found"}}
← {"jsonrpc":"2.0","id":2,"result":{"token":"echo:work:alice","type":"bearer"}}
← {"jsonrpc":"2.0","id":3,"result":{"opinions":[{"hold":true,"mark":"echo:hold"}]}}
← {"jsonrpc":"2.0","id":4,"result":{"content":{"by":"alice","conversation":"c","text":"hi"}}}
```

`hello` is answered before anything else is read. The other requests run
concurrently, so their responses come back in whatever order the extension
finishes them, and the id pairs each response with its request. The
`presence` notification gets no response. echo trims the note and returns
the content parley should write: an extension shapes its own kind's body.
echo does not declare `people`, so parley never sends it `people.search`.
A people search with echo enabled answers from the identities on this
machine.

A host that speaks another version is refused before anything else
happens:

```
→ {"jsonrpc":"2.0","id":1,"method":"hello","params":{"protocol":2,"profile":"work","directory":"x","host":{"name":"parley"}}}
← {"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"this extension speaks parley extension protocol 1; the host asked for 2","data":{"supported":[1]}}}
```

and parley refuses an extension that answers with another version, or with
none:

```
extension "echo" speaks parley extension protocol 2, and this parley speaks 1:
install a build of "echo" for protocol 1, or a parley that speaks 2
extension "echo" did not say which protocol it speaks: its manifest must set protocol 1
```

## Framing

JSON-RPC 2.0, **one message per line** (newline-delimited JSON), on the
extension's stdin (host → extension) and stdout (extension → host).

- Each message is one JSON object, encoded compactly, then `\n`. No
  pretty-printing. A JSON encoder escapes every newline inside a string, so
  a raw newline can only end a frame. Blank lines are ignored.
- Frames are UTF-8. A frame that is not valid UTF-8 is malformed.
- **A frame is at most 4 MiB, in both directions.** A sender checks before
  writing and fails only that message. The host answers a request that is
  too large with `-32006` (the port's null answer) and drops a
  notification that is too large, counting it. The sdk replaces a result
  that is too large with a `-32006` error. A receiver that meets a longer
  line, a line that is not JSON, a JSON value that is not a valid JSON-RPC
  2.0 message, or a partial line at EOF treats the peer as **malformed**,
  because only a peer that ignores the protocol writes one. The host then
  kills the extension and marks it down.
- stdout carries frames only. Anything else an extension wants to say goes
  to stderr, which the host writes to a log file (capped at 1 MiB per
  process), or in a `log` notification.

Why not LSP's `Content-Length` headers: an extension may be written in any
language, and every language's stock JSON encoder already writes this
frame. Write the encoded object, write `\n`, flush. Neither side needs a
header parser, and MCP's stdio transport, which parley already serves, is
newline-delimited too. Content-Length's one advantage is binary payloads,
which this protocol does not carry.

## Lifecycle

1. **Start.**
   - The profile names the extension and gives its command as an absolute
     path. PATH is never searched.
   - The child gets a minimal environment (`PATH HOME TMPDIR LANG LC_ALL TZ
     USER LOGNAME`, and on Windows `SYSTEMROOT TEMP TMP`) unless the
     profile lists the variables it should get. When none of those keys is
     set, as under `env -i`, the environment is empty, not inherited.
     parley's own tokens and key paths are never passed.
   - The child runs in its own process group, on pipes the host owns.
   - The host caches each manifest, keyed by the executable's path, size
     and modification time, its arguments and environment, and the
     `hello` it was asked. On a hit, `hello` is answered from the cache and
     the process starts on the first call or notification that reaches it.
     A rebuilt binary misses the cache.
2. **Handshake.** The host sends `hello` and waits up to 5 s; cancelling it
   says "cancelled". Until `hello` succeeds, every other request is refused
   with `-32005`.
3. **Work.**
   - The host sends requests and notifications for what the manifest
     declared, concurrently.
   - The extension may send `log` notifications. The host escapes
     newlines in them, caps each line at 2 KiB, and keeps 50 lines a second
     per extension, counting the rest.
   - The host refuses any request from the extension with `-32601`,
     because version 1 gives an extension nothing to call. Those answers
     have their own small queue, so they cannot crowd out notifications.
4. **Shutdown.** This takes at most 500 ms + 2 s + 2 s, whatever the
   extension or its children do:
   - The host first delivers the notifications already queued, for up to
     500 ms. A hook's one presence event is sent just before parley exits,
     so this matters. What is left is counted as abandoned.
   - Then the host closes the extension's stdin. The extension should
     finish or abandon its in-flight requests and exit.
   - After 2 s the host kills the process group and waits 2 s more.
   - The host sees the exit itself, not by waiting for stdout to close. A
     grandchild still holding stdout cannot delay it, and it is killed
     with the group.

There is **no restart** (owner decision for version 1). An extension that
exits, writes a malformed frame, misses 3 deadlines in a row, has 4
in-process calls still running past their deadline, or (in process)
panics is down until parley exits. Its ports answer null, its kinds read
as unknown, and its verbs and tools fail with "not running". The host logs
one line:

```
parley: extension "echo" stopped: exited: exit status 3; its ports fall back to defaults
```

The core reads the same state from `Host.Stats()` (down, reason, dropped,
abandoned, timeouts, dropped log lines), and a long-lived host such as
`parley wait` is told at once through `Options.OnDown`.

## Messages

All parameters and results are JSON objects. Optional fields may be
omitted. Unknown fields must be ignored by both sides.

**`actor`** is `{session?, identity?, participant?}`: who the call is made
for. The core resolves the acting identity per call (a project pin, a
session pin, `PARLEY_IDENTITY`), so one parley process can act for several
identities. `auth.token`, `presence`, `wake.opinion`, `workflow.gate`,
`persona.get`, `fold`, `verb.run`, `tool.call` and `hook` carry it.
`kind.validate` carries the whole row, which names its author.

**`row`** is parley's row shape: the `event.Event` JSON, the same shape
statefs stores.

### `hello` (request, host → extension)

```json
{"protocol": 1, "profile": "work", "directory": "https://directory.example",
 "host": {"name": "parley", "version": "0.3.102"}}
```

Result, the **manifest**:

| Field | Type | Meaning |
|---|---|---|
| `protocol` | int, **required** | The version the extension speaks. It must equal the host's. An absent or 0 value is refused on both transports, and the sdk does not fill it in. |
| `name` | string, required | Must equal the name the profile enabled it by. |
| `version` | string | The extension's own version, for logs. |
| `ports` | string[] | Ports it fills: `auth.token presence wake workflow persona people fold`. A port this host does not know is ignored, and the host logs a line. |
| `kinds` | `{kind, description?}`[] | Post kinds it registers. |
| `verbs` | `{name, summary?, usage?}`[] | CLI verbs. |
| `tools` | `{name, description?, input_schema?}`[] | MCP tools. `input_schema` is a JSON Schema object. |
| `hooks` | string[] | `session_start prompt_submit stop wait_round`. |
| `fold_kinds` | string[] | Row kinds the `fold` port receives. Empty means every row. |

The host refuses the extension, closes it, and registers none of it when
the manifest names a kind, verb or tool that parley's core or another
extension already owns, or names the same one twice.

### Ports

| Method | Port | Kind | Params | Result | Null answer (port not filled, call failed, timed out, or extension down) |
|---|---|---|---|---|---|
| `auth.token` | `auth.token` | request | `{actor, profile, audience?}` | `{token, type: "id_token"\|"bearer", expires_ms?}` | No credential. The core signs in its own way. |
| `presence` | `presence` | notification | `{actor, state, conversations?, at_ms?}` | none | Nothing is sent anywhere. |
| `wake.opinion` | `wake` | request | `{actor, conversation, posts: [{position, row, addressed}]}` | `{opinions: [{hold?: bool, mark?: string}]}`, one per post, in order | The core's rule. The default is that a post addressed to you wakes you. |
| `workflow.gate` | `workflow` | request | `{actor, conversation, stage}` | `{milestone?, gate?, approvers: string[]\|null, poster?, last?}` | No gate. `approvers: null` means no list, so nothing is checked. `[]` means a list naming nobody, so an approval gate refuses. |
| `persona.get` | `persona` | request | `{actor}` | `{name?, text?}` | None. |
| `people.search` | `people` | request | `{query, limit?}` | `{people: [{username, display_name?}]}` | The identities on this machine. |
| `kind.validate` | (`kinds`) | request | `{conversation, row}` | `{content?}`: accepted, and the content to write (the row's own when absent). Error `-32003` refuses. | The kind is unknown. Rows of it still read fine, and the core decides about writes. |
| `fold` | `fold` | request | `{actor, conversation, from, to, rows: [{position, row}]}` | `{through, gap?, state?}` | No state. |
| `verb.run` | (`verbs`) | request | `{actor, verb, args?, cwd?}` | `{stdout?, stderr?, exit}` | Not null. Errors are returned (undeclared, not running, timed out) because a person asked for the verb by name. |
| `tool.call` | (`tools`) | request | `{actor, name, arguments?}` | `{text, is_error?}` | As for verbs. |
| `hook` | (`hooks`) | request for `session_start`, `prompt_submit`, `stop`; **notification** for `wait_round` | `{actor, event, conversations?, prompt?}` (`prompt` only for `prompt_submit`) | `{context?, hold?, reason?}` | Nothing is added. |

**wake.**
- The posts are the ones the reader is about to be shown. The reader's
  own posts are never among them, because the core skips them.
- `addressed` is the core's "mine": the post names the reader (in `to` or
  `cc`), says @everyone, or replies to one of the reader's posts. The row
  carries the rest, such as its kind and its recipients.
- There is one call per wait round, not one per row.

**kind.validate.**
- The extension gets the whole row (author, addressing, thread, content)
  and the conversation, because a kind's rule may depend on any of them.
- It may return `content` to replace the row's content. That is how an
  extension builds its kind's body from the text and options the poster
  gave, as the core does for work and objectives today.

**fold.**
- The extension owns its fold state and its cursor.
- A request covers the stream positions after `from` up to and including
  `to`, and carries the rows of the extension's `fold_kinds` in that range,
  in stream order. A range whose rows the filter removed is still sent, so
  the cursor stays contiguous.
- `from: 0` means start over: discard what you hold for the conversation.
- Rows at or before your cursor are already folded; skip them, so
  re-delivery is harmless.
- When `from` is beyond your cursor, rows are missing. Fold nothing and
  answer `{through: <your cursor>, gap: true}`; the core resends from
  `through`.
- **Fold comes before wake.** In a wait round the core folds the round's
  rows and waits for every answer before it asks `wake.opinion` about
  them, so an opinion is formed on state that already includes the posts
  it judges.

**verb.run and tool.call limits.** These are deliberate in version 1:
- output is buffered and returned whole, with no streaming;
- there is no stdin and no terminal;
- the deadline is 60 s;
- the response must fit one frame (4 MiB).

**Several extensions filling one port.**
- They are tried in the order they were registered, which is the order the
  profile lists them.
- For `auth.token`, `persona`, `workflow` and `people`, the first one that
  answers wins.
- For `wake`, the first opinion with a `hold` decides each post, and every
  `mark` is kept, joined by spaces.
- `presence`, `fold` and `hook` go to every extension that declared them.
  Hook contexts are joined in order, and the turn is held if any extension
  holds it.

### Other messages

| Method | Direction | Kind | Params |
|---|---|---|---|
| `$/cancel` | host → extension | notification | `{id}`: stop work on that request. A response that arrives later is ignored. |
| `log` | extension → host | notification | `{level?, message}`: one line for the host's log. Newlines are escaped, each line is capped at 2 KiB, and an extension may send 50 lines a second. |

## Error codes

| Code | Name | Meaning |
|---|---|---|
| -32700 | parse error | JSON-RPC's own |
| -32600 | invalid request | JSON-RPC's own |
| -32601 | method not found | The method is not served. The host sends this for any request from an extension. |
| -32602 | invalid params | Params or result did not decode |
| -32603 | internal | |
| -32000 | extension error | The extension's handler failed. The host logs it and uses the null answer. |
| -32001 | protocol | The protocol version is not one this side speaks, or the manifest names none. `data: {"supported": [1]}` |
| -32002 | undeclared | The verb, tool, kind, port or hook was not declared |
| -32003 | refused | A deliberate no, such as content that fails a kind's check. The message is shown to whoever posted. |
| -32004 | cancelled | The host cancelled the request |
| -32005 | no hello | A request arrived before the handshake |
| -32006 | too large | The message would not fit one 4 MiB frame. Only that call fails. |

## Deadlines and backpressure

| What | Deadline |
|---|---|
| `hello` | 5 s, after which the extension is refused and closed |
| Port calls and hooks | 2 s each, after which the call gets the null answer and the timeout is counted. The extension is marked down after 3 in a row. |
| `verb.run`, `tool.call` | 60 s, or the caller's context if sooner |
| Shutdown | 500 ms to deliver queued notifications, 2 s to exit, then the group is killed and the host waits 2 s more |

- The host never waits past a deadline.
- In process, a call runs on its own goroutine, so an extension that
  ignores its context still cannot hold the core. At most 4 such calls may
  still be running after their deadline before the extension is marked
  down and gets no more, which bounds the goroutines it can leak.
- Notifications pass through a bounded queue per extension: 64 in the
  host, and 256 frames waiting for the extension's stdin. When a queue is
  full, the notification is dropped and counted. `presence` and
  `wait_round` therefore never block the wait loop.
- The sdk handles notifications in order on its read loop. A slow handler
  stops the extension reading stdin, and the host then drops notifications
  rather than wait. Requests each run on their own goroutine.

## What crosses to an extension

| Crosses | Never crosses |
|---|---|
| The profile name and directory URL in `hello`. The actor (session, identity name, handle). Rows of declared fold kinds, posts being woken for, and the row being checked. The prompt text, to an extension that declared `prompt_submit`. Arguments of its own verbs and tools. | Tokens, keys, key paths, and parley's environment. Credentials flow **from** an extension (`auth.token`), never to it. Version 1 has no message that carries a secret to an extension. A later version that needs one must add it as a declared need in the manifest. |

## Versioning

- `protocol` is one integer. Version 1 is this document.
- Adding an optional field, a port, a hook or a method is compatible.
  Peers ignore what they do not know. The host logs and ignores an unknown
  port or hook in a manifest.
- Changing or removing anything, or making an optional field required,
  needs version 2. A host and an extension of different versions refuse
  each other at `hello`, and the message says which one to upgrade.

## Writing an extension

In Go, implement `ext.Extension`, embedding `ext.Unimplemented` for what
you do not serve and setting `Protocol: ext.ProtocolVersion` in the
manifest. Then either register the value with `(*ext.Host).Register` in a
build of parley, or serve it as its own binary:

```go
func main() {
	if err := sdk.Serve(myext.New()); err != nil {
		os.Exit(1)
	}
}
```

In any other language:
- read lines from stdin;
- answer `hello` with a manifest that includes `"protocol": 1`;
- answer each request with the same `id`;
- write one compact UTF-8 JSON object per line to stdout, under 4 MiB, and
  flush;
- exit when stdin closes.
