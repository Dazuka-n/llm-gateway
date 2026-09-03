"""One-file mock LLM upstream: Anthropic /v1/messages and OpenAI /v1/chat/completions,
streaming and non-streaming. Stdlib only.

Env: PORT (9000), FAIL_RATE (0.0, probability of a 529/503/429 per request),
LATENCY_MS (20, delay before first byte), CHUNKS (8), PROVIDER_NAME (mock).
"""
import json
import os
import random
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PORT = int(os.environ.get("PORT", "9000"))
FAIL_RATE = float(os.environ.get("FAIL_RATE", "0"))
LATENCY_MS = int(os.environ.get("LATENCY_MS", "20"))
CHUNKS = int(os.environ.get("CHUNKS", "8"))
NAME = os.environ.get("PROVIDER_NAME", "mock")
WORDS = ["Hello", " from", " the", " mock", " upstream", ".", " Have", " a", " nice", " day", "."]
IN_TOK, OUT_TOK = 42, 11


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_):  # quiet
        pass

    def _json(self, code, obj):
        body = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("X-Mock-Provider", NAME)
        self.end_headers()
        self.wfile.write(body)

    def _sse_start(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Transfer-Encoding", "chunked")
        self.send_header("X-Mock-Provider", NAME)
        self.end_headers()

    def _chunk(self, s):
        data = s.encode()
        self.wfile.write(f"{len(data):x}\r\n".encode() + data + b"\r\n")
        self.wfile.flush()

    def _end(self):
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()

    def do_GET(self):
        if self.path == "/healthz":
            return self._json(200, {"ok": True, "provider": NAME})
        self._json(404, {"error": "not found"})

    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        try:
            req = json.loads(self.rfile.read(n) or b"{}")
        except json.JSONDecodeError:
            return self._json(400, {"error": "bad json"})
        if random.random() < FAIL_RATE:
            code = random.choice([529, 503, 429])
            return self._json(code, {"type": "error", "error": {"type": "overloaded_error", "message": "mock chaos"}})
        time.sleep(LATENCY_MS / 1000)
        model = req.get("model", "mock-model")
        stream = bool(req.get("stream"))
        if self.path == "/v1/messages":
            return self.anthropic_stream(model) if stream else self.anthropic(model)
        if self.path == "/v1/chat/completions":
            return self.openai_stream(model) if stream else self.openai(model)
        self._json(404, {"error": "not found"})

    # --- Anthropic ---
    def anthropic(self, model):
        self._json(200, {
            "id": "msg_mock", "type": "message", "role": "assistant", "model": model,
            "content": [{"type": "text", "text": "".join(WORDS)}],
            "stop_reason": "end_turn",
            "usage": {"input_tokens": IN_TOK, "output_tokens": OUT_TOK},
        })

    def anthropic_stream(self, model):
        self._sse_start()

        def ev(t, d):
            self._chunk(f"event: {t}\ndata: {json.dumps(d)}\n\n")

        ev("message_start", {"type": "message_start", "message": {
            "id": "msg_mock", "type": "message", "role": "assistant", "model": model, "content": [],
            "usage": {"input_tokens": IN_TOK, "output_tokens": 1}}})
        ev("content_block_start", {"type": "content_block_start", "index": 0,
                                   "content_block": {"type": "text", "text": ""}})
        for w in WORDS[:CHUNKS]:
            ev("content_block_delta", {"type": "content_block_delta", "index": 0,
                                       "delta": {"type": "text_delta", "text": w}})
        ev("content_block_stop", {"type": "content_block_stop", "index": 0})
        ev("message_delta", {"type": "message_delta", "delta": {"stop_reason": "end_turn"},
                             "usage": {"output_tokens": OUT_TOK}})
        ev("message_stop", {"type": "message_stop"})
        self._end()

    # --- OpenAI ---
    def openai(self, model):
        self._json(200, {
            "id": "chatcmpl-mock", "object": "chat.completion", "created": int(time.time()), "model": model,
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "".join(WORDS)},
                         "finish_reason": "stop"}],
            "usage": {"prompt_tokens": IN_TOK, "completion_tokens": OUT_TOK, "total_tokens": IN_TOK + OUT_TOK},
        })

    def openai_stream(self, model):
        self._sse_start()
        base = {"id": "chatcmpl-mock", "object": "chat.completion.chunk", "created": int(time.time()), "model": model}
        for w in WORDS[:CHUNKS]:
            self._chunk("data: " + json.dumps({**base, "choices": [
                {"index": 0, "delta": {"content": w}, "finish_reason": None}]}) + "\n\n")
        self._chunk("data: " + json.dumps({**base, "choices": [
            {"index": 0, "delta": {}, "finish_reason": "stop"}]}) + "\n\n")
        # usage chunk, as sent when stream_options.include_usage is set (ADR-004)
        self._chunk("data: " + json.dumps({**base, "choices": [], "usage": {
            "prompt_tokens": IN_TOK, "completion_tokens": OUT_TOK, "total_tokens": IN_TOK + OUT_TOK}}) + "\n\n")
        self._chunk("data: [DONE]\n\n")
        self._end()


if __name__ == "__main__":
    print(f"mock-upstream {NAME} on :{PORT} fail_rate={FAIL_RATE} latency={LATENCY_MS}ms", flush=True)
    ThreadingHTTPServer(("", PORT), Handler).serve_forever()
