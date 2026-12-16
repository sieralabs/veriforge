"""Isolated Unix-socket sandbox runner for Veriforge coding turns.

Executes validated Python 3.12 or Node.js project files inside a fresh
temporary directory with no TCP listener, fixed argv (no shell), minimal
environment allowlist, process-group timeout termination, per-stream
output bounds, and POSIX resource limits.
"""

from __future__ import annotations

import errno
import json
import logging
import os
import re
import resource
import shutil
import signal
import socket
import socketserver
import stat
import subprocess
import sys
import tempfile
import threading
import time
from http import HTTPStatus
from http.server import BaseHTTPRequestHandler
from typing import Any

LOGGER = logging.getLogger("veriforge.sandbox")

DEFAULT_SOCKET_PATH = "/run/veriforge-sandbox/runner.sock"
MAX_BODY_BYTES = 2 * 1024 * 1024  # 2 MiB
MAX_FILES = 50
MAX_FILE_CHARS = 100_000
MAX_TOTAL_CHARS = 400_000
MAX_PATH_CHARS = 512
DEFAULT_TIMEOUT_SECONDS = 10.0
MAX_OUTPUT_BYTES = 64 * 1024  # 64 KiB per stream
MAX_CONCURRENT_RUNS = 2
REQUEST_SOCKET_TIMEOUT = 15.0

RLIMIT_CPU_SECONDS = 5
RLIMIT_FSIZE_BYTES = 16 * 1024 * 1024  # 16 MiB
RLIMIT_NOFILE_COUNT = 256

VALID_LANGUAGES = frozenset({"python", "node"})
PATH_ALLOWED_RE = re.compile(r"^[A-Za-z0-9._/-]+$")

MINIMAL_ENV = {
    "PATH": "/usr/local/bin:/usr/bin:/bin",
    "HOME": "/tmp",
    "LANG": "C.UTF-8",
    "PYTHONDONTWRITEBYTECODE": "1",
    "PYTHONNOUSERSITE": "1",
    "NODE_NO_WARNINGS": "1",
}


class SandboxValidationError(ValueError):
    """Raised when a sandbox run request violates path, size, or schema rules."""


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


def _apply_child_rlimits() -> None:
    """Apply POSIX rlimits inside the child process before exec.

    RLIMIT_AS is intentionally omitted because Node/V8 reserves large virtual
    address space; container mem_limit and pids_limit enforce memory bounds.
    """
    limits = (
        (resource.RLIMIT_CPU, RLIMIT_CPU_SECONDS),
        (resource.RLIMIT_FSIZE, RLIMIT_FSIZE_BYTES),
        (resource.RLIMIT_NOFILE, RLIMIT_NOFILE_COUNT),
    )
    for limit_kind, desired in limits:
        try:
            _soft, hard = resource.getrlimit(limit_kind)
            if hard == resource.RLIM_INFINITY:
                target = desired
            else:
                target = min(desired, hard)
            resource.setrlimit(limit_kind, (target, target))
        except (OSError, ValueError):
            # Best-effort inside constrained test containers where hard limits
            # may already be tighter or non-adjustable.
            pass


def _write_project_files(tmpdir: str, files: list[dict[str, str]]) -> None:
    """Write validated files into tmpdir without following symlinks."""
    root_real = os.path.realpath(tmpdir)
    for item in files:
        rel_path = item["path"]
        target = os.path.normpath(os.path.join(root_real, rel_path))
        if target == root_real or not target.startswith(root_real + os.sep):
            raise SandboxValidationError("resolved file path escapes sandbox directory")
        parent = os.path.dirname(target)
        try:
            os.makedirs(parent, mode=0o700, exist_ok=True)
        except (FileExistsError, NotADirectoryError) as exc:
            raise SandboxValidationError("file path collides with an existing file or directory") from exc
        parent_real = os.path.realpath(parent)
        if parent_real != root_real and not parent_real.startswith(root_real + os.sep):
            raise SandboxValidationError("resolved parent directory escapes sandbox directory")
        flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL
        if hasattr(os, "O_NOFOLLOW"):
            flags |= os.O_NOFOLLOW
        try:
            fd = os.open(target, flags, 0o600)
        except (FileExistsError, IsADirectoryError, NotADirectoryError) as exc:
            raise SandboxValidationError("file path collides with an existing file or directory") from exc
        try:
            handle = os.fdopen(fd, "w", encoding="utf-8", newline="")
        except Exception:
            try:
                os.close(fd)
            except OSError:
                pass
            raise
        with handle:
            handle.write(item["content"])


def _drain_stream(stream: Any, max_bytes: int, sink: bytearray, truncated_flag: list[bool]) -> None:
    """Read a child pipe up to max_bytes, then drain-and-discard the rest.

    Draining beyond the cap avoids pipe-buffer deadlocks while preventing a
    flooding child process from consuming unbounded runner memory.
    """
    try:
        while True:
            chunk = stream.read(8192)
            if not chunk:
                break
            remaining = max_bytes - len(sink)
            if remaining > 0:
                if len(chunk) <= remaining:
                    sink.extend(chunk)
                else:
                    sink.extend(chunk[:remaining])
                    truncated_flag[0] = True
            else:
                truncated_flag[0] = True
    except (OSError, ValueError):
        pass
    finally:
        try:
            stream.close()
        except OSError:
            pass


def _kill_process_group(pid: int) -> None:
    try:
        os.killpg(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    except OSError as exc:
        if exc.errno not in (errno.ESRCH, errno.EPERM):
            LOGGER.debug("failed to kill sandbox process group %d: %s", pid, exc)


def execute_sandbox_run(
    validated: dict[str, Any],
    *,
    timeout_seconds: float = DEFAULT_TIMEOUT_SECONDS,
    max_output_bytes: int = MAX_OUTPUT_BYTES,
) -> dict[str, Any]:
    """Execute a validated Python or Node project in an isolated temp dir."""
    effective_timeout = min(DEFAULT_TIMEOUT_SECONDS, max(0.05, float(timeout_seconds)))
    effective_cap = max(1, int(max_output_bytes))

    language = validated["language"]
    entrypoint = validated["entrypoint"]
    # Prefix with "./" so filenames starting with "-" cannot be parsed as CLI flags.
    script_arg = "./" + entrypoint
    if language == "python":
        # Use -E -s instead of -I: ignore PYTHON* env vars and user site-packages
        # while keeping the script directory on sys.path for sibling imports.
        argv = [sys.executable, "-E", "-s", script_arg]
    else:
        argv = ["node", script_arg]

    tmpdir = tempfile.mkdtemp(prefix="vf-sandbox-", dir="/tmp")
    started = time.monotonic()
    stdout_buf = bytearray()
    stderr_buf = bytearray()
    stdout_truncated = [False]
    stderr_truncated = [False]
    timed_out = False
    exit_code: int | None = None

    proc: subprocess.Popen[bytes] | None = None
    try:
        _write_project_files(tmpdir, validated["files"])
        proc = subprocess.Popen(
            argv,
            cwd=tmpdir,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            env=dict(MINIMAL_ENV),
            shell=False,
            start_new_session=True,
            preexec_fn=_apply_child_rlimits,
            close_fds=True,
        )
        t_out = threading.Thread(
            target=_drain_stream,
            args=(proc.stdout, effective_cap, stdout_buf, stdout_truncated),
            daemon=True,
        )
        t_err = threading.Thread(
            target=_drain_stream,
            args=(proc.stderr, effective_cap, stderr_buf, stderr_truncated),
            daemon=True,
        )
        t_out.start()
        t_err.start()

        try:
            exit_code = proc.wait(timeout=effective_timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            exit_code = None
            _kill_process_group(proc.pid)
            try:
                proc.wait(timeout=2.0)
            except subprocess.TimeoutExpired:
                pass

        # Ensure any lingering background child in the session is terminated.
        _kill_process_group(proc.pid)
        t_out.join(timeout=2.0)
        t_err.join(timeout=2.0)
    finally:
        if proc is not None and proc.poll() is None:
            _kill_process_group(proc.pid)
            try:
                proc.wait(timeout=1.0)
            except subprocess.TimeoutExpired:
                pass
        shutil.rmtree(tmpdir, ignore_errors=True)

    duration_ms = int((time.monotonic() - started) * 1000)
    return {
        "exit_code": exit_code,
        "stdout": bytes(stdout_buf).decode("utf-8", errors="replace"),
        "stderr": bytes(stderr_buf).decode("utf-8", errors="replace"),
        "duration_ms": duration_ms,
        "timed_out": timed_out,
        "truncated": bool(stdout_truncated[0] or stderr_truncated[0]),
    }


class SandboxHandler(BaseHTTPRequestHandler):
    server_version = "VeriforgeSandbox/0.1"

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
        self.send_json(status, {"error": {"code": code, "message": message}})

    def do_GET(self) -> None:  # noqa: N802
        if self.path == "/healthz":
            self.send_json(HTTPStatus.OK, {"service": "sandbox-runner", "status": "ok"})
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
            self.send_error_json(HTTPStatus.BAD_REQUEST, "invalid_sandbox_request", "request body must be valid UTF-8 JSON")
            return

        server: SandboxUnixHTTPServer = self.server  # type: ignore[assignment]
        if not server.run_slots.acquire(blocking=False):
            self.send_error_json(
                HTTPStatus.SERVICE_UNAVAILABLE,
                "sandbox_busy",
                "sandbox runner is busy; retry shortly",
            )
            return
        try:
            result = execute_sandbox_run(
                validated,
                timeout_seconds=server.run_timeout_seconds,
                max_output_bytes=server.max_output_bytes,
            )
        except FileNotFoundError as exc:
            LOGGER.error("sandbox runtime unavailable: %s", exc.filename)
            self.send_error_json(
                HTTPStatus.SERVICE_UNAVAILABLE,
                "sandbox_runtime_unavailable",
                "requested language runtime is not installed in the sandbox",
            )
            return
        except SandboxValidationError as exc:
            self.send_error_json(HTTPStatus.BAD_REQUEST, "invalid_sandbox_request", str(exc))
            return
        except Exception:
            LOGGER.exception("unexpected sandbox execution error")
            self.send_error_json(
                HTTPStatus.INTERNAL_SERVER_ERROR,
                "sandbox_execution_failed",
                "sandbox execution failed unexpectedly",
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
    ) -> None:
        self.socket_path = socket_path
        self.run_slots = threading.BoundedSemaphore(max_concurrent_runs)
        self.run_timeout_seconds = run_timeout_seconds
        self.max_output_bytes = max_output_bytes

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
    LOGGER.info("veriforge sandbox runner listening on unix socket %s", socket_path)

    def _handle_sigterm(_signum: int, _frame: Any) -> None:
        threading.Thread(target=server.shutdown, daemon=True).start()

    signal.signal(signal.SIGTERM, _handle_sigterm)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        LOGGER.info("shutting down sandbox runner")
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
