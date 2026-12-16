"""Fake-factory unit tests for the Unix-socket E2B sandbox broker.

Runs completely offline with Python stdlib only: no real code execution,
no network calls, no E2B SDK required, and no API key required.
"""

from __future__ import annotations

import http.client
import json
import os
import socket
import tempfile
import threading
import unittest
from dataclasses import dataclass
from typing import Any

import server as runner


class CommandExitException(Exception):
    """Fake stand-in matching e2b.CommandExitException attributes."""

    def __init__(
        self,
        exit_code: int,
        stdout: str | None = "",
        stderr: str | None = "",
    ) -> None:
        super().__init__(f"Command exited with code {exit_code}")
        self.exit_code = exit_code
        self.stdout = stdout
        self.stderr = stderr


class TimeoutException(Exception):
    """Fake stand-in matching e2b.exceptions.TimeoutException."""

    def __init__(
        self,
        message: str = "command timed out",
        stdout: str | None = None,
        stderr: str | None = None,
    ) -> None:
        super().__init__(message)
        if stdout is not None:
            self.stdout = stdout
        if stderr is not None:
            self.stderr = stderr


@dataclass
class FakeCommandResult:
    exit_code: int
    stdout: str | None = ""
    stderr: str | None = ""


class FakeFiles:
    def __init__(self, write_error: Exception | None = None) -> None:
        self.batch_calls: list[list[dict[str, Any]]] = []
        self.single_calls: list[tuple[str, Any]] = []
        self._write_error = write_error

    def write_files(self, entries: list[dict[str, Any]]) -> list[dict[str, str]]:
        self.batch_calls.append(list(entries))
        if self._write_error is not None:
            raise self._write_error
        return [{"path": e["path"]} for e in entries]

    def write(self, path: str, data: Any) -> dict[str, str]:
        self.single_calls.append((path, data))
        if self._write_error is not None:
            raise self._write_error
        return {"path": path}


class FakeCommands:
    def __init__(
        self,
        *,
        result: FakeCommandResult | None = None,
        error: Exception | None = None,
        on_run: Any = None,
        stream_events: Any = None,
        swallow_callback_errors: bool = False,
    ) -> None:
        self.calls: list[dict[str, Any]] = []
        self._result = result or FakeCommandResult(exit_code=0, stdout="", stderr="")
        self._error = error
        self._on_run = on_run
        self._stream_events = stream_events
        self._swallow_callback_errors = swallow_callback_errors
        self.chunks_emitted = 0

    def run(
        self,
        cmd: str,
        *,
        cwd: str | None = None,
        timeout: float | None = None,
        envs: dict[str, str] | None = None,
        on_stdout: Any = None,
        on_stderr: Any = None,
        retain_output: bool = True,
    ) -> FakeCommandResult:
        self.calls.append(
            {
                "cmd": cmd,
                "cwd": cwd,
                "timeout": timeout,
                "envs": envs,
                "has_on_stdout": callable(on_stdout),
                "has_on_stderr": callable(on_stderr),
                "retain_output": retain_output,
            }
        )
        if self._on_run is not None:
            self._on_run()
        if self._stream_events is not None:
            events = self._stream_events() if callable(self._stream_events) else self._stream_events
            for stream_name, chunk in events:
                self.chunks_emitted += 1
                cb = on_stdout if stream_name == "stdout" else on_stderr
                if cb is not None:
                    if self._swallow_callback_errors:
                        try:
                            cb(chunk)
                        except Exception:
                            pass
                    else:
                        cb(chunk)
        if self._error is not None:
            raise self._error
        if not retain_output and self._stream_events is not None:
            return FakeCommandResult(exit_code=self._result.exit_code, stdout=None, stderr=None)
        return self._result


class FakeSandbox:
    def __init__(
        self,
        *,
        result: FakeCommandResult | None = None,
        run_error: Exception | None = None,
        write_error: Exception | None = None,
        kill_error: Exception | None = None,
        on_run: Any = None,
        stream_events: Any = None,
        swallow_callback_errors: bool = False,
    ) -> None:
        self.files = FakeFiles(write_error=write_error)
        self.commands = FakeCommands(
            result=result,
            error=run_error,
            on_run=on_run,
            stream_events=stream_events,
            swallow_callback_errors=swallow_callback_errors,
        )
        self.kill_calls = 0
        self._kill_lock = threading.Lock()
        self._kill_error = kill_error

    def kill(self) -> bool:
        with self._kill_lock:
            self.kill_calls += 1
        if self._kill_error is not None:
            raise self._kill_error
        return True


class RecordingFactory:
    def __init__(self, builder: Any = None) -> None:
        self.calls: list[dict[str, Any]] = []
        self.sandboxes: list[FakeSandbox] = []
        self._builder = builder or (lambda: FakeSandbox())

    def __call__(
        self,
        api_key: str,
        template: str | None,
        lifecycle_seconds: int,
        *,
        allow_internet_access: bool = False,
        metadata: dict[str, str] | None = None,
    ) -> FakeSandbox:
        self.calls.append(
            {
                "api_key": api_key,
                "template": template,
                "lifecycle_seconds": lifecycle_seconds,
                "allow_internet_access": allow_internet_access,
                "metadata": metadata,
            }
        )
        sbx = self._builder()
        self.sandboxes.append(sbx)
        return sbx


class UnixHTTPConnection(http.client.HTTPConnection):
    """Minimal stdlib HTTPConnection over a Unix domain socket."""

    def __init__(self, socket_path: str, timeout: float = 15.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


def request_unix(
    socket_path: str,
    method: str,
    path: str,
    body: dict[str, Any] | bytes | None = None,
) -> tuple[int, dict[str, Any]]:
    conn = UnixHTTPConnection(socket_path)
    try:
        headers: dict[str, str] = {}
        payload: bytes | None = None
        if isinstance(body, dict):
            payload = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
            headers["Content-Length"] = str(len(payload))
        elif isinstance(body, bytes):
            payload = body
            headers["Content-Type"] = "application/json"
            headers["Content-Length"] = str(len(payload))
        conn.request(method, path, body=payload, headers=headers)
        resp = conn.getresponse()
        raw = resp.read()
        return resp.status, json.loads(raw.decode("utf-8"))
    finally:
        conn.close()


class E2BSandboxBrokerTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory(prefix="vf-sandbox-broker-test-")
        self.socket_path = os.path.join(self._tmpdir.name, "runner.sock")
        self.factory = RecordingFactory()
        self.srv = runner.SandboxUnixHTTPServer(
            self.socket_path,
            max_concurrent_runs=2,
            run_timeout_seconds=10,
            max_output_bytes=2048,
            api_key="test-fake-e2b-key",
            template="",
            lifecycle_seconds=90,
            sandbox_factory=self.factory,
        )
        self.thread = threading.Thread(target=self.srv.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self) -> None:
        self.srv.shutdown()
        self.srv.server_close()
        self.thread.join(timeout=3.0)
        self._tmpdir.cleanup()

    def test_healthz_reports_e2b_configured_true_and_false_without_leaking_key(self) -> None:
        status, data = request_unix(self.socket_path, "GET", "/healthz")
        self.assertEqual(status, 200)
        self.assertEqual(data["status"], "ok")
        self.assertTrue(data["e2b_configured"])
        self.assertNotIn("test-fake-e2b-key", json.dumps(data))

        self.srv.api_key = ""
        status2, data2 = request_unix(self.socket_path, "GET", "/healthz")
        self.assertEqual(status2, 200)
        self.assertEqual(data2["status"], "ok")
        self.assertFalse(data2["e2b_configured"])

    def test_python_and_node_command_construction_and_factory_options(self) -> None:
        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout="hello from e2b\n", stderr="")
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [
                    {"path": "helper.py", "content": "x = 1\n"},
                    {"path": "main.py", "content": "import helper\nprint(helper.x)\n"},
                ],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertEqual(data["stdout"], "hello from e2b\n")
        self.assertEqual(data["stderr"], "")
        self.assertFalse(data["timed_out"])
        self.assertFalse(data["truncated"])
        self.assertIsInstance(data["duration_ms"], int)

        self.assertEqual(len(self.factory.calls), 1)
        call = self.factory.calls[0]
        self.assertEqual(call["api_key"], "test-fake-e2b-key")
        self.assertIsNone(call["template"])
        self.assertEqual(call["lifecycle_seconds"], 90)
        self.assertFalse(call["allow_internet_access"])
        self.assertEqual(call["metadata"], {"app": "veriforge-coding"})

        sbx = self.factory.sandboxes[0]
        self.assertEqual(
            sbx.files.batch_calls,
            [
                [
                    {"path": "/home/user/project/helper.py", "data": "x = 1\n"},
                    {"path": "/home/user/project/main.py", "data": "import helper\nprint(helper.x)\n"},
                ]
            ],
        )
        self.assertEqual(
            sbx.commands.calls,
            [
                {
                    "cmd": "python3 ./main.py",
                    "cwd": "/home/user/project",
                    "timeout": 10,
                    "envs": {
                        "PYTHONDONTWRITEBYTECODE": "1",
                        "PYTHONNOUSERSITE": "1",
                        "NODE_NO_WARNINGS": "1",
                    },
                    "has_on_stdout": True,
                    "has_on_stderr": True,
                    "retain_output": False,
                }
            ],
        )
        self.assertEqual(sbx.kill_calls, 1)

        # Node run with nested path and leading-dash filename safety
        self.srv.template = "custom-tpl"
        status_js, data_js = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "node",
                "entrypoint": "src/index.mjs",
                "files": [{"path": "src/index.mjs", "content": "console.log('node')\n"}],
            },
        )
        self.assertEqual(status_js, 200)
        self.assertEqual(data_js["exit_code"], 0)
        self.assertEqual(self.factory.calls[1]["template"], "custom-tpl")
        self.assertFalse(self.factory.calls[1]["allow_internet_access"])
        sbx_js = self.factory.sandboxes[1]
        self.assertEqual(sbx_js.commands.calls[0]["cmd"], "node ./src/index.mjs")
        self.assertEqual(sbx_js.commands.calls[0]["cwd"], "/home/user/project")
        self.assertEqual(sbx_js.commands.calls[0]["timeout"], 10)
        self.assertEqual(sbx_js.kill_calls, 1)

    def test_nonzero_exit_passthrough_and_kill_called(self) -> None:
        self.factory._builder = lambda: FakeSandbox(
            run_error=CommandExitException(exit_code=2, stdout="partial\n", stderr="SyntaxError: bad\n")
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "bad.py",
                "files": [{"path": "bad.py", "content": "def broken(:\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 2)
        self.assertEqual(data["stdout"], "partial\n")
        self.assertEqual(data["stderr"], "SyntaxError: bad\n")
        self.assertFalse(data["timed_out"])
        self.assertFalse(data["truncated"])
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_timeout_mapping_and_kill_called(self) -> None:
        self.factory._builder = lambda: FakeSandbox(
            run_error=TimeoutException("deadline exceeded", stdout="tick\n", stderr="")
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "loop.py",
                "files": [{"path": "loop.py", "content": "while True: pass\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertIsNone(data["exit_code"])
        self.assertTrue(data["timed_out"])
        self.assertEqual(data["stdout"], "tick\n")
        self.assertEqual(data["stderr"], "")
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_truncation_flag_and_utf8_safe_boundary(self) -> None:
        # 1000 euro signs = 3000 UTF-8 bytes > 2048 max_output_bytes in setUp
        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout="€" * 1000, stderr="err")
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "flood.py",
                "files": [{"path": "flood.py", "content": "print('x')\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertTrue(data["truncated"])
        encoded = data["stdout"].encode("utf-8")
        self.assertLessEqual(len(encoded), 2048)
        self.assertNotIn("\ufffd", data["stdout"])
        self.assertEqual(data["stdout"], "€" * (2048 // 3))
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_sdk_transport_error_returns_generic_502_and_kills_sandbox(self) -> None:
        self.factory._builder = lambda: FakeSandbox(
            run_error=RuntimeError("provider internal secret token=sk-secret-999"),
            kill_error=RuntimeError("kill failed too"),
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [{"path": "main.py", "content": "print(1)\n"}],
            },
        )
        self.assertEqual(status, 502)
        self.assertEqual(data["error"], "sandbox_error")
        self.assertNotIn("sk-secret-999", json.dumps(data))
        self.assertNotIn("provider internal", json.dumps(data))
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_file_write_error_returns_502_and_kills_sandbox(self) -> None:
        self.factory._builder = lambda: FakeSandbox(
            write_error=RuntimeError("upload failed with internal body")
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "-cprint.py",
                "files": [{"path": "-cprint.py", "content": "print(1)\n"}],
            },
        )
        self.assertEqual(status, 502)
        self.assertEqual(data["error"], "sandbox_error")
        self.assertNotIn("internal body", json.dumps(data))
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)
        self.assertEqual(runner._build_run_command("python", "-cprint.py"), "python3 ./-cprint.py")
        self.assertEqual(runner._build_run_command("node", "--eval.js"), "node ./--eval.js")

    def test_missing_api_key_returns_503_and_never_calls_factory(self) -> None:
        self.srv.api_key = ""
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [{"path": "main.py", "content": "print(1)\n"}],
            },
        )
        self.assertEqual(status, 503)
        self.assertEqual(data["error"], "sandbox_unavailable")
        self.assertEqual(len(self.factory.calls), 0)

    def test_validation_rejections_never_call_factory(self) -> None:
        cases = [
            # Path traversal
            {
                "language": "python",
                "entrypoint": "../escape.py",
                "files": [{"path": "../escape.py", "content": "print(1)\n"}],
            },
            # Shell metacharacters
            {
                "language": "python",
                "entrypoint": "x.py; rm -rf /",
                "files": [{"path": "x.py; rm -rf /", "content": "print(1)\n"}],
            },
            # Secret path
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [
                    {"path": "main.py", "content": "print(1)\n"},
                    {"path": ".env", "content": "KEY=1\n"},
                ],
            },
            # Entrypoint not in files
            {
                "language": "python",
                "entrypoint": "missing.py",
                "files": [{"path": "main.py", "content": "print(1)\n"}],
            },
            # Extension mismatch
            {
                "language": "python",
                "entrypoint": "index.js",
                "files": [{"path": "index.js", "content": "console.log(1)\n"}],
            },
            # Unknown field
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [{"path": "main.py", "content": "print(1)\n"}],
                "command": "id",
            },
            # File/directory collision
            {
                "language": "python",
                "entrypoint": "a/b.py",
                "files": [
                    {"path": "a", "content": "not a dir"},
                    {"path": "a/b.py", "content": "print(1)\n"},
                ],
            },
        ]
        for case in cases:
            with self.subTest(case=case):
                status, data = request_unix(self.socket_path, "POST", "/v1/run", case)
                self.assertEqual(status, 400)
                self.assertEqual(data["error"], "invalid_sandbox_request")
        self.assertEqual(len(self.factory.calls), 0)

    def test_concurrency_cap_returns_503_when_busy(self) -> None:
        started_count = 0
        count_lock = threading.Lock()
        both_started = threading.Event()
        release = threading.Event()

        def block_on_run() -> None:
            nonlocal started_count
            with count_lock:
                started_count += 1
                if started_count == 2:
                    both_started.set()
            release.wait(timeout=5.0)

        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout="ok\n"),
            on_run=block_on_run,
        )

        results: list[tuple[int, dict[str, Any]]] = []
        results_lock = threading.Lock()

        def worker() -> None:
            res = request_unix(
                self.socket_path,
                "POST",
                "/v1/run",
                {
                    "language": "python",
                    "entrypoint": "slow.py",
                    "files": [{"path": "slow.py", "content": "print('ok')\n"}],
                },
            )
            with results_lock:
                results.append(res)

        t1 = threading.Thread(target=worker)
        t2 = threading.Thread(target=worker)
        t1.start()
        t2.start()
        self.assertTrue(both_started.wait(timeout=3.0), "expected two runs to occupy slots")

        busy_status, busy_data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "fast.py",
                "files": [{"path": "fast.py", "content": "print('fast')\n"}],
            },
        )
        release.set()
        t1.join(timeout=5.0)
        t2.join(timeout=5.0)

        self.assertEqual(busy_status, 503)
        self.assertEqual(busy_data["error"], "sandbox_busy")
        self.assertEqual(len(results), 2)
        for code, payload in results:
            self.assertEqual(code, 200)
            self.assertEqual(payload["exit_code"], 0)
        self.assertEqual(len(self.factory.calls), 2)
        for sbx in self.factory.sandboxes:
            self.assertEqual(sbx.kill_calls, 1)

    def test_lifecycle_seconds_default_and_clamp(self) -> None:
        self.assertEqual(runner.parse_lifecycle_seconds(None), 90)
        self.assertEqual(runner.parse_lifecycle_seconds(""), 90)
        self.assertEqual(runner.parse_lifecycle_seconds("invalid"), 90)
        self.assertEqual(runner.parse_lifecycle_seconds("5"), 30)
        self.assertEqual(runner.parse_lifecycle_seconds("120"), 120)
        self.assertEqual(runner.parse_lifecycle_seconds("999"), 300)

    def test_secret_path_allows_env_example_and_rejects_secrets(self) -> None:
        self.assertFalse(runner.is_secret_like_path(".env.example"))
        self.assertFalse(runner.is_secret_like_path("config/.env.example"))
        for bad in (
            ".env",
            ".env.local",
            "certs/server.pem",
            "keys/app.key",
            "keys/store.p12",
            "ssh/id_rsa",
            "ssh/id_ed25519.pub",
            "credentials.json",
            "my_secret_file.py",
        ):
            self.assertTrue(runner.is_secret_like_path(bad), f"expected {bad} to be rejected")

    def test_streaming_callbacks_cap_at_64kib_utf8_safe_and_discard_beyond(self) -> None:
        # Use production 64 KiB cap and 1 MiB streaming ceiling.
        self.srv.max_output_bytes = runner.MAX_OUTPUT_BYTES
        self.srv.max_streamed_bytes = runner.MAX_STREAMED_BYTES

        def emit_above_64kib_under_1mib():
            # 40 chunks * 1000 euro signs = 120,000 UTF-8 bytes (> 64 KiB, < 1 MiB)
            for _ in range(40):
                yield ("stdout", "€" * 1000)
            # Trailing ASCII must NOT be spliced into any leftover 1-2 bytes after truncation.
            yield ("stdout", "TAIL")
            # stderr also exceeds 64 KiB
            for _ in range(10):
                yield ("stderr", "E" * 8192)

        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout=None, stderr=None),
            stream_events=emit_above_64kib_under_1mib,
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "stream_big.py",
                "files": [{"path": "stream_big.py", "content": "print('x')\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertFalse(data["timed_out"])
        self.assertTrue(data["truncated"])
        stdout_bytes = data["stdout"].encode("utf-8")
        stderr_bytes = data["stderr"].encode("utf-8")
        self.assertLessEqual(len(stdout_bytes), runner.MAX_OUTPUT_BYTES)
        self.assertLessEqual(len(stderr_bytes), runner.MAX_OUTPUT_BYTES)
        self.assertNotIn("\ufffd", data["stdout"])
        self.assertEqual(data["stdout"], "€" * (runner.MAX_OUTPUT_BYTES // 3))
        self.assertNotIn("TAIL", data["stdout"])
        self.assertEqual(data["stderr"], "E" * runner.MAX_OUTPUT_BYTES)

        sbx = self.factory.sandboxes[0]
        self.assertEqual(sbx.commands.calls[0]["retain_output"], False)
        self.assertEqual(sbx.commands.chunks_emitted, 51)
        self.assertEqual(sbx.kill_calls, 1)

    def test_streaming_hard_ceiling_aborts_early_and_kills_sandbox(self) -> None:
        self.srv.max_output_bytes = runner.MAX_OUTPUT_BYTES
        self.srv.max_streamed_bytes = runner.MAX_STREAMED_BYTES

        def flood_16mib():
            # 512 chunks * 32 KiB = 16 MiB; broker must abort as soon as > 1 MiB (33rd chunk).
            chunk = "A" * (32 * 1024)
            for _ in range(512):
                yield ("stdout", chunk)

        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout=None, stderr=None),
            stream_events=flood_16mib,
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "flood.py",
                "files": [{"path": "flood.py", "content": "while True: print('A'*32768)\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertIsNone(data["exit_code"])
        self.assertFalse(data["timed_out"])
        self.assertTrue(data["truncated"])
        self.assertEqual(len(data["stdout"].encode("utf-8")), runner.MAX_OUTPUT_BYTES)
        self.assertEqual(data["stdout"], "A" * runner.MAX_OUTPUT_BYTES)
        self.assertEqual(data["stderr"], "")

        sbx = self.factory.sandboxes[0]
        # 32 * 32 KiB == 1 MiB (allowed), 33rd chunk pushes to 1056 KiB > 1 MiB -> abort immediately
        self.assertEqual(sbx.commands.chunks_emitted, 33)
        self.assertEqual(sbx.kill_calls, 1)

    def test_streaming_captures_output_before_timeout_and_nonzero_exit_without_retained_result(self) -> None:
        # 1. TimeoutException without stdout/stderr attributes (real e2b==2.64.0 behavior)
        self.factory._builder = lambda: FakeSandbox(
            stream_events=[("stdout", "before "), ("stdout", "timeout\n"), ("stderr", "warn\n")],
            run_error=TimeoutException("deadline exceeded"),
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "slow.py",
                "files": [{"path": "slow.py", "content": "import time; time.sleep(99)\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertIsNone(data["exit_code"])
        self.assertTrue(data["timed_out"])
        self.assertFalse(data["truncated"])
        self.assertEqual(data["stdout"], "before timeout\n")
        self.assertEqual(data["stderr"], "warn\n")
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

        # 2. CommandExitException with stdout=None, stderr=None (real e2b==2.64.0 retain_output=False)
        self.factory._builder = lambda: FakeSandbox(
            stream_events=[("stdout", "step 1\n"), ("stderr", "boom\n")],
            run_error=CommandExitException(exit_code=3, stdout=None, stderr=None),
        )
        status2, data2 = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "fail.py",
                "files": [{"path": "fail.py", "content": "raise SystemExit(3)\n"}],
            },
        )
        self.assertEqual(status2, 200)
        self.assertEqual(data2["exit_code"], 3)
        self.assertFalse(data2["timed_out"])
        self.assertFalse(data2["truncated"])
        self.assertEqual(data2["stdout"], "step 1\n")
        self.assertEqual(data2["stderr"], "boom\n")
        self.assertEqual(self.factory.sandboxes[1].kill_calls, 1)

    def test_legacy_commands_run_without_callbacks_still_truncates_safely(self) -> None:
        class LegacyCommands:
            def __init__(self) -> None:
                self.calls: list[dict[str, Any]] = []

            def run(
                self,
                cmd: str,
                *,
                cwd: str | None = None,
                timeout: float | None = None,
                envs: dict[str, str] | None = None,
            ) -> FakeCommandResult:
                self.calls.append({"cmd": cmd, "cwd": cwd, "timeout": timeout, "envs": envs})
                return FakeCommandResult(exit_code=0, stdout="Z" * 5000, stderr="")

        class LegacySandbox:
            def __init__(self) -> None:
                self.files = FakeFiles()
                self.commands = LegacyCommands()
                self.kill_calls = 0

            def kill(self) -> bool:
                self.kill_calls += 1
                return True

        self.factory._builder = lambda: LegacySandbox()
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "legacy.py",
                "files": [{"path": "legacy.py", "content": "print('Z'*5000)\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertTrue(data["truncated"])
        self.assertEqual(data["stdout"], "Z" * 2048)
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_sdk_swallowing_callback_exception_still_kills_and_reports_truncated(self) -> None:
        self.srv.max_output_bytes = 2048
        self.srv.max_streamed_bytes = 4096

        def emit_chunks():
            for _ in range(4):
                yield ("stdout", "B" * 2048)

        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout=None, stderr=None),
            stream_events=emit_chunks,
            swallow_callback_errors=True,
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "swallow.py",
                "files": [{"path": "swallow.py", "content": "print('B'*8192)\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertIsNone(data["exit_code"])
        self.assertFalse(data["timed_out"])
        self.assertTrue(data["truncated"])
        self.assertEqual(data["stdout"], "B" * 2048)
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_split_multibyte_utf8_bytes_across_stream_chunks(self) -> None:
        # Directly verify _CappedStreamBuffer handles 3-byte (€) and 4-byte (🚀) UTF-8 split across chunks.
        euro = "€".encode("utf-8")  # 3 bytes: b"\xe2\x82\xac"
        rocket = "🚀".encode("utf-8")  # 4 bytes: b"\xf0\x9f\x9a\x80"
        buf = runner._CappedStreamBuffer(16)
        self.assertEqual(buf.append(euro[:2]), 2)
        self.assertEqual(buf.append(euro[2:] + rocket[:1]), 2)
        self.assertEqual(buf.append(rocket[1:3]), 2)
        self.assertEqual(buf.append(rocket[3:]), 1)
        received, text, truncated = buf.snapshot()
        self.assertTrue(received)
        self.assertFalse(truncated)
        self.assertEqual(text, "€🚀")

        # Incomplete trailing UTF-8 prefix at EOF emits a single U+FFFD without breaking cap.
        eof_buf = runner._CappedStreamBuffer(3)
        eof_buf.append(b"a")
        eof_buf.append(euro[:2])
        eof_received, eof_text, eof_truncated = eof_buf.snapshot()
        self.assertTrue(eof_received)
        self.assertTrue(eof_truncated)
        self.assertEqual(eof_text, "a")

        # End-to-end streaming over /v1/run with split bytes chunks on stdout and stderr.
        self.factory._builder = lambda: FakeSandbox(
            result=FakeCommandResult(exit_code=0, stdout=None, stderr=None),
            stream_events=[
                ("stdout", b"ok:" + euro[:1]),
                ("stdout", euro[1:2]),
                ("stdout", euro[2:] + b":" + rocket[:2]),
                ("stdout", rocket[2:] + b"\n"),
                ("stderr", rocket[:3]),
                ("stderr", rocket[3:]),
            ],
        )
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "utf8_split.py",
                "files": [{"path": "utf8_split.py", "content": "print('ok')\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertFalse(data["truncated"])
        self.assertEqual(data["stdout"], "ok:€:🚀\n")
        self.assertEqual(data["stderr"], "🚀")
        self.assertNotIn("\ufffd", data["stdout"])
        self.assertNotIn("\ufffd", data["stderr"])
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)

    def test_concurrent_stream_callbacks_and_kill_once_under_lock(self) -> None:
        # 1. Concurrent appends directly to _CappedStreamBuffer never drop or corrupt lines.
        buf = runner._CappedStreamBuffer(64 * 1024)
        barrier = threading.Barrier(4)
        errors: list[BaseException] = []

        def worker(worker_id: int) -> None:
            try:
                barrier.wait(timeout=3.0)
                for i in range(50):
                    buf.append(f"w{worker_id}-{i}\n".encode("utf-8"))
            except BaseException as exc:  # pragma: no cover
                errors.append(exc)

        threads = [threading.Thread(target=worker, args=(i,)) for i in range(4)]
        for t in threads:
            t.start()
        for t in threads:
            t.join(timeout=5.0)
        self.assertEqual(errors, [])
        received, text, truncated = buf.snapshot()
        self.assertTrue(received)
        self.assertFalse(truncated)
        lines = text.splitlines()
        self.assertEqual(len(lines), 200)
        self.assertEqual(len(set(lines)), 200)

        # 2. Concurrent stdout/stderr callbacks hitting the streamed-byte ceiling kill sandbox exactly once.
        class ConcurrentCommands:
            def run(
                self,
                cmd: str,
                *,
                cwd: str | None = None,
                timeout: float | None = None,
                envs: dict[str, str] | None = None,
                on_stdout: Any = None,
                on_stderr: Any = None,
                retain_output: bool = True,
            ) -> FakeCommandResult:
                cb_barrier = threading.Barrier(2)

                def emit(cb: Any, ch: bytes) -> None:
                    cb_barrier.wait(timeout=3.0)
                    for _ in range(10):
                        try:
                            cb(ch)
                        except Exception:
                            pass

                t_out = threading.Thread(target=emit, args=(on_stdout, b"O" * 512))
                t_err = threading.Thread(target=emit, args=(on_stderr, b"E" * 512))
                t_out.start()
                t_err.start()
                t_out.join(timeout=5.0)
                t_err.join(timeout=5.0)
                return FakeCommandResult(exit_code=0, stdout=None, stderr=None)

        class ConcurrentSandbox:
            def __init__(self) -> None:
                self.files = FakeFiles()
                self.commands = ConcurrentCommands()
                self.kill_calls = 0
                self._kill_lock = threading.Lock()

            def kill(self) -> bool:
                with self._kill_lock:
                    self.kill_calls += 1
                return True

        self.srv.max_output_bytes = 2048
        self.srv.max_streamed_bytes = 4096
        self.factory._builder = lambda: ConcurrentSandbox()
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "concurrent.py",
                "files": [{"path": "concurrent.py", "content": "print(1)\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertIsNone(data["exit_code"])
        self.assertTrue(data["truncated"])
        self.assertEqual(self.factory.sandboxes[0].kill_calls, 1)


if __name__ == "__main__":
    unittest.main()
