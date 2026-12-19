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

from coding_agent import (
    MAX_CODING_BODY_BYTES,
    CodingModelError,
    InvalidCodingRequest,
    run_coding_turn,
)
from model_adapter import (
    DEFAULT_TIMEOUT_SECONDS,
    build_adapter_from_env,
    build_fallback_adapter_from_env,
)
from review_pipeline import (
    MAX_TIMEOUT_SECONDS,
    PIPELINE_HEADROOM_SECONDS,
    PipelineConfig,
    ReviewPipeline,
)

MAX_BODY_BYTES = 4_194_304
# Per-file and aggregate excerpt limits for contents. The aggregate
# limit mirrors the model adapter guard so an over-limit batch is
# rejected at acceptance (HTTP 400) instead of silently falling back.
# Sized for the Ember 500k-token context: 400,000 characters of code is
# roughly 100-130k tokens, plus system prompt and the 130k max_tokens
# output budget stays well inside 500k. Mirrored in the Go platform
# (maxReviewContents / maxReviewContentChars / maxReviewTotalContentChars
# in services/platform-go/main.go) and model_adapter.py (MAX_FILES /
# MAX_FILE_CHARS / MAX_TOTAL_CHARS); the chunked admission caps stay
# 2,000,000 / 20 chunks.
MAX_CONTENT_FILES = 50
MAX_CONTENT_CHARS_PER_FILE = 200_000
MAX_CONTENT_CHARS_TOTAL = 400_000
MAX_CONTEXT_FILES = 20
MAX_CONTEXT_CHARS_PER_FILE = 100_000
MAX_CONTEXT_CHARS_TOTAL = 200_000
MAX_DIFF_CONTEXT_CHARS = 65_536
MAX_BUG_BANK_HINTS = 5
MAX_BUG_BANK_HINT_CHARS_TOTAL = 4_500
BUG_BANK_HINT_FIELD_LIMITS = {
    "class": 120,
    "trigger": 240,
    "guard_missing": 240,
    "example": 240,
    "trap": 240,
}
# Curation fields (wave-3+): present together or not at all (legacy hints).
BUG_BANK_HINT_CURATION_LIMITS = {
    "category": 32,
    "root_cause": 240,
    "fix_example": 240,
}
BUG_BANK_HINT_CATEGORIES = frozenset(
    {
        "concurrency",
        "error-handling",
        "security",
        "resource-lifecycle",
        "api-contract",
        "ui-state",
        "data-integrity",
    }
)
BUG_BANK_HINT_FIELDS = frozenset(BUG_BANK_HINT_FIELD_LIMITS)
VALID_MODES = frozenset({"review", "security", "qa"})
REQUIRED_JOB_FIELDS = frozenset({"job_id", "repository", "commit_sha", "mode"})
LOGGER = logging.getLogger("veriforge.ai")

_LOG_CONTROL_ESCAPES = {
    "\r": "\\r",
    "\n": "\\n",
    "\t": "\\t",
}


def _escape_log_controls(text: str) -> str:
    """Neutralize C0/C1 terminal control characters in HTTP request logs."""
    out: list[str] = []
    for ch in text:
        code = ord(ch)
        if ch in _LOG_CONTROL_ESCAPES:
            out.append(_LOG_CONTROL_ESCAPES[ch])
        elif code < 0x20 or 0x7F <= code <= 0x9F:
            out.append(f"\\x{code:02x}")
        else:
            out.append(ch)
    return "".join(out)
_REQUEST_TOO_LARGE = object()
def _build_pipeline() -> ReviewPipeline:
    """Use the Ember model adapter when configured; otherwise keep the
    previous deterministic behaviour (no findings)."""
    adapter = build_adapter_from_env()
    if adapter is None:
        return ReviewPipeline()
    # The fallback model adapter is config-driven and inert unless both its
    # name and key are set; build_fallback_adapter_from_env contains any
    # invalid fallback configuration to None.
    model_fallback = build_fallback_adapter_from_env()
    # The pipeline budget must stay above every provider socket timeout, or
    # the guard refuses the attempt; cover the larger of primary and
    # fallback so a configured fallback does not get rejected at the guard.
    # A non-finite provider setting cannot become the review wait: the queue
    # cannot represent it, so fall back to the adapter default.
    request_timeout = adapter.request_timeout_seconds
    if model_fallback is not None:
        request_timeout = max(request_timeout, model_fallback.request_timeout_seconds)
    if not math.isfinite(request_timeout):
        request_timeout = DEFAULT_TIMEOUT_SECONDS
    timeout_seconds = min(MAX_TIMEOUT_SECONDS, max(150.0, request_timeout + PIPELINE_HEADROOM_SECONDS))
    return ReviewPipeline(
        adapter=adapter,
        model_fallback=model_fallback,
        config=PipelineConfig(timeout_seconds=timeout_seconds, max_retries=1),
    )


PIPELINE = _build_pipeline()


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
    if set(value) - (
        REQUIRED_JOB_FIELDS | {"pull_request", "files", "contents", "context_files", "diff_context", "bug_bank_hints"}
    ):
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
    if "contents" in value:
        contents = value["contents"]
        if not isinstance(contents, list) or len(contents) > MAX_CONTENT_FILES:
            raise InvalidReviewJob("invalid contents")
        validated_contents = []
        seen_paths: set[str] = set()
        total_content_chars = 0
        for item in contents:
            if not isinstance(item, dict) or set(item) != {"path", "content"}:
                raise InvalidReviewJob("invalid contents")
            path, content = item["path"], item["content"]
            if not isinstance(path, str) or not path or len(path) > 512:
                raise InvalidReviewJob("invalid contents")
            if not isinstance(content, str) or len(content) > MAX_CONTENT_CHARS_PER_FILE:
                raise InvalidReviewJob("invalid contents")
            total_content_chars += len(content)
            if path in seen_paths:
                raise InvalidReviewJob("duplicate contents path")
            seen_paths.add(path)
            validated_contents.append({"path": path, "content": content})
        if total_content_chars > MAX_CONTENT_CHARS_TOTAL:
            raise InvalidReviewJob("contents exceed aggregate character limit")
        job["contents"] = validated_contents
    if "context_files" in value:
        context_files = value["context_files"]
        if not isinstance(context_files, list) or len(context_files) > MAX_CONTEXT_FILES:
            raise InvalidReviewJob("invalid context_files")
        validated_context = []
        seen_context_paths: set[str] = set()
        total_context_chars = 0
        for item in context_files:
            if not isinstance(item, dict) or set(item) != {"path", "content"}:
                raise InvalidReviewJob("invalid context_files")
            path, content = item["path"], item["content"]
            if (
                not isinstance(path, str)
                or not path
                or len(path) > 512
                or any(ord(ch) < 32 or 0x7F <= ord(ch) <= 0x9F or ch in "\u2028\u2029" for ch in path)
            ):
                raise InvalidReviewJob("invalid context_files")
            if not isinstance(content, str) or len(content) > MAX_CONTEXT_CHARS_PER_FILE:
                raise InvalidReviewJob("invalid context_files")
            total_context_chars += len(content)
            if path in seen_context_paths:
                raise InvalidReviewJob("duplicate context_files path")
            seen_context_paths.add(path)
            validated_context.append({"path": path, "content": content})
        if total_context_chars > MAX_CONTEXT_CHARS_TOTAL:
            raise InvalidReviewJob("context_files exceed aggregate character limit")
        job["context_files"] = validated_context
    if "diff_context" in value:
        diff_context = value["diff_context"]
        if not isinstance(diff_context, str) or len(diff_context) > MAX_DIFF_CONTEXT_CHARS:
            raise InvalidReviewJob("invalid diff_context")
        job["diff_context"] = diff_context
    if "bug_bank_hints" in value:
        hints = value["bug_bank_hints"]
        if not isinstance(hints, list) or len(hints) > MAX_BUG_BANK_HINTS:
            raise InvalidReviewJob("invalid bug_bank_hints")
        validated_hints: list[dict[str, str]] = []
        total_hint_chars = 0
        for item in hints:
            if not isinstance(item, dict) or not (
                set(item) == BUG_BANK_HINT_FIELDS
                or set(item) == BUG_BANK_HINT_FIELDS | set(BUG_BANK_HINT_CURATION_LIMITS)
            ):
                raise InvalidReviewJob("invalid bug_bank_hints")
            if "category" in item and not (isinstance(item["category"], str) and item["category"] in BUG_BANK_HINT_CATEGORIES):
                raise InvalidReviewJob("invalid bug_bank_hints")
            validated_item: dict[str, str] = {}
            for field, max_len in {**BUG_BANK_HINT_FIELD_LIMITS, **BUG_BANK_HINT_CURATION_LIMITS}.items():
                if field not in item:
                    continue
                field_value = item[field]
                if not isinstance(field_value, str) or not field_value.strip() or len(field_value) > max_len:
                    raise InvalidReviewJob("invalid bug_bank_hints")
                total_hint_chars += len(field_value)
                validated_item[field] = field_value
            validated_hints.append(validated_item)
        if total_hint_chars > MAX_BUG_BANK_HINT_CHARS_TOTAL:
            raise InvalidReviewJob("invalid bug_bank_hints")
        job["bug_bank_hints"] = validated_hints
    return job


def result_for(job: dict[str, Any]) -> dict[str, Any]:
    return PIPELINE.run(job)


def _coding_adapters() -> tuple[Any | None, Any | None]:
    if not PIPELINE._model_configured:
        return None, None
    return PIPELINE.adapter, PIPELINE.model_fallback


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

    def _read_json_body(self, max_bytes: int) -> Any:
        """Read and decode a Content-Length bounded UTF-8 JSON body.

        Returns _REQUEST_TOO_LARGE after writing a 413 response when the body
        exceeds max_bytes, keeping it distinct from a valid JSON null (None)
        payload. Raises ValueError/UnicodeDecodeError/JSONDecodeError on
        malformed input.
        """
        length_headers = self.headers.get_all("Content-Length", [])
        if len(length_headers) != 1:
            raise ValueError("missing content length")
        length_header = length_headers[0]
        if not length_header or any(char < "0" or char > "9" for char in length_header):
            raise ValueError("invalid content length")
        length = int(length_header)
        if length > max_bytes:
            self.send_json(HTTPStatus.REQUEST_ENTITY_TOO_LARGE, {"error": "request too large"})
            return _REQUEST_TOO_LARGE
        raw_body = self.rfile.read(length)
        if len(raw_body) != length:
            raise ValueError("incomplete request body")
        return json.loads(raw_body.decode("utf-8"))

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            self.send_json(HTTPStatus.OK, {"service": "ai-python", "status": "ok"})
            return
        self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})

    def do_POST(self) -> None:  # noqa: N802
        if self.path == "/v1/code":
            self._handle_code()
            return
        if self.path != "/v1/analyze":
            self.send_json(HTTPStatus.NOT_FOUND, {"error": "not found"})
            return
        try:
            decoded = self._read_json_body(MAX_BODY_BYTES)
            if decoded is _REQUEST_TOO_LARGE:
                return
            job = validate_review_job(decoded)
        except (UnicodeDecodeError, json.JSONDecodeError, InvalidReviewJob, ValueError):
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid review job"})
            return
        self.send_json(HTTPStatus.OK, result_for(job))

    def _handle_code(self) -> None:
        try:
            decoded = self._read_json_body(MAX_CODING_BODY_BYTES)
            if decoded is _REQUEST_TOO_LARGE:
                return
            adapter, fallback = _coding_adapters()
            result = run_coding_turn(decoded, adapter, fallback_adapter=fallback)
        except InvalidCodingRequest as exc:
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid_coding_request", "message": str(exc)})
            return
        except (UnicodeDecodeError, json.JSONDecodeError, RecursionError, ValueError):
            self.send_json(HTTPStatus.BAD_REQUEST, {"error": "invalid_coding_request", "message": "invalid coding request"})
            return
        except CodingModelError as exc:
            self.send_json(exc.status, {"error": exc.code, "message": exc.message})
            return
        self.send_json(HTTPStatus.OK, result)

    def log_message(self, format: str, *args: object) -> None:
        raw_message = format % args if args else format
        LOGGER.info("%s - %s", _escape_log_controls(self.address_string()), _escape_log_controls(raw_message))


class _PreloadedReader:
    """File-like reader that replays bytes consumed during classification."""

    def __init__(self, preloaded: bytes, reader: Any) -> None:
        self._preloaded = bytearray(preloaded)
        self._reader = reader

    def readline(self, limit: int = -1) -> bytes:
        if not self._preloaded:
            return self._reader.readline(limit)
        bounded = limit if limit >= 0 else None
        search_end = len(self._preloaded) if bounded is None else min(len(self._preloaded), bounded)
        newline = self._preloaded.find(b"\n", 0, search_end)
        if newline != -1:
            end = newline + 1
            prefix = bytes(self._preloaded[:end])
            del self._preloaded[:end]
            return prefix
        if bounded is not None and len(self._preloaded) >= bounded:
            prefix = bytes(self._preloaded[:bounded])
            del self._preloaded[:bounded]
            return prefix
        prefix = bytes(self._preloaded)
        self._preloaded.clear()
        if bounded is None:
            return prefix + self._reader.readline()
        remaining = bounded - len(prefix)
        if remaining <= 0:
            return prefix
        return prefix + self._reader.readline(remaining)

    def read(self, size: int = -1) -> bytes:
        if size == 0:
            return b""
        if size is None or size < 0:
            prefix = bytes(self._preloaded)
            self._preloaded.clear()
            return prefix + self._reader.read()
        take = min(len(self._preloaded), size)
        prefix = bytes(self._preloaded[:take])
        del self._preloaded[:take]
        if take == size:
            return prefix
        return prefix + self._reader.read(size - take)

    def close(self) -> None:
        self._reader.close()


class _PreloadedSocket:
    """Socket proxy that returns classification bytes to the HTTP handler."""

    def __init__(self, wrapped: socket.socket, preloaded: bytes) -> None:
        self._wrapped = wrapped
        self._preloaded = preloaded

    def makefile(self, mode: str, buffering: int | None = None) -> Any:
        reader = self._wrapped.makefile(mode, buffering)
        if "r" in mode and self._preloaded:
            preloaded = self._preloaded
            self._preloaded = b""
            return _PreloadedReader(preloaded, reader)
        return reader

    def __getattr__(self, name: str) -> Any:
        return getattr(self._wrapped, name)


class RequestTimeoutHTTPServer(ThreadingHTTPServer):
    block_on_close = False
    request_timeout = 10.0
    concurrency_acquire_timeout = 0.1
    max_workers = 32
    classifier_workers = 4
    classifier_queue_size = 32
    general_dispatcher_workers = 4
    general_queue_size = 128
    health_dispatcher_workers = 2
    health_workers = 8
    health_classification_queue_size = 16
    health_probe_timeout = 0.1
    partial_request_timeout = 1.0
    max_request_head_probe_bytes = 8192

    def __init__(self, *args: Any, **kwargs: Any) -> None:
        self._concurrency_slots = threading.BoundedSemaphore(self.max_workers)
        self._health_slots = threading.BoundedSemaphore(self.health_workers)
        self._admitted_requests: set[int] = set()
        self._health_request_ids: set[int] = set()
        self._admitted_requests_lock = threading.Lock()
        self._classification_queue: queue.Queue[tuple[Any, Any] | None] = queue.Queue(
            maxsize=self.classifier_queue_size
        )
        self._general_queue: queue.Queue[tuple[Any, Any] | None] = queue.Queue(
            maxsize=self.general_queue_size
        )
        self._health_classification_queue: queue.Queue[tuple[Any, Any] | None] = queue.Queue(
            maxsize=self.health_classification_queue_size
        )
        self._closing = threading.Event()
        self._queue_lock = threading.Lock()
        super().__init__(*args, **kwargs)
        self.daemon_threads = True
        self._classifier_threads = [
            threading.Thread(target=self._classify_requests, name="ai-http-classifier", daemon=True)
            for _ in range(self.classifier_workers)
        ]
        self._general_dispatcher_threads = [
            threading.Thread(target=self._dispatch_general_requests, name="ai-http-general-dispatcher", daemon=True)
            for _ in range(self.general_dispatcher_workers)
        ]
        self._health_dispatcher_threads = [
            threading.Thread(target=self._dispatch_health_requests, name="ai-http-health-dispatcher", daemon=True)
            for _ in range(self.health_dispatcher_workers)
        ]
        for worker in (
            *self._classifier_threads,
            *self._general_dispatcher_threads,
            *self._health_dispatcher_threads,
        ):
            worker.start()

    @staticmethod
    def _request_line_is_health(data: bytes) -> bool | None:
        health_prefix = b"GET /healthz"
        if b"\r\n" not in data:
            if data.startswith(health_prefix + b" "):
                return True
            if health_prefix.startswith(data) or data in (health_prefix, health_prefix + b"\r"):
                return None
            return False
        parts = data.split(b"\r\n", 1)[0].split(b" ", 2)
        return len(parts) in (2, 3) and parts[0] == b"GET" and parts[1] == b"/healthz"

    @staticmethod
    def _request_head_complete(data: bytes) -> bool:
        return b"\r\n\r\n" in data

    def _read_request_head(self, request: socket.socket, timeout: float) -> bytes:
        """Consume a bounded request-head probe without a ready-state spin."""
        preloaded = bytearray()
        deadline = time.monotonic() + timeout
        while len(preloaded) < self.max_request_head_probe_bytes:
            if self._closing.is_set():
                break
            current = bytes(preloaded)
            health = self._request_line_is_health(current)
            if health is False or (health is True and self._request_head_complete(current)):
                break
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            try:
                ready, _, _ = select.select((request,), (), (), min(remaining, 0.05))
            except (OSError, ValueError):
                break
            if not ready:
                continue
            try:
                chunk = request.recv(min(4096, self.max_request_head_probe_bytes - len(preloaded)))
            except (BlockingIOError, InterruptedError):
                break
            except (OSError, ValueError):
                break
            if not chunk:
                break
            preloaded.extend(chunk)
        return bytes(preloaded)

    @staticmethod
    def _busy_response() -> bytes:
        return (
            b"HTTP/1.0 503 Service Unavailable\r\n"
            b"Content-Type: application/json\r\n"
            b"Content-Length: 23\r\n"
            b"Connection: close\r\n\r\n"
            b'{"error":"server busy"}'
        )

    def _reject_busy(self, request: Any) -> None:
        try:
            request.sendall(self._busy_response())
            request.shutdown(socket.SHUT_WR)
        except (BrokenPipeError, ConnectionResetError, OSError):
            LOGGER.debug("client disconnected before busy response was written")
        finally:
            request.close()

    def _dispatch_health(self, request: Any, client_address: Any) -> None:
        if self._closing.is_set():
            self._reject_busy(request)
            return
        if not self._health_slots.acquire(blocking=False):
            self._reject_busy(request)
            return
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

    def _dispatch_general(self, request: Any, client_address: Any) -> None:
        if self._closing.is_set():
            self._reject_busy(request)
            return
        if not self._concurrency_slots.acquire(timeout=self.concurrency_acquire_timeout):
            self._reject_busy(request)
            return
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

    def _dispatch_health_requests(self) -> None:
        while True:
            item = self._health_classification_queue.get()
            try:
                if item is None:
                    return
                self._dispatch_health(*item)
            finally:
                self._health_classification_queue.task_done()

    def _dispatch_general_requests(self) -> None:
        while True:
            item = self._general_queue.get()
            try:
                if item is None:
                    return
                self._dispatch_general(*item)
            finally:
                self._general_queue.task_done()

    def _enqueue_or_busy(
        self,
        pending_queue: queue.Queue[tuple[Any, Any] | None],
        request: Any,
        client_address: Any,
    ) -> None:
        with self._queue_lock:
            queued = not self._closing.is_set()
            if queued:
                try:
                    pending_queue.put_nowait((request, client_address))
                except queue.Full:
                    queued = False
        if not queued:
            self._reject_busy(request)

    def _classify_requests(self) -> None:
        while True:
            item = self._classification_queue.get()
            try:
                if item is None:
                    return
                request, client_address = item
                preloaded = self._read_request_head(request, self.partial_request_timeout)
                if preloaded:
                    request = _PreloadedSocket(request, preloaded)
                health = self._request_line_is_health(preloaded)
                if health is True and self._request_head_complete(preloaded):
                    self._enqueue_or_busy(self._health_classification_queue, request, client_address)
                elif health is False:
                    self._enqueue_or_busy(self._general_queue, request, client_address)
                else:
                    self._reject_busy(request)
            finally:
                self._classification_queue.task_done()

    def process_request(self, request: socket.socket, client_address: Any) -> None:
        """Enqueue immediately, using only a nonblocking request-line peek."""
        if self._closing.is_set():
            self._reject_busy(request)
            return
        try:
            request.setblocking(False)
        except OSError:
            self._reject_busy(request)
            return
        try:
            peeked = request.recv(4096, socket.MSG_PEEK | socket.MSG_DONTWAIT)
        except BlockingIOError:
            peeked = b""
        except OSError:
            self._reject_busy(request)
            return
        finally:
            try:
                request.settimeout(self.request_timeout)
            except OSError:
                pass
        health = self._request_line_is_health(peeked)
        if health is True and self._request_head_complete(peeked):
            self._enqueue_or_busy(self._health_classification_queue, request, client_address)
        elif health is False:
            self._enqueue_or_busy(self._general_queue, request, client_address)
        else:
            self._enqueue_or_busy(self._classification_queue, request, client_address)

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
        with self._queue_lock:
            self._closing.set()

        def drain(pending_queue: queue.Queue[tuple[Any, Any] | None]) -> None:
            while True:
                try:
                    item = pending_queue.get_nowait()
                except queue.Empty:
                    break
                if item is not None:
                    self._reject_busy(item[0])
                pending_queue.task_done()

        queues = (
            self._classification_queue,
            self._general_queue,
            self._health_classification_queue,
        )
        # Reject queued sockets before adding sentinels so workers do not consume
        # their own termination signals while shutdown is draining the backlog.
        for pending_queue in queues:
            drain(pending_queue)
        worker_groups = (
            (self._classification_queue, self._classifier_threads),
            (self._general_queue, self._general_dispatcher_threads),
            (self._health_classification_queue, self._health_dispatcher_threads),
        )
        sentinel_deadline = time.monotonic() + 1.0
        for pending_queue, workers in worker_groups:
            for _ in workers:
                while True:
                    try:
                        pending_queue.put_nowait(None)
                        break
                    except queue.Full:
                        drain(pending_queue)
                        if time.monotonic() >= sentinel_deadline:
                            break
                        time.sleep(0.001)
        join_deadline = time.monotonic() + self.health_probe_timeout + self.concurrency_acquire_timeout + 0.5
        for _pending_queue, workers in worker_groups:
            for worker in workers:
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
