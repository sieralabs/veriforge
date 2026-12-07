"""HTTP boundary for the Veriforge AI review pipeline."""

from __future__ import annotations

import json
import logging
import math
import os
import socket
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from review_pipeline import ReviewPipeline
from observability import METRICS, correlation_id, emit, timed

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
        self.send_header("X-Request-Id", self.request_id)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            LOGGER.debug("client disconnected before response was written")

    def do_GET(self) -> None:  # noqa: N802
        self.request_id = correlation_id(self.headers.get("X-Request-Id"))
        if self.path == "/healthz":
            self.send_json(HTTPStatus.OK, {"service": "ai-python", "status": "ok"})
            return
        if self.path == "/readyz":
            self.send_json(HTTPStatus.OK, {"service": "ai-python", "status": "ready"})
            return
        if self.path == "/metrics":
            self.send_json(HTTPStatus.OK, METRICS.snapshot())
            return
        self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        self.request_id = correlation_id(self.headers.get("X-Request-Id"))
        started = timed()
        METRICS.inc("request_count")
        emit("request_started", request_id=self.request_id, method="POST", path=self.path)
        if self.path != "/v1/analyze":
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return
        try:
            length_header = self.headers.get("Content-Length")
            if length_header is None:
                raise InvalidReviewJob("missing content length")
            length = int(length_header)
            if length < 0:
                raise InvalidReviewJob("invalid content length")
            if length > MAX_BODY_BYTES:
                self.send_json(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, {"error": "request too large"})
                return
            raw_body = self.rfile.read(length)
            if len(raw_body) != length:
                raise InvalidReviewJob("incomplete request body")
            job = validate_review_job(json.loads(raw_body.decode("utf-8")))
        except (UnicodeDecodeError, json.JSONDecodeError, InvalidReviewJob, ValueError):
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid review job"})
            METRICS.inc("failure_count")
            return
        METRICS.inc("queue_depth", 1)
        try:
            result = result_for(job)
        finally:
            METRICS.inc("queue_depth", -1)
            METRICS.observe_latency(timed() - started)
        if result.get("status") == "failed":
            METRICS.inc("failure_count")
        emit("request_finished", request_id=self.request_id, method="POST", path=self.path, status=result.get("status"))
        self.send_json(HTTPStatus.OK, result)

    def log_message(self, format: str, *args: object) -> None:
        LOGGER.info("%s - %s", self.address_string(), format % args)


class RequestTimeoutHTTPServer(ThreadingHTTPServer):
    request_timeout = 10.0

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
