"""A stand-in for the Claude Messages API, for running the agent end to end
without an API key. Never point a real key at it; any non-empty string
works as ANTHROPIC_API_KEY.

    python tests/fake_anthropic.py --port 28999 --log /tmp/fake-claude.jsonl
    ANTHROPIC_BASE_URL=http://127.0.0.1:28999 ANTHROPIC_API_KEY=fake python digest.py --once

It answers POST /v1/messages with a streamed message whose text is a
canned digest built from the transcript's post headers, and appends each
request body (never its headers) to --log, so a test can check what the
agent sent: the model, the cached system prompt, the fallbacks.
"""

import argparse
import json
import re
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


def canned_digest(body):
    user = body["messages"][-1]["content"]
    if isinstance(user, list):
        user = "".join(b.get("text", "") for b in user)

    heads = re.findall(r"^\[@(\d+) \S+\] (.+?):$", user, flags=re.M)
    lines = [f"- @{pos} {head}" for pos, head in heads] or ["- (notes from earlier parts)"]
    return ("## Summary\nA canned digest from the fake Messages API: "
            f"{len(heads)} posts in this request.\n\n## Decisions\nNone.\n\n## Open questions\nNone.\n\n"
            "## Work\n" + "\n".join(lines) + "\n\n## Waiting on\nNone.")


class Handler(BaseHTTPRequestHandler):
    log_path = None

    def log_message(self, *_):
        pass

    def _read_body(self):
        """The request body, sent with a Content-Length or chunked."""
        if self.headers.get("Content-Length"):
            return self.rfile.read(int(self.headers["Content-Length"]))

        out = b""
        while True:
            size = int(self.rfile.readline().strip() or b"0", 16)
            if size == 0:
                self.rfile.readline()
                return out
            out += self.rfile.read(size)
            self.rfile.readline()

    def do_POST(self):
        authed = self.headers.get("x-api-key") or self.headers.get("authorization")
        if not self.path.startswith("/v1/messages") or not authed:
            self.send_response(404 if not self.path.startswith("/v1/messages") else 401)
            self.end_headers()
            return

        body = json.loads(self._read_body())
        if self.log_path:
            with open(self.log_path, "a") as f:
                f.write(json.dumps({"path": self.path, "beta": self.headers.get("anthropic-beta"), "body": body}) + "\n")

        text = canned_digest(body)
        events = [
            ("message_start", {"type": "message_start", "message": {
                "id": "msg_fake", "type": "message", "role": "assistant", "model": body.get("model"),
                "content": [], "stop_reason": None, "stop_sequence": None,
                "usage": {"input_tokens": len(json.dumps(body)) // 4, "output_tokens": 0}}}),
            ("content_block_start", {"type": "content_block_start", "index": 0,
                                     "content_block": {"type": "text", "text": ""}}),
            ("content_block_delta", {"type": "content_block_delta", "index": 0,
                                     "delta": {"type": "text_delta", "text": text}}),
            ("content_block_stop", {"type": "content_block_stop", "index": 0}),
            ("message_delta", {"type": "message_delta", "delta": {"stop_reason": "end_turn", "stop_sequence": None},
                               "usage": {"output_tokens": len(text) // 4}}),
            ("message_stop", {"type": "message_stop"}),
        ]
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for name, data in events:
            self.wfile.write(f"event: {name}\ndata: {json.dumps(data)}\n\n".encode())
        self.wfile.flush()


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=28999)
    ap.add_argument("--log", default="")
    args = ap.parse_args()
    Handler.log_path = args.log or None
    print(f"fake Messages API on http://{args.host}:{args.port}", flush=True)
    ThreadingHTTPServer((args.host, args.port), Handler).serve_forever()


if __name__ == "__main__":
    main()
