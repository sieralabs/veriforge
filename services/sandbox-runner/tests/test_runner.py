"""Tests for the isolated Unix-socket sandbox runner."""

from __future__ import annotations

import http.client
import json
import os
import socket
import tempfile
import threading
import time
import unittest
from typing import Any

import server as runner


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


class SandboxRunnerTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmpdir = tempfile.TemporaryDirectory(prefix="vf-sandbox-test-")
        self.socket_path = os.path.join(self._tmpdir.name, "runner.sock")
        self.srv = runner.SandboxUnixHTTPServer(
            self.socket_path,
            max_concurrent_runs=2,
            run_timeout_seconds=1.5,
            max_output_bytes=2048,
        )
        self.thread = threading.Thread(target=self.srv.serve_forever, daemon=True)
        self.thread.start()

    def tearDown(self) -> None:
        self.srv.shutdown()
        self.srv.server_close()
        self.thread.join(timeout=3.0)
        self._tmpdir.cleanup()

    def test_healthz_over_unix_socket(self) -> None:
        status, data = request_unix(self.socket_path, "GET", "/healthz")
        self.assertEqual(status, 200)
        self.assertEqual(data, {"service": "sandbox-runner", "status": "ok"})

    def test_python_hello_world_executes_successfully(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [{"path": "main.py", "content": "print('hello python')\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertEqual(data["stdout"], "hello python\n")
        self.assertEqual(data["stderr"], "")
        self.assertFalse(data["timed_out"])
        self.assertFalse(data["truncated"])
        self.assertIsInstance(data["duration_ms"], int)

    def test_python_sibling_import_executes_successfully(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [
                    {
                        "path": "helper.py",
                        "content": "def greet(name: str) -> str:\n    return f'hello {name}'\n",
                    },
                    {
                        "path": "main.py",
                        "content": "from helper import greet\nprint(greet('sibling'))\n",
                    },
                ],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertEqual(data["stdout"], "hello sibling\n")
        self.assertEqual(data["stderr"], "")
        self.assertFalse(data["timed_out"])
        self.assertFalse(data["truncated"])

    def test_node_hello_world_executes_successfully(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "node",
                "entrypoint": "src/index.js",
                "files": [{"path": "src/index.js", "content": "console.log('hello node');\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertEqual(data["stdout"], "hello node\n")
        self.assertEqual(data["stderr"], "")
        self.assertFalse(data["timed_out"])
        self.assertFalse(data["truncated"])

    def test_syntax_error_reports_nonzero_exit_and_stderr(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "bad.py",
                "files": [{"path": "bad.py", "content": "def broken(:\n  pass\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertNotEqual(data["exit_code"], 0)
        self.assertIn("SyntaxError", data["stderr"])
        self.assertFalse(data["timed_out"])

    def test_timeout_kills_infinite_loop_process_group(self) -> None:
        started = time.monotonic()
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "loop.py",
                "files": [
                    {
                        "path": "loop.py",
                        "content": "import time\nwhile True:\n    time.sleep(0.05)\n",
                    }
                ],
            },
        )
        elapsed = time.monotonic() - started
        self.assertEqual(status, 200)
        self.assertTrue(data["timed_out"])
        self.assertIsNone(data["exit_code"])
        self.assertLess(elapsed, 5.0)

    def test_output_cap_truncates_stdout_without_oom(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "flood.py",
                "files": [
                    {
                        "path": "flood.py",
                        "content": "print('A' * 20000)\n",
                    }
                ],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertTrue(data["truncated"])
        self.assertLessEqual(len(data["stdout"].encode("utf-8")), 2048)

    def test_env_isolation_strips_parent_marker_variable(self) -> None:
        marker_key = "VERIFORGE_SANDBOX_TEST_SECRET_MARKER"
        old = os.environ.get(marker_key)
        os.environ[marker_key] = "do-not-leak"
        try:
            status, data = request_unix(
                self.socket_path,
                "POST",
                "/v1/run",
                {
                    "language": "python",
                    "entrypoint": "envcheck.py",
                    "files": [
                        {
                            "path": "envcheck.py",
                            "content": (
                                "import json, os\n"
                                "print(json.dumps(sorted(os.environ.keys())))\n"
                            ),
                        }
                    ],
                },
            )
        finally:
            if old is None:
                os.environ.pop(marker_key, None)
            else:
                os.environ[marker_key] = old
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        child_keys = json.loads(data["stdout"])
        self.assertNotIn(marker_key, child_keys)
        self.assertEqual(set(child_keys), set(runner.MINIMAL_ENV.keys()))

    def test_validation_rejects_traversal_shell_injection_secret_and_missing_entrypoint(self) -> None:
        cases = [
            # Path traversal
            {
                "language": "python",
                "entrypoint": "../escape.py",
                "files": [{"path": "../escape.py", "content": "print(1)\n"}],
            },
            # Shell metacharacters in entrypoint
            {
                "language": "python",
                "entrypoint": "x.py; rm -rf /",
                "files": [{"path": "x.py; rm -rf /", "content": "print(1)\n"}],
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
            # Secret file path
            {
                "language": "python",
                "entrypoint": "main.py",
                "files": [
                    {"path": "main.py", "content": "print(1)\n"},
                    {"path": ".env", "content": "API_KEY=123\n"},
                ],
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
                self.assertEqual(data["error"]["code"], "invalid_sandbox_request")

    def test_leading_dash_entrypoint_is_not_parsed_as_cli_flag(self) -> None:
        status, data = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "python",
                "entrypoint": "-cprint.py",
                "files": [{"path": "-cprint.py", "content": "print('safe script')\n"}],
            },
        )
        self.assertEqual(status, 200)
        self.assertEqual(data["exit_code"], 0)
        self.assertEqual(data["stdout"], "safe script\n")

        status_js, data_js = request_unix(
            self.socket_path,
            "POST",
            "/v1/run",
            {
                "language": "node",
                "entrypoint": "--eval.js",
                "files": [{"path": "--eval.js", "content": "console.log('safe node');\n"}],
            },
        )
        self.assertEqual(status_js, 200)
        self.assertEqual(data_js["exit_code"], 0)
        self.assertEqual(data_js["stdout"], "safe node\n")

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

    def test_concurrency_cap_returns_503_when_busy(self) -> None:
        results: list[tuple[int, dict[str, Any]]] = []
        lock = threading.Lock()
        barrier = threading.Barrier(2)

        def run_slow() -> None:
            barrier.wait()
            res = request_unix(
                self.socket_path,
                "POST",
                "/v1/run",
                {
                    "language": "python",
                    "entrypoint": "slow.py",
                    "files": [{"path": "slow.py", "content": "import time\ntime.sleep(0.6)\nprint('ok')\n"}],
                },
            )
            with lock:
                results.append(res)

        t1 = threading.Thread(target=run_slow)
        t2 = threading.Thread(target=run_slow)
        t1.start()
        t2.start()
        time.sleep(0.15)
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
        t1.join(timeout=5.0)
        t2.join(timeout=5.0)

        self.assertEqual(busy_status, 503)
        self.assertEqual(busy_data["error"]["code"], "sandbox_busy")
        self.assertEqual(len(results), 2)
        for code, payload in results:
            self.assertEqual(code, 200)
            self.assertEqual(payload["exit_code"], 0)


if __name__ == "__main__":
    unittest.main()
