"""HTTP boundary for the Veriforge AI review pipeline."""

from __future__ import annotations

import json
import logging
import math
import os
import socket
import threading
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from review_pipeline import ReviewPipeline

MAX_BODY_BYTES = 1_048_576
VALID_MODES = frozenset({"review", "security", "qa"})
REQUIRED_JOB_FIELDS = frozenset({"job_id", "repository", "commit_sha", "mode"})
LOGGER = logging.getLogger("veriforge.ai")
PIPELINE = ReviewPipeline()


class InvalidReviewJob(ValueError):
    """Raised when a request does not satisfy the review-job contract."""


def _validate_string(value: Any, field: str, *, min_length: int = 1) -> str:
    if not isinstance(value, str) or len(value) < min_length:
        raise InvalidReviewJob(f"invalid {field}")
    return value


def validate_review_job(value: Any) -> dict[str, Any]:
    """Validate and return a review job without trusting model or client data."""
    if not isinstance(value, dict):
        raise InvalidReviewJob("review job must be an object")
    if set(value) - (REQUIRED_JOB_FIELDS | {"pull_request", "files"}):
        raise InvalidReviewJob("unsupported review job field")
    if not REQUIRED_JOB_FIELDS.issubset(value):
        raise InvalidReviewJob("missing required review job field")
    job = {
        "job_id": _validate_string(value["job_id"], "job_id"),
        "repository": _validate_string(value["repository"], "repository"),
        "commit_sha": _validate_string(value["commit_sha"], "commit_sha", min_length=7),
        "mode": value["mode"],
    }
    if not isinstance(job["mode"], str) or job["mode"] not in VALID_MODES:
        raise InvalidReviewJob("invalid mode")
    if "pull_request" in value:
        pull_request = value["pull_request"]
        if isinstance(pull_request, bool) or not isinstance(pull_request, (int, float)):
            raise InvalidReviewJob("invalid pull_request")
        if isinstance(pull_request, float):
            if not math.isfinite(pull_request) or not pull_request.is_integer():
                raise InvalidReviewJob("invalid pull_request")
            pull_request = int(pull_request)
        if pull_request < 1:
            raise InvalidReviewJob("invalid pull_request")
        job["pull_request"] = pull_request
    if "files" in value:
        files = value["files"]
        if not isinstance(files, list) or any(not isinstance(path, str) for path in files):
            raise InvalidReviewJob("invalid files")
        job["files"] = files
    return job


def result_for(job: dict[str, Any]) -> dict[str, Any]:
    return PIPELINE.run(job)


class Handler(BaseHTTPRequestHandler):
    server_version = "VeriforgeAI/0.1"

    def send_json(self, status: int | HTTPStatus, payload: dict[str, Any]) -> None:
        body = json.dumps(payload, separators=(",", ":"), ensure_ascii=True).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            LOGGER.debug("client disconnected before response was written")

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            self.send_json(HTTPStatus.OK, {"service": "ai-python", "status": "ok"})
            return
        self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        if self.path != "/v1/analyze":
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return
        try:
            length_headers = self.headers.get_all("Content-Length", [])
            if len(length_headers) != 1:
                raise InvalidReviewJob("missing content length")
            length_header = length_headers[0]
            if not length_header or any(char < "0" or char > "9" for char in length_header):
                raise InvalidReviewJob("invalid content length")
            length = int(length_header)
            if length > MAX_BODY_BYTES:
                self.send_json(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, {"error": "request too large"})
                return
            raw_body = self.rfile.read(length)
            if len(raw_body) != length:
                raise InvalidReviewJob("incomplete request body")
            job = validate_review_job(json.loads(raw_body.decode("utf-8")))
        except (UnicodeDecodeError, json.JSONDecodeError, InvalidReviewJob, ValueError):
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid review job"})
            return
        self.send_json(HTTPStatus.OK, result_for(job))

    def log_message(self, format: str, *args: object) -> None:
        LOGGER.info("%s - %s", self.address_string(), format % args)


class RequestTimeoutHTTPServer(ThreadingHTTPServer):
    request_timeout = 10.0
    max_workers = 32
    concurrency_acquire_timeout = 0.1

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        self._concurrency_slots = threading.BoundedSemaphore(self.max_workers)
        self._admitted_requests: set[int] = set()
        self._admitted_requests_lock = threading.Lock()
        super().__init__(*args, **kwargs)

    @staticmethod
    def _is_healthz_request(request: socket.socket) -> bool:
        """Identify the liveness route without consuming the request bytes.

        Admission happens before ``BaseHTTPRequestHandler`` parses a request.
        Peek only at the request line so liveness remains available even when
        all worker slots are occupied; the handler still performs authoritative
        request parsing and exact-target routing.
        """
        try:
            request_line = request.recv(4096, socket.MSG_PEEK).split(b"\\r\\n", 1)[0]
            method, target, _version = request_line.split(b" ", 2)
        except (OSError, ValueError):
            return False
        return method == b"GET" and target == b"/healthz"

    def process_request(self, request: socket.socket, client_address: Any) -> None:
        if self._is_healthz_request(request):
            super().process_request(request, client_address)
            return
        if not self._concurrency_slots.acquire(timeout=self.concurrency_acquire_timeout):
            response = (
                b"HTTP/1.0 503 Service Unavailable\r\n"
                b"Content-Type: application/json\r\n"
                b"Content-Length: 23\r\n"
                b"Connection: close\r\n"
                b"\r\n"
                b'{"error":"server busy"}'
            )
            try:
                request.sendall(response)
                request.shutdown(socket.SHUT_WR)
            except (BrokenPipeError, ConnectionResetError, OSError):
                LOGGER.debug("client disconnected before busy response was written")
            finally:
                request.close()
            return
        try:
            with self._admitted_requests_lock:
                self._admitted_requests.add(id(request))
            super().process_request(request, client_address)
        except BaseException:
            with self._admitted_requests_lock:
                self._admitted_requests.discard(id(request))
            self._concurrency_slots.release()
            raise

    def process_request_thread(self, request: socket.socket, client_address: Any) -> None:
        with self._admitted_requests_lock:
            admitted = id(request) in self._admitted_requests
        try:
            super().process_request_thread(request, client_address)
        finally:
            if admitted:
                with self._admitted_requests_lock:
                    self._admitted_requests.discard(id(request))
                self._concurrency_slots.release()

    def get_request(self) -> tuple[socket.socket, Any]:
        request, client_address = super().get_request()
        request.settimeout(self.request_timeout)
        return request, client_address


def main() -> None:
    logging.basicConfig(level=os.getenv("VERIFORGE_LOG_LEVEL", "INFO"))
    host = os.getenv("VERIFORGE_AI_HOST", "")
    try:
        port = int(os.getenv("VERIFORGE_AI_PORT", "8090"))
    except ValueError as exc:
        raise SystemExit("VERIFORGE_AI_PORT must be an integer") from exc
    if not 1 <= port <= 65535:
        raise SystemExit("VERIFORGE_AI_PORT must be between 1 and 65535")
    server = RequestTimeoutHTTPServer((host, port), Handler)
    LOGGER.info("veriforge AI service listening on port %d", port)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        LOGGER.info("shutting down")
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
