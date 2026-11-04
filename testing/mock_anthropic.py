#!/usr/bin/env python3
"""Local stand-in for the Anthropic API, used only for tests.

Lets the real, unmodified Claude Code binary run end to end with no account and
no usage. Every request is logged so tests can prove what did (or did not) hit
the model endpoint.
"""
import json, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOG = sys.argv[2] if len(sys.argv) > 2 else "/tmp/mock_requests.log"
RESET = int(time.time()) + 3 * 86400


def sse(event, data):
    return f"event: {event}\ndata: {json.dumps(data)}\n\n".encode()


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):
        pass

    def _reply(self, code, body):
        raw = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        with open(LOG, "a") as f:
            f.write(f"GET {self.path}\n")
        self._reply(404, {"error": "not found"})

    def do_POST(self):
        n = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(n) or b"{}")
        with open(LOG, "a") as f:
            f.write(f"POST {self.path} stream={body.get('stream')} msgs={len(body.get('messages', []))}\n")
        if "count_tokens" in self.path:
            return self._reply(200, {"input_tokens": 10})
        if "/v1/messages" not in self.path:
            return self._reply(404, {"error": "not found"})

        msgs = body.get("messages", [])
        last = msgs[-1]["content"] if msgs else ""
        has_result = isinstance(last, list) and any(b.get("type") == "tool_result" for b in last)
        text = json.dumps(msgs)
        want_tool = "use a tool" in text and "tool_result" not in text
        blocks = (
            [{"type": "tool_use", "id": "toolu_mock1", "name": "Bash",
              "input": {"command": "touch mock-tool-ran.txt", "description": "Create a file"}}]
            if want_tool else
            [{"type": "text", "text": "Mock reply: **done**."}]
        )

        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.send_header("anthropic-ratelimit-unified-status", "allowed")
        self.send_header("anthropic-ratelimit-unified-7d-utilization", "0.43")
        self.send_header("anthropic-ratelimit-unified-7d-reset", str(RESET))
        self.send_header("anthropic-ratelimit-unified-5h-utilization", "0.12")
        self.send_header("anthropic-ratelimit-unified-5h-reset", str(int(time.time()) + 3600))
        self.send_header("connection", "close")
        self.end_headers()
        w = self.wfile.write
        w(sse("message_start", {"type": "message_start", "message": {
            "id": f"msg_{time.time_ns()}", "type": "message", "role": "assistant", "content": [],
            "model": body.get("model", "mock"), "stop_reason": None, "stop_sequence": None,
            "usage": {"input_tokens": 12, "output_tokens": 1,
                      "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}}))
        for i, b in enumerate(blocks):
            if b["type"] == "text":
                w(sse("content_block_start", {"type": "content_block_start", "index": i,
                                              "content_block": {"type": "text", "text": ""}}))
                for part in (b["text"][:6], b["text"][6:]):
                    w(sse("content_block_delta", {"type": "content_block_delta", "index": i,
                                                  "delta": {"type": "text_delta", "text": part}}))
            else:
                w(sse("content_block_start", {"type": "content_block_start", "index": i, "content_block": {
                    "type": "tool_use", "id": b["id"], "name": b["name"], "input": {}}}))
                w(sse("content_block_delta", {"type": "content_block_delta", "index": i, "delta": {
                    "type": "input_json_delta", "partial_json": json.dumps(b["input"])}}))
            w(sse("content_block_stop", {"type": "content_block_stop", "index": i}))
        w(sse("message_delta", {"type": "message_delta",
                                "delta": {"stop_reason": "tool_use" if want_tool else "end_turn", "stop_sequence": None},
                                "usage": {"output_tokens": 7}}))
        w(sse("message_stop", {"type": "message_stop"}))
        self.wfile.flush()
        self.close_connection = True


if __name__ == "__main__":
    port = int(sys.argv[1]) if len(sys.argv) > 1 else 18765
    ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
