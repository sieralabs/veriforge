import io
import json
import unittest
import urllib.error
from unittest import mock

from model_adapter import (
    EmberModelAdapter,
    ModelAdapterError,
    ModelConfig,
    build_adapter_from_env,
)


JOB = {
    "job_id": "job-1",
    "repository": "org/repo",
    "commit_sha": "abcdef1",
    "mode": "review",
    "contents": [{"path": "app.py", "content": "import os\nos.system('ls')\n"}],
}

ENVELOPE = {
    "choices": [
        {
            "message": {
                "content": json.dumps(
                    {
                        "findings": [
                            {
                                "severity": "high",
                                "file": "app.py",
                                "line": 2,
                                "title": "Command injection via os.system",
                                "evidence": "os.system('ls')",
                            }
                        ]
                    }
                )
            }
        }
    ]
}


class FakeResponse:
    def __init__(self, payload):
        self._payload = json.dumps(payload).encode("utf-8")

    def read(self, size=-1):
        data = self._payload if size < 0 else self._payload[:size]
        return data

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def adapter_with(captured, payload=ENVELOPE):
    def fake_urlopen(request, timeout=None):
        captured.append(request)
        return FakeResponse(payload)

    return fake_urlopen


class ModelAdapterTests(unittest.TestCase):
    def test_disabled_without_api_key(self):
        self.assertIsNone(build_adapter_from_env({}))
        with self.assertRaises(ValueError):
            EmberModelAdapter(ModelConfig(api_key=""))

    def test_no_contents_returns_empty_without_http(self):
        captured = []
        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with mock.patch("model_adapter.urllib.request.urlopen", adapter_with(captured)):
            self.assertEqual(adapter.review({**JOB, "contents": []}), [])
        self.assertEqual(captured, [])

    def test_review_returns_contract_findings_unvalidated(self):
        captured = []
        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with mock.patch("model_adapter.urllib.request.urlopen", adapter_with(captured)):
            findings = adapter.review(JOB)
        self.assertEqual(len(findings), 1)
        self.assertEqual(findings[0]["severity"], "high")
        self.assertEqual(findings[0]["file"], "app.py")
        self.assertEqual(findings[0]["line"], 2)
        self.assertFalse(findings[0]["validated"])
        request = captured[0]
        self.assertEqual(request.full_url, "https://api.meta.ai/v1/chat/completions")
        body = json.loads(request.data.decode("utf-8"))
        self.assertEqual(body["model"], "muse-ember-1.1")
        self.assertIn("untrusted", body["messages"][1]["content"])
        self.assertNotIn("test-key", json.dumps(body))

    def test_custom_base_url_and_model(self):
        captured = []
        config = ModelConfig(base_url="https://example.test/v1/", model="other-1", api_key="k")
        adapter = EmberModelAdapter(config)
        with mock.patch("model_adapter.urllib.request.urlopen", adapter_with(captured)):
            adapter.review(JOB)
        self.assertEqual(captured[0].full_url, "https://example.test/v1/chat/completions")
        self.assertEqual(json.loads(captured[0].data.decode("utf-8"))["model"], "other-1")

    def test_invalid_model_json_is_not_retryable(self):
        bad = {"choices": [{"message": {"content": "not json"}}]}
        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with mock.patch("model_adapter.urllib.request.urlopen", adapter_with([], bad)):
            with self.assertRaises(ModelAdapterError) as ctx:
                adapter.review(JOB)
        self.assertFalse(ctx.exception.retryable)

    def test_finding_for_unknown_file_is_rejected(self):
        bad = {
            "choices": [
                {
                    "message": {
                        "content": json.dumps(
                            {
                                "findings": [
                                    {
                                        "severity": "low",
                                        "file": "other.py",
                                        "line": 1,
                                        "title": "Nope",
                                        "evidence": "x",
                                    }
                                ]
                            }
                        )
                    }
                }
            ]
        }
        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with mock.patch("model_adapter.urllib.request.urlopen", adapter_with([], bad)):
            with self.assertRaises(ModelAdapterError):
                adapter.review(JOB)

    def test_http_error_is_retryable(self):
        def failing(request, timeout=None):
            raise urllib.error.HTTPError(request.full_url, 500, "boom", {}, io.BytesIO(b""))

        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with mock.patch("model_adapter.urllib.request.urlopen", failing):
            with self.assertRaises(ModelAdapterError) as ctx:
                adapter.review(JOB)
        self.assertTrue(ctx.exception.retryable)

    def test_oversized_contents_are_rejected(self):
        big = {**JOB, "contents": [{"path": "a.py", "content": "x" * 50_001}]}
        adapter = EmberModelAdapter(ModelConfig(api_key="test-key"))
        with self.assertRaises(ModelAdapterError) as ctx:
            adapter.review(big)
        self.assertFalse(ctx.exception.retryable)


if __name__ == "__main__":
    unittest.main()
