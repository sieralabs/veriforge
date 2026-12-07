"""HTTP boundary for the Veriforge AI review pipeline."""

from __future__ import annotations

import json
import logging
import math
import os
import queue
import select
import socket
import threading
import time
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
    block_on_close = False
    request_timeout = 10.0
    concurrency_acquire_timeout = 0.1
    max_workers = 32
    classifier_workers = 4
    classifier_queue_size = 128
    health_workers = 8
    health_classification_queue_size = 16
    health_probe_timeout = 0.1

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        self._concurrency_slots = threading.BoundedSemaphore(self.max_workers)
        self._health_slots = threading.BoundedSemaphore(self.health_workers)
        self._admitted_requests: set[int] = set()
        self._health_request_ids: set[int] = set()
        self._admitted_requests_lock = threading.Lock()
        self._classification_queue: queue.Queue[tuple[socket.socket, Any] | None] = queue.Queue(
            maxsize=self.classifier_queue_size
        )
        self._health_classification_queue: queue.Queue[tuple[socket.socket, Any]] = queue.Queue(
            maxsize=self.health_classification_queue_size
        )
        self._closing = threading.Event()
        super().__init__(*args, **kwargs)
        self.daemon_threads = True
        self._classifier_threads = [
            threading.Thread(target=self._classify_requests, name="ai-http-classifier", daemon=True)
            for _ in range(self.classifier_workers)
        ]
        for worker in self._classifier_threads:
            worker.start()

    @staticmethod
    def _is_healthz_request(request: socket.socket, timeout: float) -> bool:
        """Classify a complete request-line without blocking the accept loop.

        The read is performed only by a fixed classifier worker and uses readiness
        plus a socket timeout.  Bytes remain available to BaseHTTPRequestHandler.
        """
        try:
            deadline = time.monotonic() + timeout
            while True:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    return False
                ready, _, _ = select.select((request,), (), (), remaining)
                if not ready:
                    return False
                peeked = request.recv(4096, socket.MSG_PEEK | socket.MSG_DONTWAIT)
                if b"\r\n" not in peeked:
                    # A partial request remains readable while it is being peeked.
                    # Yield before polling again instead of busy-spinning until the
                    # probe deadline while waiting for the rest of the request line.
                    time.sleep(min(0.005, max(0.0, deadline - time.monotonic())))
                    continue
                request_line = peeked.split(b"\r\n", 1)[0]
                method, target, _version = request_line.split(b" ", 2)
                break
        except (OSError, ValueError):
            return False
        return method == b"GET" and target == b"/healthz"

    @staticmethod
    def _busy_response() -> bytes:
        return (
            b"HTTP/1.0 503 Service Unavailable\r\n"
            b"Content-Type: application/json\r\n"
            b"Content-Length: 23\r\n"
            b"Connection: close\r\n\r\n"
            b'{"error":"server busy"}'
        )

    def _reject_busy(self, request: socket.socket) -> None:
        try:
            request.sendall(self._busy_response())
            request.shutdown(socket.SHUT_WR)
        except (BrokenPipeError, ConnectionResetError, OSError):
            LOGGER.debug("client disconnected before busy response was written")
        finally:
            request.close()

    def _classify_requests(self) -> None:
        while True:
            try:
                item = self._health_classification_queue.get_nowait()
                item_queue = self._health_classification_queue
            except queue.Empty:
                try:
                    item = self._classification_queue.get(timeout=0.01)
                    item_queue = self._classification_queue
                except queue.Empty:
                    continue
            try:
                if item is None:
                    return
                request, client_address = item
                if item_queue is self._health_classification_queue or self._is_healthz_request(
                    request, self.health_probe_timeout
                ):
                    if not self._health_slots.acquire(blocking=False):
                        self._reject_busy(request)
                        continue
                    with self._admitted_requests_lock:
                        self._health_request_ids.add(id(request))
                    try:
                        super().process_request(request, client_address)
                    except Exception:
                        with self._admitted_requests_lock:
                            self._health_request_ids.discard(id(request))
                        self._health_slots.release()
                        LOGGER.exception("failed to dispatch health request")
                        self._reject_busy(request)
                else:
                    if not self._concurrency_slots.acquire(timeout=self.concurrency_acquire_timeout):
                        self._reject_busy(request)
                        continue
                    with self._admitted_requests_lock:
                        self._admitted_requests.add(id(request))
                    try:
                        super().process_request(request, client_address)
                    except Exception:
                        with self._admitted_requests_lock:
                            self._admitted_requests.discard(id(request))
                        self._concurrency_slots.release()
                        LOGGER.exception("failed to dispatch request")
                        self._reject_busy(request)
            finally:
                item_queue.task_done()

    def process_request(self, request: socket.socket, client_address: Any) -> None:
        """Enqueue immediately, using only a nonblocking request-line peek."""
        if self._closing.is_set():
            self._reject_busy(request)
            return
        # Complete request lines can be routed to a reserved health queue without
        # waiting for or consuming client bytes. Partial requests stay on the
        # general queue and are bounded by the classifier probe timeout.
        try:
            peeked = request.recv(4096, socket.MSG_PEEK | socket.MSG_DONTWAIT)
            request_line = peeked.split(b"\r\n", 1)[0] if b"\r\n" in peeked else b""
            parts = request_line.split(b" ", 2)
            is_health = len(parts) == 3 and parts[0] == b"GET" and parts[1] == b"/healthz"
        except (OSError, ValueError):
            is_health = False
        if is_health:
            try:
                self._health_classification_queue.put_nowait((request, client_address))
            except queue.Full:
                self._reject_busy(request)
            return
        try:
            self._classification_queue.put_nowait((request, client_address))
        except queue.Full:
            self._reject_busy(request)

    def process_request_thread(self, request: socket.socket, client_address: Any) -> None:
        with self._admitted_requests_lock:
            admitted = id(request) in self._admitted_requests
            health = id(request) in self._health_request_ids
        try:
            super().process_request_thread(request, client_address)
        finally:
            if admitted:
                with self._admitted_requests_lock:
                    self._admitted_requests.discard(id(request))
                self._concurrency_slots.release()
            if health:
                with self._admitted_requests_lock:
                    self._health_request_ids.discard(id(request))
                self._health_slots.release()

    def get_request(self) -> tuple[socket.socket, Any]:
        request, client_address = super().get_request()
        request.settimeout(self.request_timeout)
        return request, client_address

    def server_close(self) -> None:
        self._closing.set()
        # Reject all queued sockets before adding sentinels. Putting sentinels
        # first can fill the bounded queue and leave workers alive indefinitely.
        for pending_queue in (self._health_classification_queue, self._classification_queue):
            while True:
                try:
                    item = pending_queue.get_nowait()
                except queue.Empty:
                    break
                if item is not None:
                    self._reject_busy(item[0])
                pending_queue.task_done()
        for _ in self._classifier_threads:
            self._classification_queue.put(None)
        join_deadline = time.monotonic() + self.health_probe_timeout + self.concurrency_acquire_timeout + 0.1
        for worker in self._classifier_threads:
            worker.join(timeout=max(0.0, join_deadline - time.monotonic()))
        super().server_close()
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
