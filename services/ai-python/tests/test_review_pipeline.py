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

    def test_redaction_masks_quoted_authorization_assignments_and_basic_values(self):
        value = '"Authorization": "Basic dXNlcjpwYXNz" Authorization=Basic Zm9vOmJhcg== ordinary authorizationist: visible'
        self.assertEqual(
            redact_sensitive(value),
            '"Authorization": "[REDACTED]" Authorization=[REDACTED] ordinary authorizationist: visible',
        )

    def test_redaction_does_not_consume_following_sensitive_assignments(self):
        cases = (
            (
                "Authorization=Bearer bearer-secret, authToken=token-secret ordinary suffix",
                "Authorization=[REDACTED], authToken=[REDACTED] ordinary suffix",
            ),
            (
                "Authorization=Basic basic-secret authToken=token-secret ordinary suffix",
                "Authorization=[REDACTED] authToken=[REDACTED] ordinary suffix",
            ),
        )
        for value, expected in cases:
            redacted = redact_sensitive(value)
            self.assertEqual(redacted, expected)
            self.assertNotIn("bearer-secret", redacted)
            self.assertNotIn("basic-secret", redacted)
            self.assertNotIn("token-secret", redacted)

    def test_redaction_masks_complete_digest_authorization_values(self):
        value = 'Authorization: Digest username="Mufasa", realm="test", nonce="abc", response="deadbeef"; ordinary text'
        self.assertEqual(redact_sensitive(value), "Authorization: [REDACTED]; ordinary text")

    def test_redaction_masks_quoted_auth_token_diagnostic_assignments(self):
        self.assertEqual(
            redact_sensitive('diagnostic {"authToken": "quoted-secret", "ordinary": "visible"}'),
            'diagnostic {"authToken": [REDACTED], "ordinary": "visible"}',
        )

    def test_standalone_bearer_redaction_masks_opaque_punctuation_value_only(self):
        value = "prefix Bearer abc$%^:opaque/value, trailing prose"

        redacted = redact_sensitive(value)

        self.assertEqual(redacted, "prefix Bearer [REDACTED] trailing prose")
        self.assertNotIn("abc$%^:opaque/value,", redacted)

    def test_bearer_redaction_matches_bearer_like_labels(self):
        self.assertEqual(redact_sensitive("api_bearer $secret"), "api_bearer [REDACTED]")

    def test_invalid_adapter_output_does_not_leak_or_cross_boundary(self):
        class Invalid:
            def review(self, job):
                return [{"title": "missing required fields"}]

        result = ReviewPipeline(Invalid(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["status"], "completed")
        self.assertEqual(result["findings"], [])


    def test_assignment_redaction_handles_values_starting_with_closing_brace(self):
        redacted = redact_sensitive("password=}S3cr3t-Value")
        self.assertEqual(redacted, "password=[REDACTED]")

    def test_assignment_redaction_masks_decoded_escaped_quoted_value(self):
        redacted = redact_sensitive(r'password="a\"decoded-secret"')
        self.assertEqual(redacted, "password=[REDACTED]")

    def test_assignment_redaction_allows_escaped_newlines_and_keeps_following_assignment(self):
        value = "password=\"first\\\nsecond\" token=\"next-secret\""
        self.assertEqual(redact_sensitive(value), "password=[REDACTED] token=[REDACTED]")

    def test_non_string_severity_is_non_retryable_invalid_output(self):
        class Invalid:
            def review(self, job):
                return [{"severity": ["high"], "title": "bad", "validated": True}]

        class BrokenFallback:
            def review(self, job):
                raise RuntimeError("fallback unavailable")

        result = ReviewPipeline(Invalid(), fallback=BrokenFallback(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["status"], "failed")
        self.assertEqual(result["error"]["code"], "adapter_invalid_output")

    def test_nan_timeout_is_rejected(self):
        with self.assertRaises(ValueError):
            PipelineConfig(timeout_seconds=float("nan"))

    def test_worker_base_exception_stays_inside_adapter_boundary(self):
        class Exiting:
            def review(self, job):
                raise SystemExit("provider stopped")

        result = ReviewPipeline(Exiting(), config=PipelineConfig(max_retries=0)).run(JOB)
        self.assertEqual(result["status"], "completed")
        self.assertEqual(result["findings"], [])


if __name__ == "__main__":
    unittest.main()
