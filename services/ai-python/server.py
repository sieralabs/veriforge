"""Minimal AI service boundary; model provider integration comes next."""

import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    def send_json(self, status: int, payload: dict) -> None:
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            self.send_json(200, {"service": "ai-python", "status": "ok"})
            return
        self.send_json(404, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        if self.path != "/v1/analyze":
            self.send_json(404, {"error": "not found"})
            return
        length = int(self.headers.get("Content-Length", "0"))
        try:
            job = json.loads(self.rfile.read(length))
            if not job.get("job_id"):
                raise ValueError("job_id is required")
        except (ValueError, json.JSONDecodeError):
            self.send_json(400, {"error": "invalid review job"})
            return
        self.send_json(200, {"job_id": job["job_id"], "status": "completed", "findings": []})

    def log_message(self, format: str, *args: object) -> None:
        print(f"[ai-python] {format % args}")


if __name__ == "__main__":
    print("veriforge AI service listening on :8090")
    ThreadingHTTPServer(("", 8090), Handler).serve_forever()
