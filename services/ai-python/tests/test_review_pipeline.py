import time
import unittest

from review_pipeline import (
    ModelAdapterError,
    PipelineConfig,
    ReviewPipeline,
    redact_sensitive,
)


JOB = {"job_id": "job-1", "repository": "org/repo", "commit_sha": "abcdef1", "mode": "review"}


class CountingAdapter:
    def __init__(self, failures=0, error=None):
        self.calls = 0
        self.failures = failures
        self.error = error

    def review(self, job):
        self.calls += 1
        if self.calls <= self.failures:
            raise ModelAdapterError("temporary", self.error or "temporary provider failure")
        return [{"severity": "low", "title": "Checked", "validated": True}]


class ReviewPipelineTests(unittest.TestCase):
    def test_success_is_review_result_contract_compatible(self):
        result = ReviewPipeline(CountingAdapter()).run(JOB)
        self.assertEqual(result["status"], "completed")
        self.assertEqual(result["findings"][0]["validated"], True)

    def test_retry_is_bounded_and_succeeds(self):
        adapter = CountingAdapter(failures=2)
        result = ReviewPipeline(adapter, config=PipelineConfig(max_retries=2)).run(JOB)
        self.assertEqual(adapter.calls, 3)
        self.assertEqual(result["status"], "completed")

    def test_retry_failure_uses_deterministic_fallback(self):
        adapter = CountingAdapter(failures=9)
        result = ReviewPipeline(adapter, config=PipelineConfig(max_retries=1)).run(JOB)
        self.assertEqual(adapter.calls, 2)
        self.assertEqual(result, {"job_id": "job-1", "status": "completed", "findings": []})

    def test_timeout_is_bounded_and_falls_back(self):
        class Slow:
            def review(self, job):
                time.sleep(0.2)
                return []

        started = time.monotonic()
        result = ReviewPipeline(Slow(), config=PipelineConfig(timeout_seconds=0.01, max_retries=0)).run(JOB)
        self.assertLess(time.monotonic() - started, 0.15)
        self.assertEqual(result["findings"], [])

    def test_fallback_failure_is_structured_and_secret_free(self):
        class Broken:
            def review(self, job):
                raise ModelAdapterError("token=super-secret", "token=super-secret")

        class BrokenFallback:
            def review(self, job):
                raise RuntimeError("credential=other-secret")

        result = ReviewPipeline(Broken(), fallback=BrokenFallback(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["status"], "failed")
        self.assertEqual(set(result["error"]), {"code", "message", "retryable"})
        self.assertNotIn("super-secret", str(result))
        self.assertNotIn("other-secret", str(result))
        self.assertEqual(result["error"]["code"], "token=[REDACTED]")

    def test_normal_adapter_error_code_is_preserved(self):
        class Broken:
            def review(self, job):
                raise ModelAdapterError("adapter_timeout", "provider timed out")

        class BrokenFallback:
            def review(self, job):
                raise RuntimeError("fallback unavailable")

        result = ReviewPipeline(Broken(), fallback=BrokenFallback(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["error"]["code"], "adapter_timeout")

    def test_redaction_masks_sensitive_keys_bearers_and_assignments(self):
        value = {
            "api_token": "secret-value",
            "evidence": (
                "Authorization: Bearer abc.def token=xyz credential=cred "
                "password=plain DB_PASSWORD=db-secret DB__PASSWD=passwd-secret DB_TOKEN=token-secret"
            ),
            "safe": "visible",
        }
        redacted = redact_sensitive(value)
        self.assertEqual(redacted["api_token"], "[REDACTED]")
        self.assertNotIn("abc.def", redacted["evidence"])
        self.assertNotIn("xyz", redacted["evidence"])
        self.assertNotIn("credential=cred", redacted["evidence"])
        self.assertNotIn("plain", redacted["evidence"])
        self.assertNotIn("db-secret", redacted["evidence"])
        self.assertNotIn("passwd-secret", redacted["evidence"])
        self.assertNotIn("token-secret", redacted["evidence"])
        self.assertIn("password=[REDACTED]", redacted["evidence"])
        self.assertIn("DB_PASSWORD=[REDACTED]", redacted["evidence"])
        self.assertIn("DB__PASSWD=[REDACTED]", redacted["evidence"])
        self.assertIn("DB_TOKEN=[REDACTED]", redacted["evidence"])
        self.assertEqual(redacted["safe"], "visible")

    def test_invalid_adapter_output_does_not_leak_or_cross_boundary(self):
        class Invalid:
            def review(self, job):
                return [{"title": "missing required fields"}]

        result = ReviewPipeline(Invalid(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["status"], "completed")
        self.assertEqual(result["findings"], [])


if __name__ == "__main__":
    unittest.main()
