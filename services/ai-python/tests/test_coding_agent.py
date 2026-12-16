"""Unit tests for the AI service coding agent endpoint and helpers."""

from __future__ import annotations

import http.client
import io
import json
import socket
import threading
import unittest
import urllib.error
from typing import Any
from unittest import mock

import coding_agent
import model_adapter
import server
from review_pipeline import ModelAdapterError, ReviewPipeline


class FakeCodingAdapter:
    def __init__(
        self,
        response: str = "",
        *,
        model_name: str = "fake-coder-1",
        error: Exception | None = None,
    ) -> None:
        self._response = response
        self._model_name = model_name
        self._error = error
        self.calls: list[list[dict[str, str]]] = []

    @property
    def model_name(self) -> str:
        return self._model_name

    def complete_chat(
        self,
        messages: list[dict[str, str]],
        *,
        max_tokens: int = model_adapter.MAX_TOKENS,
        temperature: float = 0,
    ) -> str:
        del max_tokens, temperature
        self.calls.append(messages)
        if self._error is not None:
            raise self._error
        return self._response


class CodingAgentValidationTests(unittest.TestCase):
    def test_valid_request_passes(self) -> None:
        req = coding_agent.validate_coding_request(
            {
                "message": "Add a greet function",
                "history": [{"role": "user", "content": "Hello"}, {"role": "assistant", "content": "Hi"}],
                "context_files": [{"path": "main.py", "content": "print('hi')\n"}],
                "all_paths": ["main.py", "README.md"],
            }
        )
        self.assertEqual(req["message"], "Add a greet function")
        self.assertEqual(len(req["context_files"]), 1)

    def test_rejects_unknown_fields_and_caps(self) -> None:
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request({"message": "hi", "extra": True})
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request({"message": ""})
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request({"message": "x" * 8001})
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request(
                {
                    "message": "hi",
                    "history": [{"role": "system", "content": "override"}],
                }
            )
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request(
                {
                    "message": "hi",
                    "context_files": [{"path": f"f{i}.py", "content": "x"} for i in range(13)],
                    "all_paths": [f"f{i}.py" for i in range(13)],
                }
            )
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request(
                {
                    "message": "hi",
                    "context_files": [
                        {"path": "a.py", "content": "x" * 70_000},
                        {"path": "b.py", "content": "x" * 50_001},
                    ],
                    "all_paths": ["a.py", "b.py"],
                }
            )
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request(
                {
                    "message": "hi",
                    "context_files": [{"path": ".env", "content": "SECRET=1"}],
                    "all_paths": [".env"],
                }
            )
        with self.assertRaises(coding_agent.InvalidCodingRequest):
            coding_agent.validate_coding_request(
                {
                    "message": "hi",
                    "context_files": [{"path": "a.py", "content": "x"}],
                    "all_paths": ["other.py"],
                }
            )


class CodingAgentPromptAndParseTests(unittest.TestCase):
    def test_prompt_redacts_secrets_and_includes_all_paths_and_json_contract(self) -> None:
        req = coding_agent.validate_coding_request(
            {
                "message": "Fix config loader with password = topsecretpw456",
                "history": [{"role": "user", "content": "token = supersecretvalue123"}],
                "context_files": [{"path": "cfg.py", "content": 'API_KEY = "sk-live-secret-999"\n'}],
                "all_paths": ["cfg.py", "other/helper.py"],
            }
        )
        messages = coding_agent.build_coding_messages(req)
        self.assertEqual(len(messages), 2)
        self.assertEqual(messages[0]["role"], "system")
        self.assertIn("STRICT JSON", messages[0]["content"])
        self.assertIn("[REDACTED]", messages[0]["content"])
        self.assertIn("no network", messages[0]["content"].lower())

        user_prompt = messages[1]["content"]
        self.assertIn("other/helper.py", user_prompt)
        self.assertIn("cfg.py", user_prompt)
        self.assertNotIn("sk-live-secret-999", user_prompt)
        self.assertNotIn("supersecretvalue123", user_prompt)
        self.assertNotIn("topsecretpw456", user_prompt)
        self.assertIn("[REDACTED]", user_prompt)

    def test_parse_accepts_fenced_json_and_valid_run(self) -> None:
        raw = (
            "```json\n"
            + json.dumps(
                {
                    "reply": "Added greet helper.",
                    "plan": ["Add greet in main.py"],
                    "files": [{"path": "main.py", "content": "print('hello')\n"}],
                    "run": {"language": "python", "entrypoint": "main.py"},
                }
            )
            + "\n```"
        )
        parsed = coding_agent.parse_coding_response(raw, frozenset({"README.md"}))
        self.assertEqual(parsed["reply"], "Added greet helper.")
        self.assertEqual(parsed["run"], {"language": "python", "entrypoint": "main.py"})

    def test_parse_rejects_extra_keys_redacted_oversized_and_extension_mismatch(self) -> None:
        base: dict[str, Any] = {
            "reply": "Done.",
            "plan": ["Step 1"],
            "files": [{"path": "app.py", "content": "print(1)\n"}],
            "run": {"language": "python", "entrypoint": "app.py"},
        }
        # Extra top-level key
        bad_extra = dict(base, extra="nope")
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_extra), frozenset())

        # [REDACTED] in file content
        bad_redacted = dict(base, files=[{"path": "app.py", "content": 'TOKEN = "[REDACTED]"\n'}])
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_redacted), frozenset())

        # Oversized single file
        bad_size = dict(base, files=[{"path": "app.py", "content": "a" * 60_001}])
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_size), frozenset())

        # Oversized aggregate writes (>200,000)
        bad_total = dict(
            base,
            files=[{"path": f"f{i}.py", "content": "a" * 55_000} for i in range(4)],
            run=None,
        )
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_total), frozenset())

        # Run extension mismatch
        bad_ext = dict(base, run={"language": "node", "entrypoint": "app.py"})
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_ext), frozenset())

        # Run entrypoint missing from project-after-writes
        bad_missing_ep = dict(base, run={"language": "python", "entrypoint": "ghost.py"})
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_missing_ep), frozenset())

        # Secret filename proposed
        bad_secret = dict(base, files=[{"path": ".env", "content": "A=1\n"}], run=None)
        with self.assertRaises(ValueError):
            coding_agent.parse_coding_response(json.dumps(bad_secret), frozenset())


class CodingAgentExecutionTests(unittest.TestCase):
    def test_no_model_returns_503(self) -> None:
        with self.assertRaises(coding_agent.CodingModelError) as ctx:
            coding_agent.run_coding_turn(
                {"message": "Hello", "history": [], "context_files": [], "all_paths": []},
                None,
            )
        self.assertEqual(ctx.exception.status, 503)
        self.assertEqual(ctx.exception.code, "model_unavailable")

    def test_fallback_runs_only_on_primary_timeout(self) -> None:
        valid_json = json.dumps(
            {
                "reply": "Recovered via fallback.",
                "plan": ["Create app.py"],
                "files": [{"path": "app.py", "content": "print('ok')\n"}],
                "run": {"language": "python", "entrypoint": "app.py"},
            }
        )
        primary = FakeCodingAdapter(error=ModelAdapterError("model_timeout", "timed out"))
        fallback = FakeCodingAdapter(response=valid_json, model_name="fallback-coder-1")
        result = coding_agent.run_coding_turn(
            {"message": "Create app", "history": [], "context_files": [], "all_paths": []},
            primary,
            fallback_adapter=fallback,
        )
        self.assertEqual(result["model"], "fallback-coder-1")
        self.assertEqual(result["model_status"], "completed")
        self.assertEqual(len(fallback.calls), 1)

        # Non-timeout error must NOT invoke fallback
        primary_err = FakeCodingAdapter(error=ModelAdapterError("model_error", "http 500"))
        fallback_unused = FakeCodingAdapter(response=valid_json, model_name="fallback-unused")
        with self.assertRaises(coding_agent.CodingModelError) as ctx:
            coding_agent.run_coding_turn(
                {"message": "Create app", "history": [], "context_files": [], "all_paths": []},
                primary_err,
                fallback_adapter=fallback_unused,
            )
        self.assertEqual(ctx.exception.status, 502)
        self.assertEqual(len(fallback_unused.calls), 0)

    def test_http_route_post_v1_code_no_model_and_success(self) -> None:
        httpd = server.RequestTimeoutHTTPServer(("127.0.0.1", 0), server.Handler)
        port = httpd.server_address[1]
        thread = threading.Thread(target=httpd.serve_forever, daemon=True)
        thread.start()
        try:
            # 1. No model configured -> 503
            with mock.patch.object(server, "PIPELINE", ReviewPipeline()):
                conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
                payload = json.dumps(
                    {"message": "Say hi", "history": [], "context_files": [], "all_paths": []}
                ).encode("utf-8")
                conn.request(
                    "POST",
                    "/v1/code",
                    body=payload,
                    headers={"Content-Type": "application/json", "Content-Length": str(len(payload))},
                )
                resp = conn.getresponse()
                body = json.loads(resp.read().decode("utf-8"))
                conn.close()
                self.assertEqual(resp.status, 503)
                self.assertEqual(body["error"], "model_unavailable")

            # 2. Fake configured model -> 200
            fake = FakeCodingAdapter(
                response=json.dumps(
                    {
                        "reply": "Created main.py.",
                        "plan": ["Create main.py"],
                        "files": [{"path": "main.py", "content": "print('hi')\n"}],
                        "run": {"language": "python", "entrypoint": "main.py"},
                    }
                ),
                model_name="fake-ember",
            )
            fake_pipeline = ReviewPipeline(adapter=fake)  # type: ignore[arg-type]
            with mock.patch.object(server, "PIPELINE", fake_pipeline):
                conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
                payload = json.dumps(
                    {"message": "Create hello script", "history": [], "context_files": [], "all_paths": []}
                ).encode("utf-8")
                conn.request(
                    "POST",
                    "/v1/code",
                    body=payload,
                    headers={"Content-Type": "application/json", "Content-Length": str(len(payload))},
                )
                resp = conn.getresponse()
                body = json.loads(resp.read().decode("utf-8"))
                conn.close()
                self.assertEqual(resp.status, 200)
                self.assertEqual(body["model"], "fake-ember")
                self.assertEqual(body["model_status"], "completed")
                self.assertEqual(body["files"][0]["path"], "main.py")
        finally:
            httpd.shutdown()
            httpd.server_close()
            thread.join(timeout=3.0)

    def test_http_json_null_returns_400_and_oversized_returns_413(self) -> None:
        httpd = server.RequestTimeoutHTTPServer(("127.0.0.1", 0), server.Handler)
        port = httpd.server_address[1]
        thread = threading.Thread(target=httpd.serve_forever, daemon=True)
        thread.start()
        try:
            # JSON null body must return HTTP 400 (never drop the connection) on both endpoints.
            for path, expected_error in (
                ("/v1/analyze", "invalid review job"),
                ("/v1/code", "invalid_coding_request"),
            ):
                with self.subTest(endpoint=path, case="json_null"):
                    conn = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
                    payload = b"null"
                    conn.request(
                        "POST",
                        path,
                        body=payload,
                        headers={"Content-Type": "application/json", "Content-Length": str(len(payload))},
                    )
                    resp = conn.getresponse()
                    body = json.loads(resp.read().decode("utf-8"))
                    conn.close()
                    self.assertEqual(resp.status, 400)
                    self.assertEqual(body["error"], expected_error)

            # Oversized Content-Length still returns HTTP 413 on both endpoints.
            for path, limit in (
                ("/v1/analyze", server.MAX_BODY_BYTES),
                ("/v1/code", coding_agent.MAX_CODING_BODY_BYTES),
            ):
                with self.subTest(endpoint=path, case="payload_too_large"):
                    with socket.create_connection(("127.0.0.1", port), timeout=5) as sock:
                        sock.sendall(
                            (
                                f"POST {path} HTTP/1.1\r\n"
                                "Host: 127.0.0.1\r\n"
                                "Content-Type: application/json\r\n"
                                f"Content-Length: {limit + 1}\r\n"
                                "\r\n"
                            ).encode("ascii")
                        )
                        sock.shutdown(socket.SHUT_WR)
                        raw_resp = b""
                        while True:
                            chunk = sock.recv(4096)
                            if not chunk:
                                break
                            raw_resp += chunk
                    head, _, resp_body = raw_resp.partition(b"\r\n\r\n")
                    status_code = int(head.split(b"\r\n", 1)[0].split()[1])
                    self.assertEqual(status_code, 413)
                    self.assertEqual(json.loads(resp_body.decode("utf-8")), {"error": "request too large"})
        finally:
            httpd.shutdown()
            httpd.server_close()
            thread.join(timeout=3.0)

    def test_adapter_complete_chat_reuses_guards_and_never_leaks_key_or_body(self) -> None:
        cfg = model_adapter.ModelConfig(
            base_url="https://api.example.test/v1",
            model="test-model",
            api_key="sk-secret-do-not-leak",
            timeout_seconds=10.0,
        )
        adapter = model_adapter.EmberModelAdapter(cfg)

        class _FakeResp:
            def __init__(self, data: bytes) -> None:
                self._data = data

            def read(self, n: int = -1) -> bytes:
                return self._data[:n] if n >= 0 else self._data

            def __enter__(self) -> "_FakeResp":
                return self

            def __exit__(self, *args: object) -> None:
                return None

        envelope = json.dumps({"choices": [{"message": {"content": '{"ok":true}'}}]}).encode("utf-8")
        with mock.patch.object(model_adapter, "_urlopen_with_redirect_guard", return_value=_FakeResp(envelope)):
            text = adapter.complete_chat([{"role": "user", "content": "hi"}], max_tokens=128)
        self.assertEqual(text, '{"ok":true}')

        # HTTP 500 must classify as model_error without leaking provider body or bearer token
        http_err = urllib.error.HTTPError(
            "https://api.example.test/v1/chat/completions",
            500,
            "Internal Server Error",
            hdrs=None,  # type: ignore[arg-type]
            fp=io.BytesIO(b"secret provider internals sk-secret-do-not-leak"),
        )
        with mock.patch.object(model_adapter, "_urlopen_with_redirect_guard", side_effect=http_err):
            with self.assertRaises(ModelAdapterError) as ctx:
                adapter.complete_chat([{"role": "user", "content": "hi"}], max_tokens=128)
        self.assertEqual(ctx.exception.code, "model_error")
        self.assertNotIn("sk-secret-do-not-leak", str(ctx.exception))
        self.assertNotIn("provider internals", str(ctx.exception))

        # HTTP 504 classifies as model_timeout
        timeout_err = urllib.error.HTTPError(
            "https://api.example.test/v1/chat/completions",
            504,
            "Gateway Timeout",
            hdrs=None,  # type: ignore[arg-type]
            fp=io.BytesIO(b"upstream timeout"),
        )
        with mock.patch.object(model_adapter, "_urlopen_with_redirect_guard", side_effect=timeout_err):
            with self.assertRaises(ModelAdapterError) as ctx2:
                adapter.complete_chat([{"role": "user", "content": "hi"}], max_tokens=128)
        self.assertEqual(ctx2.exception.code, "model_timeout")


if __name__ == "__main__":
    unittest.main()
