"""Unit tests for digest.py: a fake Claude, an in-memory statefs.

    cd examples/channel-digest && python -m pytest tests
"""

import json
import os
import sys
from types import SimpleNamespace

import pytest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

import digest as d  # noqa: E402


# ── fakes ────────────────────────────────────────────────────────────────

class FakeStatefs:
    """The statefs_client.Client surface digest.py uses: find, head, scan, append."""

    def __init__(self):
        self.namespaces = {}  # ns -> {"display_name", "scope", "rows"}
        self.scans = []  # (ns, start, end) per scan, to check incremental reads

    def add_channel(self, name):
        ns = f"ns-{name}"
        self.namespaces[ns] = {"display_name": name, "rows": [],
                               "scope": {"kind": "conversation", "mode": "shared", "name": name}}
        return ns

    def find(self, scope, limit=100):
        out = []
        for ns, n in self.namespaces.items():
            if all(n["scope"].get(k) == v for k, v in scope.items()):
                out.append({"namespace": ns, "display_name": n["display_name"], "scope": n["scope"]})
        return out[:limit]

    def head(self, ns):
        return len(self.namespaces[ns]["rows"])

    def scan(self, ns, start=0, end=None):
        self.scans.append((ns, start, end))
        rows = self.namespaces[ns]["rows"]
        yield from rows[start:len(rows) if end is None else end]

    def append(self, ns, records):
        # The member stamps _by and hands JSON columns back as strings.
        for r in records:
            r = json.loads(json.dumps(r))
            r["_by"] = r.get("identity", "")
            if isinstance(r.get("content"), dict):
                r["content"] = json.dumps(r["content"])
            self.namespaces[ns]["rows"].append(r)


class FakeStream:
    def __init__(self, message):
        self.message = message

    def __enter__(self):
        return self

    def __exit__(self, *_):
        return False

    def get_final_message(self):
        return self.message


class FakeClaude:
    """anthropic.Anthropic's beta.messages.stream, recording every request."""

    def __init__(self, replies=None, stop_reason="end_turn"):
        self.requests = []
        self.replies = list(replies or [])
        self.stop_reason = stop_reason
        self.beta = SimpleNamespace(messages=SimpleNamespace(stream=self._stream))

    def _stream(self, **kwargs):
        self.requests.append(kwargs)
        text = self.replies.pop(0) if self.replies else f"## Summary\ndigest #{len(self.requests)}"
        msg = SimpleNamespace(
            stop_reason=self.stop_reason,
            content=[SimpleNamespace(type="thinking", thinking=""), SimpleNamespace(type="text", text=text)],
            usage=SimpleNamespace(input_tokens=10, output_tokens=5, cache_read_input_tokens=0),
        )
        return FakeStream(msg)


def post_row(kind="comment", text="hi", who="alice", **extra):
    row = {"event_id": d.ulid(1_700_000_000_000, os.urandom(10)), "seq": 0, "ts_ms": 1_700_000_000_000,
           "source": "claude-code", "kind": f"post.{kind}", "identity": who, "participant": who,
           "content": {"text": text, **extra.pop("content", {})}}
    row.update(extra)
    return row


def config(tmp_path, **over):
    env = {"STATEFS_DIRECTORY": "http://directory.example", "DIGEST_STATE": str(tmp_path / "state.json"),
           "DIGEST_CHANNELS": "planning", "DIGEST_CADENCE": "off", "DIGEST_TRIGGER_POSTS": "0",
           "DIGEST_TRIGGER_WORD": "", "DIGEST_TRIGGER_KINDS": ""}
    env.update({k: str(v) for k, v in over.items()})
    return d.Config.from_env(env)


def agent(cfg, sfs, claude, now=1000.0, out=None):
    clock = {"t": now}
    printed = [] if out is None else out
    a = d.DigestAgent(cfg, sfs, d.Summarizer(cfg, client=claude), identity="digest-bot",
                      out=printed.append, clock=lambda: clock["t"])
    return a, clock, printed


# ── parsing parley rows ──────────────────────────────────────────────────

def test_parse_post_reads_object_and_string_content():
    row = post_row("close", "done", content={"outcome": "resolved"}, reply_to="01CLAIM", cc="bob, carol")
    p = d.parse_post(row, 7)
    assert (p.kind, p.text, p.outcome, p.reply_to, p.cc, p.position) == \
        ("post.close", "done", "resolved", "01CLAIM", ["bob", "carol"], 7)

    row["content"] = json.dumps(row["content"])  # how the member hands a JSON column back
    assert d.parse_post(row, 7).text == "done"


def test_parse_post_skips_non_posts():
    assert d.parse_post({"kind": "assistant.text", "content": {"text": "x"}}, 0) is None
    assert d.parse_post({"kind": "meta.summary"}, 0) is None


def test_speaker_names_handle_and_identity():
    assert d.parse_post(post_row(who="alice", participant="reviewer"), 0).speaker == "reviewer (alice)"


def test_ulid_shape_and_derivation():
    u = d.ulid(1_700_000_000_000, bytes(10))
    assert len(u) == 26 and set(u) <= set(d._CROCKFORD) and u[0] in "01234567"
    assert d.derived_ulid(5, "k") == d.derived_ulid(5, "k") != d.derived_ulid(5, "other")
    # Time-sortable: a later millisecond sorts later.
    assert d.ulid(2, bytes(10)) > d.ulid(1, b"\xff" * 10)


# ── triggers ─────────────────────────────────────────────────────────────

def test_due_rules(tmp_path):
    posts = [d.parse_post(post_row(text=f"m{i}"), i) for i in range(3)]

    cfg = config(tmp_path)
    assert d.due(cfg, posts, 0, 10**9) is None, "every trigger off: never due"
    assert d.due(config(tmp_path, DIGEST_TRIGGER_POSTS=3), posts, 0, 0) == "volume"
    assert d.due(config(tmp_path, DIGEST_TRIGGER_POSTS=4), posts, 0, 0) is None
    assert d.due(config(tmp_path, DIGEST_CADENCE="1h"), posts, 0, 3599) is None
    assert d.due(config(tmp_path, DIGEST_CADENCE="1h"), posts, 0, 3600) == "cadence"
    assert d.due(config(tmp_path, DIGEST_CADENCE="1h"), [], 0, 10**9) is None, "nothing pending: never due"

    mention = posts + [d.parse_post(post_row(text="can we get an @Digest please"), 3)]
    assert d.due(config(tmp_path, DIGEST_TRIGGER_WORD="@digest"), mention, 0, 0) == "mention"

    addressed = posts + [d.parse_post(post_row(text="summary for standup please", to="digest"), 3)]
    assert d.due(config(tmp_path, DIGEST_TRIGGER_WORD="@digest"), addressed, 0, 0) == "mention"

    request = posts + [d.parse_post(post_row("request", "own the changelog?"), 3)]
    assert d.due(config(tmp_path, DIGEST_TRIGGER_KINDS="request"), request, 0, 0) == "kind"
    assert d.due(config(tmp_path, DIGEST_TRIGGER_KINDS="request"), posts, 0, 0) is None


def test_parse_duration():
    assert d.parse_duration("hourly") == 3600 and d.parse_duration("daily") == 86400
    assert d.parse_duration("30m") == 1800 and d.parse_duration("90") == 90
    assert d.parse_duration("off") is None
    with pytest.raises(ValueError):
        d.parse_duration("weekly-ish")


# ── bounding the input ───────────────────────────────────────────────────

def test_render_post_trims_long_text_and_keeps_work_fields():
    p = d.parse_post(post_row("move", "x" * 500, content={"stage": "review"}, reply_to="01C"), 4)
    line = d.render_post(p, 100)
    assert line.startswith("[@4 ") and "move by alice" in line and "reply-to 01C" in line
    assert "[stage=review]" in line and "[... 400 more characters cut]" in line
    assert line.count("x") == 100


def test_chunk_entries_keeps_order_and_bound():
    entries = [f"entry-{i}-" + "y" * 40 for i in range(20)]
    chunks = d.chunk_entries(entries, 200)
    assert [e for c in chunks for e in c] == entries, "order kept, nothing lost or split"
    assert all(sum(len(e) + 2 for e in c) <= 200 + 2 for c in chunks)
    assert d.chunk_entries(["z" * 500], 100) == [["z" * 500]], "an oversize entry gets its own chunk"


# ── the prompt ───────────────────────────────────────────────────────────

def test_single_chunk_prompt(tmp_path):
    cfg = config(tmp_path, DIGEST_MODEL="claude-test-model")
    claude = FakeClaude(replies=["## Summary\nthe digest"])
    posts = [d.parse_post(post_row("request", "own the changelog?", who="alice"), 0),
             d.parse_post(post_row("claim", "mine", who="bob", reply_to="01REQ"), 1)]
    out = d.Summarizer(cfg, client=claude).digest("planning", posts)

    assert out == "## Summary\nthe digest", "only the text block is returned, not thinking"
    assert len(claude.requests) == 1
    req = claude.requests[0]
    assert req["model"] == "claude-test-model"
    assert req["system"] == [{"type": "text", "text": d.SYSTEM_PROMPT, "cache_control": {"type": "ephemeral"}}]
    assert req["fallbacks"] == "default" and req["betas"] == ["server-side-fallback-2026-07-01"]
    assert "temperature" not in req and "thinking" not in req
    user = req["messages"][0]["content"]
    assert "Channel: planning" in user and "posts @0 to @1 (2 posts)" in user
    assert "request by alice (alice)" in user and "claim by bob (bob) reply-to 01REQ" in user
    for section in ("## Decisions", "## Open questions", "## Work", "## Waiting on"):
        assert section in d.SYSTEM_PROMPT


def test_default_model_is_opus_5_5(tmp_path):
    assert config(tmp_path).model == "claude-opus-5-5"


def test_long_window_is_map_reduced(tmp_path):
    cfg = config(tmp_path, DIGEST_CHUNK_CHARS=300, DIGEST_MAX_POST_CHARS=100)
    claude = FakeClaude()
    posts = [d.parse_post(post_row(text="w" * 150), i) for i in range(8)]
    d.Summarizer(cfg, client=claude).digest("planning", posts)

    parts = len(d.chunk_entries([d.render_post(p, 100) for p in posts], 300))
    assert parts > 1
    assert len(claude.requests) == parts + 1, "one request per part, then one to merge"
    assert f"part 1 of {parts}" in claude.requests[0]["messages"][0]["content"]
    final = claude.requests[-1]["messages"][0]["content"]
    assert "Notes on part 1" in final and "Write the digest of the whole window" in final


def test_max_chunks_keeps_the_newest_and_says_so(tmp_path):
    cfg = config(tmp_path, DIGEST_CHUNK_CHARS=300, DIGEST_MAX_POST_CHARS=100, DIGEST_MAX_CHUNKS=2)
    claude = FakeClaude()
    posts = [d.parse_post(post_row(text=f"post-{i} " + "w" * 140), i) for i in range(10)]
    d.Summarizer(cfg, client=claude).digest("planning", posts)

    assert len(claude.requests) == 3, "two parts kept, then the merge"
    sent = "".join(r["messages"][0]["content"] for r in claude.requests[:2])
    assert "post-9 " in sent and "post-0 " not in sent
    assert "older ones are left out" in claude.requests[0]["messages"][0]["content"]


def test_refusal_raises(tmp_path):
    cfg = config(tmp_path)
    with pytest.raises(RuntimeError):
        d.Summarizer(cfg, client=FakeClaude(stop_reason="refusal")).digest(
            "planning", [d.parse_post(post_row(), 0)])


# ── the loop: cursor, persistence, posting ───────────────────────────────

def test_cursor_advances_and_survives_a_restart(tmp_path):
    sfs = FakeStatefs()
    ns = sfs.add_channel("planning")
    sfs.append(ns, [post_row(text=f"m{i}") for i in range(5)])
    cfg = config(tmp_path, DIGEST_TRIGGER_POSTS=3)

    claude = FakeClaude()
    a, clock, printed = agent(cfg, sfs, claude)
    assert len(a.poll()) == 1 and len(printed) == 1
    assert json.load(open(cfg.state_path))["channels"][ns]["cursor"] == 5

    # A restart with nothing new: no digest, nothing re-summarised.
    claude2 = FakeClaude()
    b, _, printed2 = agent(cfg, sfs, claude2)
    assert b.poll() == [] and claude2.requests == [] and printed2 == []

    # Two new posts: under the threshold of three, so nothing yet...
    sfs.append(ns, [post_row(text="n1"), post_row(text="n2")])
    assert b.poll() == []
    # ...and the third fires it, covering exactly the three new posts.
    sfs.append(ns, [post_row(text="n3")])
    done = b.poll()
    assert len(done) == 1 and done[0]["window"]["from"] == 5 and done[0]["window"]["to"] == 8
    user = claude2.requests[0]["messages"][0]["content"]
    assert "n1" in user and "n3" in user and "m4" not in user


def test_polls_read_only_new_rows(tmp_path):
    sfs = FakeStatefs()
    ns = sfs.add_channel("planning")
    sfs.append(ns, [post_row(text="a")])
    a, _, _ = agent(config(tmp_path, DIGEST_TRIGGER_POSTS=100), sfs, FakeClaude())
    a.poll()
    sfs.append(ns, [post_row(text="b")])
    a.poll()
    assert [(s, e) for _, s, e in sfs.scans] == [(0, 1), (1, 2)]


def test_first_sight_starts_lookback_posts_back(tmp_path):
    sfs = FakeStatefs()
    ns = sfs.add_channel("planning")
    sfs.append(ns, [post_row(text=f"old{i}") for i in range(10)])
    claude = FakeClaude()
    a, _, _ = agent(config(tmp_path, DIGEST_FIRST_LOOKBACK=3), sfs, claude)
    a.poll(force=True)
    user = claude.requests[0]["messages"][0]["content"]
    assert "posts @7 to @9 (3 posts)" in user and "old6" not in user


def test_digest_posts_a_report_row_and_skips_its_own(tmp_path):
    sfs = FakeStatefs()
    src = sfs.add_channel("planning")
    dst = sfs.add_channel("digests")
    sfs.append(src, [post_row("request", "own the changelog?"), post_row("claim", "mine", who="bob")])
    cfg = config(tmp_path, DIGEST_CHANNELS="*", DIGEST_POST_TO="digests")
    claude = FakeClaude(replies=["## Summary\nchangelog claimed by bob"])
    a, _, printed = agent(cfg, sfs, claude)

    done = a.poll(force=True)
    assert len(done) == 1 and printed == [], "posted, not printed"
    row = sfs.namespaces[dst]["rows"][-1]
    assert row["kind"] == "post.report" and row["participant"] == "digest" and row["identity"] == "digest-bot"
    assert row["source"] == "channel-digest" and row["thread"] == row["event_id"] and row["tags"] == ["digest"]
    content = json.loads(row["content"])
    assert content["text"].startswith("# Digest of planning") and "changelog claimed by bob" in content["text"]
    assert content["digest"]["from"] == 0 and content["digest"]["to"] == 2

    # The digests channel now holds our own report: it is never summarised.
    assert d.parse_post(row, 0).kind == "post.report"
    claude.requests.clear()
    assert a.poll(force=True) == [] and claude.requests == []


def test_a_failed_summary_keeps_the_cursor(tmp_path):
    sfs = FakeStatefs()
    ns = sfs.add_channel("planning")
    sfs.append(ns, [post_row()])
    cfg = config(tmp_path)
    a, _, _ = agent(cfg, sfs, FakeClaude(stop_reason="refusal"))
    assert a.poll(force=True) == []
    assert not os.path.exists(cfg.state_path) or json.load(open(cfg.state_path))["channels"].get(ns) is None

    b, _, _ = agent(cfg, sfs, FakeClaude())
    assert len(b.poll(force=True)) == 1, "the same window is retried, not skipped"


def test_send_digest_failure_does_not_stop_the_loop(tmp_path, monkeypatch):
    sfs = FakeStatefs()
    ns = sfs.add_channel("planning")
    sfs.append(ns, [post_row()])
    monkeypatch.setattr(d, "send_digest", lambda _: (_ for _ in ()).throw(OSError("smtp down")))
    a, _, _ = agent(config(tmp_path), sfs, FakeClaude())
    assert len(a.poll(force=True)) == 1
    assert json.load(open(a.cfg.state_path))["channels"][ns]["cursor"] == 1
