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

    def __init__(self, exit_code: int, stdout: str = "", stderr: str = "") -> None:
        super().__init__(f"Command exited with code {exit_code}")
        self.exit_code = exit_code
        self.stdout = stdout
        self.stderr = stderr


class TimeoutException(Exception):
    """Fake stand-in matching e2b.exceptions.TimeoutException."""

    def __init__(self, message: str = "command timed out", stdout: str = "", stderr: str = "") -> None:
        super().__init__(message)
        self.stdout = stdout
        self.stderr = stderr


@dataclass
class FakeCommandResult:
    exit_code: int
    stdout: str = ""
    stderr: str = ""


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
    ) -> None:
        self.calls: list[dict[str, Any]] = []
        self._result = result or FakeCommandResult(exit_code=0, stdout="", stderr="")
        self._error = error
        self._on_run = on_run

    def run(
        self,
        cmd: str,
        *,
        cwd: str | None = None,
        timeout: float | None = None,
        envs: dict[str, str] | None = None,
    ) -> FakeCommandResult:
        self.calls.append({"cmd": cmd, "cwd": cwd, "timeout": timeout, "envs": envs})
        if self._on_run is not None:
            self._on_run()
        if self._error is not None:
            raise self._error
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
    ) -> None:
        self.files = FakeFiles(write_error=write_error)
        self.commands = FakeCommands(result=result, error=run_error, on_run=on_run)
        self.kill_calls = 0
        self._kill_error = kill_error

    def kill(self) -> bool:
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


if __name__ == "__main__":
    unittest.main()
