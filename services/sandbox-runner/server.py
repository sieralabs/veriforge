"""Unix-socket E2B sandbox broker for Veriforge coding turns.

Re-validates incoming Python/Node run requests and brokers execution to a
fresh, per-run E2B cloud sandbox with outbound internet access disabled.
No user code is ever executed locally or written to the local filesystem.
"""

from __future__ import annotations

import codecs
import inspect
import json
import logging
import os
import re
import shlex
import signal
import socket
import socketserver
import stat
import threading
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler
from typing import Any, Callable

LOGGER = logging.getLogger("veriforge.sandbox")

DEFAULT_SOCKET_PATH = "/run/veriforge-sandbox/runner.sock"
PROJECT_DIR = "/home/user/project"
E2B_METADATA = {"app": "veriforge-coding"}

MAX_BODY_BYTES = 2 * 1024 * 1024  # 2 MiB
MAX_FILES = 50
MAX_FILE_CHARS = 100_000
MAX_TOTAL_CHARS = 400_000
MAX_PATH_CHARS = 512

DEFAULT_TIMEOUT_SECONDS = 10
DEFAULT_LIFECYCLE_SECONDS = 90
MIN_LIFECYCLE_SECONDS = 30
MAX_LIFECYCLE_SECONDS = 300
MAX_OUTPUT_BYTES = 64 * 1024  # 64 KiB per stream
MAX_STREAMED_BYTES = 1024 * 1024  # 1 MiB combined streamed output ceiling before abort+kill
MAX_CONCURRENT_RUNS = 2
REQUEST_SOCKET_TIMEOUT = 60.0

VALID_LANGUAGES = frozenset({"python", "node"})
PATH_ALLOWED_RE = re.compile(r"^[A-Za-z0-9._/-]+$")

SANDBOX_CMD_ENVS = {
    "PYTHONDONTWRITEBYTECODE": "1",
    "PYTHONNOUSERSITE": "1",
    "NODE_NO_WARNINGS": "1",
}

SandboxFactory = Callable[..., Any]


class SandboxValidationError(ValueError):
    """Raised when a sandbox run request violates path, size, or schema rules."""


class SandboxUnavailableError(RuntimeError):
    """Raised when E2B execution is not configured."""


class SandboxBrokerError(RuntimeError):
    """Raised when E2B sandbox creation, upload, or command transport fails."""


class _OutputStreamLimitExceeded(Exception):
    """Internal sentinel raised when streamed output exceeds the hard broker ceiling."""


class _CappedStreamBuffer:
    """UTF-8-safe bounded accumulator for one streamed command output channel."""

    def __init__(self, max_bytes: int) -> None:
        self._max_bytes = max(1, int(max_bytes))
        self._buf = bytearray()
        self._decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
        self._finalized = False
        self._lock = threading.Lock()
        self.truncated = False
        self.received_any = False

    def _append_encoded_locked(self, encoded: bytes) -> None:
        if not encoded or self.truncated:
            return
        remaining = self._max_bytes - len(self._buf)
        if len(encoded) <= remaining:
            self._buf.extend(encoded)
            return
        self.truncated = True
        if remaining > 0:
            prefix_text, _ = _truncate_utf8(encoded, remaining)
            if prefix_text:
                self._buf.extend(prefix_text.encode("utf-8"))

    def _finalize_locked(self) -> None:
        if self._finalized:
            return
        self._finalized = True
        if not self.truncated:
            tail = self._decoder.decode(b"", final=True)
            if tail:
                self._append_encoded_locked(tail.encode("utf-8", errors="replace"))
        self._decoder.reset()

    def append(self, chunk: Any) -> int:
        """Append chunk up to max_bytes without splitting UTF-8 code points.

        Bytes chunks are decoded through a per-stream incremental UTF-8 decoder so
        multi-byte code points split across chunk boundaries are preserved.
        Once truncated, all further chunks on this stream are discarded while
        still returning their byte length for hard-ceiling accounting.
        """
        if chunk is None:
            return 0
        if isinstance(chunk, (bytes, bytearray, memoryview)):
            raw = chunk if isinstance(chunk, bytes) else bytes(chunk)
            raw_len = len(raw)
            if raw_len == 0:
                return 0
            with self._lock:
                self._finalized = False
                self.received_any = True
                if self.truncated:
                    return raw_len
                decoded = self._decoder.decode(raw, final=False)
                if decoded:
                    self._append_encoded_locked(decoded.encode("utf-8", errors="replace"))
                return raw_len

        text = chunk if isinstance(chunk, str) else str(chunk)
        encoded = text.encode("utf-8", errors="replace")
        chunk_len = len(encoded)
        if chunk_len == 0:
            return 0

        with self._lock:
            self._finalized = False
            self.received_any = True
            if self.truncated:
                return chunk_len
            pending = self._decoder.decode(b"", final=True)
            self._decoder.reset()
            if pending:
                self._append_encoded_locked(pending.encode("utf-8", errors="replace"))
            self._append_encoded_locked(encoded)
            return chunk_len

    def text(self) -> str:
        with self._lock:
            self._finalize_locked()
            return bytes(self._buf).decode("utf-8", errors="replace")

    def snapshot(self) -> tuple[bool, str, bool]:
        with self._lock:
            self._finalize_locked()
            return self.received_any, bytes(self._buf).decode("utf-8", errors="replace"), self.truncated


def is_secret_like_path(path: str) -> bool:
    """Return True when the basename matches Veriforge's secret-file policy."""
    base = path.rsplit("/", 1)[-1].lower()
    if base == ".env":
        return True
    if base.startswith(".env.") and base != ".env.example":
        return True
    if base.endswith((".pem", ".key", ".p12")):
        return True
    if base.startswith(("id_rsa", "id_ed25519", "credentials")):
        return True
    if "secret" in base:
        return True
    return False


def validate_path(raw: Any, field: str = "path") -> str:
    """Validate a relative workspace path and reject secret-looking filenames."""
    if not isinstance(raw, str) or not raw:
        raise SandboxValidationError(f"{field} must be a non-empty string")
    if len(raw) > MAX_PATH_CHARS:
        raise SandboxValidationError(f"{field} exceeds maximum length of {MAX_PATH_CHARS} characters")
    if "\\" in raw:
        raise SandboxValidationError(f"{field} must use forward slashes")
    if raw.startswith("/"):
        raise SandboxValidationError(f"{field} must be relative, not absolute")
    if raw.endswith("/"):
        raise SandboxValidationError(f"{field} must not end with a slash")
    if raw.startswith("./"):
        raise SandboxValidationError(f"{field} must not start with './'")
    if any(ord(ch) < 0x20 or ord(ch) == 0x7F for ch in raw):
        raise SandboxValidationError(f"{field} must not contain control characters")
    if not PATH_ALLOWED_RE.match(raw):
        raise SandboxValidationError(f"{field} contains disallowed characters")
    for segment in raw.split("/"):
        if segment in ("", ".", ".."):
            raise SandboxValidationError(f"{field} must not contain empty, '.', or '..' segments")
    if is_secret_like_path(raw):
        raise SandboxValidationError(
            f"{field} rejected by secret-filename policy (.env/.pem/.key/.p12/id_rsa/id_ed25519/credentials/*secret*)"
        )
    return raw


def validate_entrypoint_extension(language: str, entrypoint: str) -> None:
    if language == "python":
        if not entrypoint.endswith(".py"):
            raise SandboxValidationError("python entrypoint must end with .py")
    elif language == "node":
        if not entrypoint.endswith((".js", ".mjs")):
            raise SandboxValidationError("node entrypoint must end with .js or .mjs")
    else:
        raise SandboxValidationError("language must be python or node")


def validate_run_request(value: Any) -> dict[str, Any]:
    """Strictly validate a POST /v1/run payload."""
    if not isinstance(value, dict):
        raise SandboxValidationError("request body must be a JSON object")
    allowed = {"language", "entrypoint", "files"}
    extra = set(value) - allowed
    if extra:
        raise SandboxValidationError("request contains unsupported fields")
    if not allowed.issubset(value):
        raise SandboxValidationError("request must include language, entrypoint, and files")

    language = value["language"]
    if not isinstance(language, str) or language not in VALID_LANGUAGES:
        raise SandboxValidationError("language must be 'python' or 'node'")

    entrypoint = validate_path(value["entrypoint"], "entrypoint")
    validate_entrypoint_extension(language, entrypoint)

    raw_files = value["files"]
    if not isinstance(raw_files, list) or len(raw_files) == 0:
        raise SandboxValidationError("files must be a non-empty array")
    if len(raw_files) > MAX_FILES:
        raise SandboxValidationError(f"files must contain at most {MAX_FILES} items")

    files: list[dict[str, str]] = []
    seen_paths: set[str] = set()
    total_chars = 0
    for item in raw_files:
        if not isinstance(item, dict) or set(item) != {"path", "content"}:
            raise SandboxValidationError("each file must be an object with exact keys path and content")
        path = validate_path(item["path"], "file path")
        if path in seen_paths:
            raise SandboxValidationError("duplicate file path")
        seen_paths.add(path)

        content = item["content"]
        if not isinstance(content, str):
            raise SandboxValidationError("file content must be a string")
        if "\x00" in content:
            raise SandboxValidationError("file content must not contain NUL bytes")
        if len(content) > MAX_FILE_CHARS:
            raise SandboxValidationError(f"file content exceeds maximum of {MAX_FILE_CHARS} characters")
        total_chars += len(content)
        if total_chars > MAX_TOTAL_CHARS:
            raise SandboxValidationError(f"total file content exceeds maximum of {MAX_TOTAL_CHARS} characters")
        files.append({"path": path, "content": content})

    # Reject file/directory prefix collisions (e.g. "a" and "a/b.py").
    parent_dirs: set[str] = set()
    for p in seen_paths:
        parts = p.split("/")
        for i in range(1, len(parts)):
            parent_dirs.add("/".join(parts[:i]))
    if seen_paths & parent_dirs:
        raise SandboxValidationError("file path collides with a directory path")

    if entrypoint not in seen_paths:
        raise SandboxValidationError("entrypoint must be present in files")

    return {"language": language, "entrypoint": entrypoint, "files": files}


def parse_lifecycle_seconds(raw: str | None) -> int:
    """Parse VERIFORGE_E2B_LIFECYCLE_SECONDS with default 90 and clamp 30..300."""
    if raw is None:
        return DEFAULT_LIFECYCLE_SECONDS
    text = raw.strip()
    if not text:
        return DEFAULT_LIFECYCLE_SECONDS
    try:
        parsed = int(text)
    except ValueError:
        return DEFAULT_LIFECYCLE_SECONDS
    return max(MIN_LIFECYCLE_SECONDS, min(MAX_LIFECYCLE_SECONDS, parsed))


def _truncate_utf8(value: Any, max_bytes: int) -> tuple[str, bool]:
    """Truncate text to at most max_bytes UTF-8 bytes without splitting code points."""
    if value is None:
        return "", False
    if isinstance(value, bytes):
        encoded = value
    elif isinstance(value, str):
        encoded = value.encode("utf-8")
    else:
        encoded = str(value).encode("utf-8")

    if len(encoded) <= max_bytes:
        return encoded.decode("utf-8", errors="replace"), False

    cut = max_bytes
    while cut > 0 and (encoded[cut] & 0xC0) == 0x80:
        cut -= 1

    truncated_bytes = encoded[:cut]
    while truncated_bytes:
        try:
            return truncated_bytes.decode("utf-8"), True
        except UnicodeDecodeError as exc:
            if exc.start < len(truncated_bytes):
                return encoded[:cut].decode("utf-8", errors="replace"), True
            truncated_bytes = truncated_bytes[: exc.start]
    return "", True


def _build_run_command(language: str, entrypoint: str) -> str:
    """Build the single fixed command string for Python or Node execution."""
    quoted_target = shlex.quote("./" + entrypoint)
    if language == "python":
        return f"python3 {quoted_target}"
    return f"node {quoted_target}"


def _default_sandbox_factory(
    api_key: str,
    template: str | None,
    lifecycle_seconds: int,
    *,
    allow_internet_access: bool = False,
    metadata: dict[str, str] | None = None,
) -> Any:
    """Lazy-import E2B SDK and create a fresh per-run cloud sandbox."""
    from e2b import Sandbox

    kwargs: dict[str, Any] = {
        "timeout": lifecycle_seconds,
        "allow_internet_access": allow_internet_access,
        "metadata": dict(metadata) if metadata is not None else dict(E2B_METADATA),
        "api_key": api_key,
    }
    if template:
        kwargs["template"] = template
    return Sandbox.create(**kwargs)


def _load_e2b_exception_types() -> tuple[tuple[type[BaseException], ...], tuple[type[BaseException], ...]]:
    """Return real E2B (CommandExitException, TimeoutException) classes if SDK is installed."""
    try:
        from e2b import CommandExitException, TimeoutException

        return (CommandExitException,), (TimeoutException,)
    except ImportError:
        return (), ()


def _is_command_exit_exception(exc: BaseException, e2b_types: tuple[type[BaseException], ...]) -> bool:
    if e2b_types and isinstance(exc, e2b_types):
        return True
    return type(exc).__name__ == "CommandExitException" and hasattr(exc, "exit_code")


def _is_timeout_exception(exc: BaseException, e2b_types: tuple[type[BaseException], ...]) -> bool:
    if e2b_types and isinstance(exc, e2b_types):
        return True
    return type(exc).__name__ == "TimeoutException"


def _build_run_kwargs(
    run_fn: Any,
    *,
    cwd: str,
    timeout: float,
    envs: dict[str, str],
    on_stdout: Callable[[Any], None],
    on_stderr: Callable[[Any], None],
) -> dict[str, Any]:
    """Build kwargs for sbx.commands.run, enabling streaming callbacks and retain_output=False when supported."""
    kwargs: dict[str, Any] = {
        "cwd": cwd,
        "timeout": timeout,
        "envs": envs,
    }
    try:
        params = inspect.signature(run_fn).parameters
        has_var_kw = any(p.kind == inspect.Parameter.VAR_KEYWORD for p in params.values())
    except (TypeError, ValueError):
        params = {}
        has_var_kw = True

    if has_var_kw or ("on_stdout" in params and "on_stderr" in params):
        kwargs["on_stdout"] = on_stdout
        kwargs["on_stderr"] = on_stderr
        if has_var_kw or "retain_output" in params:
            kwargs["retain_output"] = False
    return kwargs


def execute_sandbox_run(
    validated: dict[str, Any],
    *,
    api_key: str,
    template: str | None = None,
    lifecycle_seconds: int = DEFAULT_LIFECYCLE_SECONDS,
    timeout_seconds: float = DEFAULT_TIMEOUT_SECONDS,
    max_output_bytes: int = MAX_OUTPUT_BYTES,
    max_streamed_bytes: int = MAX_STREAMED_BYTES,
    sandbox_factory: SandboxFactory | None = None,
) -> dict[str, Any]:
    """Execute a validated Python or Node project inside a fresh E2B sandbox."""
    clean_key = api_key.strip() if isinstance(api_key, str) else ""
    if not clean_key:
        raise SandboxUnavailableError("E2B sandbox execution is not configured")

    clean_template = template.strip() if isinstance(template, str) and template.strip() else None
    effective_lifecycle = max(MIN_LIFECYCLE_SECONDS, min(MAX_LIFECYCLE_SECONDS, int(lifecycle_seconds)))
    effective_timeout = min(DEFAULT_TIMEOUT_SECONDS, max(0.05, float(timeout_seconds)))
    effective_cap = max(1, int(max_output_bytes))
    effective_stream_ceiling = max(effective_cap, int(max_streamed_bytes))
    factory = sandbox_factory if sandbox_factory is not None else _default_sandbox_factory

    cmd = _build_run_command(validated["language"], validated["entrypoint"])
    write_entries = [
        {"path": f"{PROJECT_DIR}/{item['path']}", "data": item["content"]}
        for item in validated["files"]
    ]
    cmd_exit_types, timeout_types = _load_e2b_exception_types()

    started = time.monotonic()
    sbx: Any = None
    exit_code: int | None = None
    raw_stdout: Any = None
    raw_stderr: Any = None
    timed_out = False
    stdout_buf = _CappedStreamBuffer(effective_cap)
    stderr_buf = _CappedStreamBuffer(effective_cap)
    stream_lock = threading.Lock()
    total_streamed_bytes = 0
    output_limit_exceeded = False
    sandbox_killed = False

    def _kill_sandbox_once() -> None:
        nonlocal sandbox_killed
        with stream_lock:
            if sbx is None or sandbox_killed:
                return
            sandbox_killed = True
        try:
            sbx.kill()
        except Exception:
            LOGGER.debug("ignoring error while killing E2B sandbox")

    def _handle_stream_chunk(buf: _CappedStreamBuffer, chunk: Any) -> None:
        nonlocal total_streamed_bytes, output_limit_exceeded
        with stream_lock:
            if output_limit_exceeded:
                should_abort = True
                already_exceeded = True
            else:
                should_abort = False
                already_exceeded = False
        if should_abort:
            if already_exceeded:
                _kill_sandbox_once()
            raise _OutputStreamLimitExceeded()

        chunk_bytes = buf.append(chunk)
        with stream_lock:
            total_streamed_bytes += chunk_bytes
            if total_streamed_bytes > effective_stream_ceiling:
                already_exceeded = output_limit_exceeded
                output_limit_exceeded = True
                should_abort = True
            else:
                should_abort = False
        if should_abort:
            if already_exceeded:
                _kill_sandbox_once()
            raise _OutputStreamLimitExceeded()

    def _on_stdout(chunk: Any) -> None:
        _handle_stream_chunk(stdout_buf, chunk)

    def _on_stderr(chunk: Any) -> None:
        _handle_stream_chunk(stderr_buf, chunk)

    try:
        try:
            sbx = factory(
                clean_key,
                clean_template,
                effective_lifecycle,
                allow_internet_access=False,
                metadata=dict(E2B_METADATA),
            )
        except Exception as exc:
            LOGGER.error("E2B sandbox creation failed (%s)", type(exc).__name__)
            raise SandboxBrokerError("E2B sandbox execution failed") from exc

        try:
            if hasattr(sbx.files, "write_files"):
                sbx.files.write_files(write_entries)
            else:
                for entry in write_entries:
                    sbx.files.write(entry["path"], entry["data"])
        except Exception as exc:
            LOGGER.error("E2B sandbox file upload failed (%s)", type(exc).__name__)
            raise SandboxBrokerError("E2B sandbox execution failed") from exc

        run_kwargs = _build_run_kwargs(
            sbx.commands.run,
            cwd=PROJECT_DIR,
            timeout=effective_timeout,
            envs=dict(SANDBOX_CMD_ENVS),
            on_stdout=_on_stdout,
            on_stderr=_on_stderr,
        )
        try:
            cmd_result = sbx.commands.run(cmd, **run_kwargs)
            with stream_lock:
                limit_exceeded = output_limit_exceeded
            if limit_exceeded:
                exit_code = None
                timed_out = False
            else:
                raw_exit = getattr(cmd_result, "exit_code", 0)
                exit_code = int(raw_exit) if raw_exit is not None else 0
                raw_stdout = getattr(cmd_result, "stdout", None)
                raw_stderr = getattr(cmd_result, "stderr", None)
        except _OutputStreamLimitExceeded:
            LOGGER.warning(
                "E2B sandbox command exceeded %d-byte streaming ceiling; aborting and killing sandbox",
                effective_stream_ceiling,
            )
            exit_code = None
            timed_out = False
        except Exception as exc:
            with stream_lock:
                limit_exceeded = output_limit_exceeded
            if limit_exceeded:
                exit_code = None
                timed_out = False
            elif _is_command_exit_exception(exc, cmd_exit_types):
                raw_exit = getattr(exc, "exit_code", 1)
                exit_code = int(raw_exit) if raw_exit is not None else 1
                raw_stdout = getattr(exc, "stdout", None)
                raw_stderr = getattr(exc, "stderr", None)
                timed_out = False
            elif _is_timeout_exception(exc, timeout_types):
                exit_code = None
                timed_out = True
                raw_stdout = getattr(exc, "stdout", None)
                raw_stderr = getattr(exc, "stderr", None)
            else:
                LOGGER.error("E2B sandbox command error (%s)", type(exc).__name__)
                raise SandboxBrokerError("E2B sandbox execution failed") from exc
    finally:
        _kill_sandbox_once()

    duration_ms = int((time.monotonic() - started) * 1000)
    stdout_received, stdout_stream_text, stdout_stream_truncated = stdout_buf.snapshot()
    if stdout_received:
        stdout_text = stdout_stream_text
        stdout_truncated = stdout_stream_truncated
    else:
        stdout_text, stdout_truncated = _truncate_utf8(raw_stdout, effective_cap)

    stderr_received, stderr_stream_text, stderr_stream_truncated = stderr_buf.snapshot()
    if stderr_received:
        stderr_text = stderr_stream_text
        stderr_truncated = stderr_stream_truncated
    else:
        stderr_text, stderr_truncated = _truncate_utf8(raw_stderr, effective_cap)

    with stream_lock:
        limit_exceeded = output_limit_exceeded

    return {
        "exit_code": exit_code,
        "stdout": stdout_text,
        "stderr": stderr_text,
        "duration_ms": duration_ms,
        "timed_out": timed_out,
        "truncated": bool(stdout_truncated or stderr_truncated or limit_exceeded),
    }


class SandboxHandler(BaseHTTPRequestHandler):
    server_version = "VeriforgeSandboxBroker/0.2"

    def address_string(self) -> str:
        # Unix domain sockets do not provide a (host, port) tuple.
        return "unix"

    def send_json(self, status: int | HTTPStatus, payload: dict[str, Any]) -> None:
        body = json.dumps(payload, separators=(",", ":"), ensure_ascii=False).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        try:
            self.wfile.write(body)
        except (BrokenPipeError, ConnectionResetError):
            LOGGER.debug("client disconnected before response was written")

    def send_error_json(self, status: int | HTTPStatus, code: str, message: str) -> None:
        self.send_json(status, {"error": code, "message": message})

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            server: SandboxUnixHTTPServer = self.server  # type: ignore[assignment]
            self.send_json(
                HTTPStatus.OK,
                {
                    "service": "sandbox-runner",
                    "status": "ok",
                    "e2b_configured": bool(server.resolve_api_key()),
                },
            )
            return
        self.send_error_json(HTTPStatus.NOT_FOUND, "not_found", "endpoint not found")

    def do_POST(self) -> None:  # noqa: N802
        if self.path != "/v1/run":
            self.send_error_json(HTTPStatus.NOT_FOUND, "not_found", "endpoint not found")
            return
        try:
            length_headers = self.headers.get_all("Content-Length", [])
            if len(length_headers) != 1:
                raise SandboxValidationError("missing or duplicate Content-Length header")
            length_header = length_headers[0].strip()
            if not length_header or any(ch < "0" or ch > "9" for ch in length_header):
                raise SandboxValidationError("invalid Content-Length header")
            length = int(length_header)
            if length > MAX_BODY_BYTES:
                self.send_error_json(
                    HTTPStatus.REQUEST_ENTITY_TOO_LARGE,
                    "request_too_large",
                    "sandbox request body exceeds the 2 MiB limit",
                )
                return
            raw_body = self.rfile.read(length)
            if len(raw_body) != length:
                raise SandboxValidationError("incomplete request body")
            payload = json.loads(raw_body.decode("utf-8"))
            validated = validate_run_request(payload)
        except SandboxValidationError as exc:
            self.send_error_json(HTTPStatus.BAD_REQUEST, "invalid_sandbox_request", str(exc))
            return
        except (UnicodeDecodeError, json.JSONDecodeError, RecursionError, ValueError):
            self.send_error_json(
                HTTPStatus.BAD_REQUEST,
                "invalid_sandbox_request",
                "request body must be valid UTF-8 JSON",
            )
            return

        server: SandboxUnixHTTPServer = self.server  # type: ignore[assignment]
        api_key = server.resolve_api_key()
        if not api_key:
            self.send_error_json(
                HTTPStatus.SERVICE_UNAVAILABLE,
                "sandbox_unavailable",
                "E2B sandbox execution is not configured",
            )
            return

        if not server.run_slots.acquire(blocking=False):
            self.send_error_json(
                HTTPStatus.SERVICE_UNAVAILABLE,
                "sandbox_busy",
                "E2B sandbox broker is busy; retry shortly",
            )
            return
        try:
            result = execute_sandbox_run(
                validated,
                api_key=api_key,
                template=server.resolve_template(),
                lifecycle_seconds=server.resolve_lifecycle_seconds(),
                timeout_seconds=server.run_timeout_seconds,
                max_output_bytes=server.max_output_bytes,
                max_streamed_bytes=server.max_streamed_bytes,
                sandbox_factory=server.sandbox_factory,
            )
        except SandboxUnavailableError:
            self.send_error_json(
                HTTPStatus.SERVICE_UNAVAILABLE,
                "sandbox_unavailable",
                "E2B sandbox execution is not configured",
            )
            return
        except SandboxValidationError as exc:
            self.send_error_json(HTTPStatus.BAD_REQUEST, "invalid_sandbox_request", str(exc))
            return
        except SandboxBrokerError:
            self.send_error_json(
                HTTPStatus.BAD_GATEWAY,
                "sandbox_error",
                "E2B sandbox execution failed",
            )
            return
        except Exception:
            LOGGER.error("unexpected E2B sandbox broker failure")
            self.send_error_json(
                HTTPStatus.BAD_GATEWAY,
                "sandbox_error",
                "E2B sandbox execution failed",
            )
            return
        finally:
            server.run_slots.release()

        self.send_json(HTTPStatus.OK, result)

    def log_message(self, format: str, *args: object) -> None:
        LOGGER.info("%s - %s", self.address_string(), format % args)


class SandboxUnixHTTPServer(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True
    allow_reuse_address = True

    def __init__(
        self,
        socket_path: str,
        *,
        max_concurrent_runs: int = MAX_CONCURRENT_RUNS,
        run_timeout_seconds: float = DEFAULT_TIMEOUT_SECONDS,
        max_output_bytes: int = MAX_OUTPUT_BYTES,
        max_streamed_bytes: int = MAX_STREAMED_BYTES,
        api_key: str | None = None,
        template: str | None = None,
        lifecycle_seconds: int | None = None,
        sandbox_factory: SandboxFactory | None = None,
    ) -> None:
        self.socket_path = socket_path
        self.run_slots = threading.BoundedSemaphore(max_concurrent_runs)
        self.run_timeout_seconds = run_timeout_seconds
        self.max_output_bytes = max_output_bytes
        self.max_streamed_bytes = max_streamed_bytes
        self.api_key = api_key
        self.template = template
        self.lifecycle_seconds = lifecycle_seconds
        self.sandbox_factory = sandbox_factory

        parent = os.path.dirname(socket_path)
        if parent:
            os.makedirs(parent, exist_ok=True)
        if os.path.lexists(socket_path):
            mode = os.lstat(socket_path).st_mode
            if not stat.S_ISSOCK(mode):
                raise RuntimeError(f"refusing to unlink non-socket path: {socket_path}")
            os.unlink(socket_path)

        super().__init__(socket_path, SandboxHandler)
        os.chmod(socket_path, 0o666)

    def resolve_api_key(self) -> str:
        if self.api_key is not None:
            return self.api_key.strip()
        return os.getenv("E2B_API_KEY", "").strip()

    def resolve_template(self) -> str | None:
        if self.template is not None:
            val = self.template.strip()
            return val or None
        val = os.getenv("VERIFORGE_E2B_TEMPLATE", "").strip()
        return val or None

    def resolve_lifecycle_seconds(self) -> int:
        if self.lifecycle_seconds is not None:
            return max(MIN_LIFECYCLE_SECONDS, min(MAX_LIFECYCLE_SECONDS, int(self.lifecycle_seconds)))
        return parse_lifecycle_seconds(os.getenv("VERIFORGE_E2B_LIFECYCLE_SECONDS"))

    def get_request(self) -> tuple[socket.socket, Any]:
        conn, addr = super().get_request()
        conn.settimeout(REQUEST_SOCKET_TIMEOUT)
        return conn, addr

    def server_close(self) -> None:
        try:
            super().server_close()
        finally:
            try:
                if os.path.lexists(self.socket_path) and stat.S_ISSOCK(os.lstat(self.socket_path).st_mode):
                    os.unlink(self.socket_path)
            except OSError:
                pass


def main() -> None:
    logging.basicConfig(level=os.getenv("VERIFORGE_LOG_LEVEL", "INFO"))
    socket_path = os.getenv("VERIFORGE_SANDBOX_SOCKET", DEFAULT_SOCKET_PATH).strip() or DEFAULT_SOCKET_PATH
    server = SandboxUnixHTTPServer(socket_path)
    LOGGER.info(
        "veriforge E2B sandbox broker listening on unix socket %s (e2b_configured=%s)",
        socket_path,
        bool(server.resolve_api_key()),
    )

    def _handle_sigterm(_signum: int, _frame: Any) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, _handle_sigterm)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        LOGGER.info("shutting down E2B sandbox broker")
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
