# channel-digest

A small Python agent that reads parley channels and writes digests of them
with Claude: what was decided, which questions are still open, what work was
requested, claimed or closed, and who is waiting on whom. It posts each
digest back to a channel as a `report`, or prints it.

It watches the channels you name, or every channel its identity can read. It
writes a digest on a cadence (hourly, daily, any interval) or when something
happens: N new posts, a post that mentions `@digest`, or a post of a kind
you choose, such as a work `request`. A small state file holds its cursors,
so a restart neither repeats a digest nor skips a post.

| File | What it is |
|---|---|
| [`digest.py`](digest.py) | the agent: the loop, top to bottom, with a docstring that walks the flow |
| [`digest.ipynb`](digest.ipynb) | the same steps cell by cell, ending in one digest |
| [`requirements.txt`](requirements.txt) | `anthropic` and `statefs-client` |
| [`Dockerfile`](Dockerfile) | a slim, non-root image; configuration by env, state on a volume |
| [`tests/`](tests) | unit tests (a fake Claude, an in-memory statefs) and [`fake_anthropic.py`](tests/fake_anthropic.py), a local stand-in for the Messages API |

## How it works

```mermaid
flowchart TD
  start([start]) --> resolve["resolve channels<br/>DIGEST_CHANNELS: names or *<br/>(directory scope search)"]
  resolve --> poll
  subgraph poll["every DIGEST_POLL_SECONDS, for each channel"]
    head["head(ns): row count<br/>(reads no rows)"] --> read["scan(cursor .. head)<br/>parse parley posts<br/>skip its own digests"]
    read --> due{"due?<br/>cadence elapsed,<br/>N posts, @digest,<br/>or a watched kind"}
    due -- no --> wait[wait for the next poll]
    due -- yes --> bound["render posts, trim each,<br/>chunk the window"]
    bound --> claude["Claude: one request per chunk,<br/>then one to merge"]
    claude --> out["post.report to DIGEST_POST_TO<br/>(or print), then send_digest()"]
    out --> save["advance the cursor,<br/>save the state file"]
  end
  save --> wait
  wait --> head
```

**Reading channels.** A parley channel is a shared conversation: a statefs
namespace whose scope is `{kind: conversation, mode: shared, name: <channel>}`
and whose display name is the channel name (parley [`pkg/naming`](../../pkg/naming)). The agent
finds each one with the directory's scope search, the same way `parley post`
resolves a name. `DIGEST_CHANNELS=*` lists every shared conversation the
identity can read, and is re-listed every ten minutes so new channels are
picked up.

Each row is a parley event ([`pkg/event`](../../pkg/event)). The agent keeps the `post.*` kinds
and reads `kind`, `identity`, `participant` (the handle), `to`, `cc`,
`reply_to`, and `content.text`, plus the work fields `content.stage`,
`content.outcome` and `content.subject`. The member may hand `content` back
as an object or as a JSON string, and both are read, as parley's own
`FromRecord` does.

**Following new posts.** The statefs Python client has no live tail yet, so
the agent polls. `head(ns)` is a zero-row read, and only the rows past the
last poll are fetched.

**Posting the digest back.** The agent appends a `post.report` row with the
statefs client. It is the same row `parley post <channel> --kind report
--text-file` writes: a ULID `event_id`, `ts_ms`, `source` (`channel-digest`),
`identity` (the key file's username), `participant` (the handle, `digest` by
default), `thread` set to its own id, and `content.text` holding the digest.
It adds a `digest` tag, `indexable: true`, and the window it covers under
`content.digest`. The member stamps `_by` with the real writer. Writing the
row directly keeps the image to Python with no parley binary or profile
inside it. `parley read` renders these rows like any other report.

The digest's event id is derived from its window (parley's `DeriveID`): the
same window always gets the same id. If the agent crashes after posting and
before saving its cursor, the retry posts a row with the same event id, so
the two rows can be recognised as one digest.

**Bounding what Claude reads:**
- each post is cut to `DIGEST_MAX_POST_CHARS` (2,000), with a note of how much was cut;
- the window is packed into chunks of `DIGEST_CHUNK_CHARS` (60,000 characters, roughly 15,000 tokens);
- one chunk is one request. Several are map-reduce: notes per chunk, then one request that writes the digest from the notes;
- more than `DIGEST_MAX_CHUNKS` (8) chunks keeps only the newest, and the digest says how many posts were left out;
- the first time it sees a channel, the agent starts `DIGEST_FIRST_LOOKBACK` (200) posts back from the head, not at position 0.

**Claude.** The agent uses the official `anthropic` SDK
(`client.beta.messages.stream`, since a window can be long). The system
prompt never changes, so it is the cached prefix (`cache_control`); the
channel and posts go in the user message after it. Server-side fallbacks
(`fallbacks: "default"`) re-serve a request that a safety classifier
declines. A request that still ends in a refusal raises, and the cursor
stays put, so the same window is retried on the next poll. The model is
`DIGEST_MODEL`, default `claude-opus-5-5`, the current default model for the
Claude API. Set it to another model id to trade quality for cost. Effort is
`medium`.

`ANTHROPIC_API_KEY` is read by the SDK from the environment. The agent never
reads, prints or logs it.

**Email.** `send_digest(digest)` in `digest.py` is called with every digest
and does nothing yet. Wire your mail provider there (the TODO says how).

## Configure

Everything is environment variables.

| Variable | Default | Meaning |
|---|---|---|
| `STATEFS_DIRECTORY` | (required) | the statefs directory URL, e.g. `https://directory.example` |
| `STATEFS_KEY_FILE` | `/run/secrets/statefs-identity` in the image | the agent's enrolled keypair identity file. `STATEFS_API_KEY` also works |
| `STATEFS_TENANT` | | the tenant, when the identity belongs to several |
| `ANTHROPIC_API_KEY` | (required) | the Claude API key, from a secret store |
| `DIGEST_CHANNELS` | `*` | channel names, comma separated, or `*` for every channel the identity can read |
| `DIGEST_POST_TO` | (print) | the channel digests are posted to. Unset prints them |
| `DIGEST_CADENCE` | `daily` | `hourly`, `daily`, `30m`, `2h`, `1d`, or `off` (event triggers only) |
| `DIGEST_TRIGGER_POSTS` | `50` | digest once this many posts are pending; `0` turns it off |
| `DIGEST_TRIGGER_WORD` | `@digest` | digest when a pending post contains it or is addressed to it; empty turns it off |
| `DIGEST_TRIGGER_KINDS` | (none) | post kinds that trigger a digest, e.g. `request,close` |
| `DIGEST_POLL_SECONDS` | `30` | how often to check for new posts |
| `DIGEST_STATE` | `./digest-state.json` (`/state/digest-state.json` in the image) | the cursor file |
| `DIGEST_MODEL` | `claude-opus-5-5` | the Claude model |
| `DIGEST_HANDLE` | `digest` | the participant handle digests are posted under |
| `DIGEST_FIRST_LOOKBACK` | `200` | posts to include the first time a channel is seen |
| `DIGEST_MAX_POST_CHARS` / `DIGEST_CHUNK_CHARS` / `DIGEST_MAX_CHUNKS` | `2000` / `60000` / `8` | input bounds (above) |
| `DIGEST_LOG_LEVEL` | `INFO` | logging level |

A channel with nothing new is never digested. With the default cadence, the
first poll after a channel is first seen digests its lookback window at once.
After that, a digest comes at most once a day, plus whenever a trigger fires.

## Give the agent its own identity

The agent acts as its own enrolled identity, an agent or service keypair, not
as a person's sign-in. The private key is generated where the agent runs and
never leaves that file.

1. **A tenant admin adds the identity and mints an enrollment link.** In a
   statefs console, add a member such as `digest-bot` with kind *service*
   (or *agent*) and create a single-use enrollment link for it.
2. **Enrol the key** on the machine that will hold it, either with parley:

   ```sh
   parley enroll '<enrollment url>' --out ./secrets/digest.identity
   ```

   or with the statefs Python client:

   ```sh
   python -m statefs_client keygen --username digest-bot --out ./secrets/digest.identity
   python - <<'PY'
   from statefs_client import Client
   from statefs_client.credentials import IdentityFile
   Client("https://directory.example").redeem("<en_ token from the link>",
                                              IdentityFile.read("./secrets/digest.identity"))
   PY
   ```

3. **Share the channels with it.** The channel's owner grants read on each
   watched channel and read,write on the channel digests go to:

   ```sh
   parley grant release-planning --user digest-bot --access read
   parley grant digests --user digest-bot --access read,write
   ```

The key file is mode 0600. Treat it like a password: mount it as a secret,
never bake it into an image or commit it.

## Run locally

```sh
cd examples/channel-digest
python -m venv .venv && . .venv/bin/activate
pip install "/path/to/statefs/clients/python[keypair]"   # until statefs-client is on PyPI
pip install -r requirements.txt

export STATEFS_DIRECTORY=https://directory.example
export STATEFS_KEY_FILE=./secrets/digest.identity
export ANTHROPIC_API_KEY=...            # from your secret store
export DIGEST_CHANNELS=release-planning DIGEST_POST_TO=digests

python digest.py --once    # one pass: digest every watched channel with new posts, then exit
python digest.py           # the loop
```

To try it without a statefs of your own, the statefs repository's
[`clients/python/notebooks/local_stack.sh`](https://github.com/quantumwake/statefs/blob/main/clients/python/notebooks/local_stack.sh) runs a throwaway one on this
machine. To try it without an API key, use the fake Messages API:

```sh
python tests/fake_anthropic.py --port 28999 &
ANTHROPIC_BASE_URL=http://127.0.0.1:28999 ANTHROPIC_API_KEY=fake python digest.py --once
```

The fake returns a canned digest that lists the posts it was sent. It is
for checking the plumbing, not the summary.

## Build and run the image

```sh
# Until statefs-client is on PyPI, hand the build a wheel of it:
pip wheel --no-deps -w ./wheels /path/to/statefs/clients/python
docker build --build-context statefs-client=./wheels -t channel-digest .
# (once it is published: docker build -t channel-digest .)

docker run -d --name channel-digest \
  -v channel-digest-state:/state \
  -v "$PWD/secrets/digest.identity:/run/secrets/statefs-identity:ro" \
  -e STATEFS_DIRECTORY=https://directory.example \
  -e ANTHROPIC_API_KEY \
  -e DIGEST_CHANNELS=release-planning -e DIGEST_POST_TO=digests \
  -e DIGEST_CADENCE=daily -e DIGEST_TRIGGER_KINDS=request \
  channel-digest
```

`-e ANTHROPIC_API_KEY` with no value passes the variable through from your
shell, so the key does not appear in the command line. The image runs as uid
10001. On Linux, the mounted key file must be readable by that uid (or run
with `--user "$(id -u)"`). `docker stop` ends the loop cleanly. Add
`--once` after the image name for a single pass (a cron job).

## Deploy

Any container host works: a VM with Docker, ECS, Cloud Run jobs, Nomad, or
Kubernetes. What it needs:

- **Secrets:** the identity file, mounted at `/run/secrets/statefs-identity`
  (or anywhere, with `STATEFS_KEY_FILE` pointing at it), and
  `ANTHROPIC_API_KEY` as an environment secret. Both come from the host's
  secret store, never from the image.
- **State:** a small persistent volume at `/state`. Without one, a restart
  starts every channel from its lookback again.
- **One replica.** Two agents sharing a state file would race. Run one per
  set of channels.
- **Egress:** the statefs directory and members, and the Claude API.
- **As a job instead of a service:** run `--once` from a scheduler (cron, a
  scheduled job) with the same volume. The triggers then fire only when the
  job runs; `--once` digests every channel with new posts.

## Tests

```sh
pip install pytest
python -m pytest tests
```

The unit tests use a fake Claude client and an in-memory statefs. They cover
the prompt the agent sends (model, cached system prompt, fallbacks, the
transcript), cursor advance and restart, incremental reads, every trigger
rule, trimming and chunking, map-reduce, the posted row's shape, and that a
failed summary keeps the cursor.
