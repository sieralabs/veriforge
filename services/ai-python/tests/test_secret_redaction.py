"""Comprehensive secret redaction: plain literals masked, traps preserved.

All credential-shaped fixtures are synthetic and assembled from parts so
no real-looking secret is committed.
"""

import unittest

import coding_agent
from model_adapter import _build_messages
from observability import redact as redact_log
from review_pipeline import redact_sensitive
from secret_redaction import is_placeholder_value, redact_comprehensive
from veriforge_provenance.record import redact as redact_provenance

FAKE_OPENAI = "sk-" + "proj-" + "A" * 32
FAKE_ANTHROPIC = "sk-" + "ant-api03-" + "B" * 32
FAKE_GITHUB = "gh" + "p_" + "C" * 36
FAKE_GITHUB_PAT = "github" + "_pat_" + "D" * 40
FAKE_GITLAB = "gl" + "pat-" + "E" * 24
FAKE_SLACK = "xo" + "xb-" + "1234567890-" + "F" * 16
FAKE_AWS = "AK" + "IA" + "1234567890ABCDEF"
FAKE_GOOGLE = "AI" + "za" + "G" * 35
FAKE_STRIPE = "sk" + "_live_" + "H" * 24
FAKE_JWT = (
    "eyJ" + "hbGciOiJIUzI1NiJ9" + "." + "eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0"
    + "." + "signaturePart1234567890"
)
HIGH_ENTROPY = "aB3dF6hJ9kL2mN5pQ8rS1tV4wX7yZ0"


class KnownFormatTests(unittest.TestCase):
    def test_known_tokens_masked_anywhere(self):
        for fake in (
            FAKE_OPENAI,
            FAKE_ANTHROPIC,
            FAKE_GITHUB,
            FAKE_GITHUB_PAT,
            FAKE_GITLAB,
            FAKE_SLACK,
            FAKE_AWS,
            FAKE_GOOGLE,
            FAKE_STRIPE,
            FAKE_JWT,
        ):
            for template in ('const x = "{}";', "connect(\"{}\")", "note: {} end", "x = [\"{}\"]"):
                redacted = redact_sensitive(template.format(fake))
                self.assertNotIn(fake, redacted, template)
                self.assertIn("[REDACTED]", redacted, template)

    def test_pem_block_masked_with_line_numbers_preserved(self):
        value = (
            "-----BEGIN PRIVATE KEY-----\n"
            "MIIBfakebodyline\n"
            "-----END PRIVATE KEY-----\n"
            "print('after')\n"
        )
        redacted = redact_sensitive(value)
        self.assertNotIn("MIIBfakebodyline", redacted)
        self.assertEqual(len(redacted.splitlines()), len(value.splitlines()))
        self.assertEqual(redacted.splitlines()[-1], "print('after')")

    def test_url_password_masked_but_url_visible(self):
        redacted = redact_sensitive(
            'url = "postgres://appuser:FakePass123@db.internal:5432/app"'
        )
        self.assertNotIn("FakePass123", redacted)
        self.assertIn("postgres://appuser:[REDACTED]@db.internal:5432/app", redacted)


class PlainLiteralTests(unittest.TestCase):
    def test_readme_example_literal_masked(self):
        self.assertEqual(
            redact_sensitive('const x = "s3cr3tvalue";'),
            'const x = "[REDACTED]";',
        )

    def test_high_entropy_literal_masked_under_innocuous_names(self):
        for template in (
            'cfg = "{}"',
            'data = ["{}"]',
            'send("{}")',
            "value = '{}'",
            "const item = `{}`;",
        ):
            redacted = redact_sensitive(template.format(HIGH_ENTROPY))
            self.assertNotIn(HIGH_ENTROPY, redacted, template)

    def test_unquoted_high_entropy_token_masked(self):
        redacted = redact_sensitive(f"note = {HIGH_ENTROPY} end")
        self.assertNotIn(HIGH_ENTROPY, redacted)

    def test_auth_context_literal_masked(self):
        self.assertNotIn("FakePass123", redact_sensitive('login("FakePass123")'))
        self.assertNotIn("FakePass123", redact_sensitive('connect(password="FakePass123")'))

    def test_generic_assignment_random_literal_masked(self):
        self.assertNotIn("x9K2mQ7pL4wR8", redact_sensitive('const x = "x9K2mQ7pL4wR8";'))

    def test_ordinary_literals_preserved(self):
        for value in (
            'label = "Dashboard2026"',
            'region = "us-east-1"',
            'cls = "btn-primary-500"',
            'sha = "0123456789abcdef0123456789abcdef01234567"',
            'id = "550e8400-e29b-41d4-a716-446655440000"',
            'path = "src/components/DashboardOverview.tsx"',
            'message = "hello world from the dashboard"',
            'kind = "secret-leak"',
            'version = "1.2.3"',
            'color = "#111827"',
            'host = "api.example.org"',
        ):
            self.assertEqual(redact_sensitive(value), value, value)


class TrapPreservationTests(unittest.TestCase):
    def test_env_lookup_traps_preserved(self):
        for value in (
            'password = os.environ["DB_PASSWORD"]',
            'api_key = os.getenv("API_KEY")',
            "token = process.env.API_TOKEN",
            'secret = process.env["APP_SECRET"]',
            'password = os.environ.get("DB_PASSWORD")',
            "api_key = ${API_KEY}",
            "password = settings.db_password",
            "token = config.api_token",
        ):
            self.assertEqual(redact_sensitive(value), value, value)

    def test_placeholder_traps_preserved(self):
        for value in (
            'api_key = "your-api-key-here"',
            'password = "changeme"',
            'token = "<insert-token>"',
            'secret = "replace-with-a-generated-secret"',
            'api_key = "sk-your-api-key-here"',
            'password = ""',
            "password = None",
        ):
            self.assertEqual(redact_sensitive(value), value, value)
            self.assertTrue(is_placeholder_value(value.split("=", 1)[1].strip().strip("\"'")) or "None" in value or '""' in value)

    def test_env_fallback_literal_still_masked(self):
        redacted = redact_sensitive(
            'api_key = os.getenv("API_KEY", "dev-secret-12345")'
        )
        self.assertIn('os.getenv("API_KEY"', redacted)
        self.assertNotIn("dev-secret-12345", redacted)

        redacted = redact_sensitive(
            'token = process.env.API_TOKEN || "aB3dF6hJ9kL2mN5pQ8rS1tV4"'
        )
        self.assertIn("process.env.API_TOKEN", redacted)
        self.assertNotIn("aB3dF6hJ9kL2mN5pQ8rS1tV4", redacted)

    def test_weak_literal_under_sensitive_name_still_masked(self):
        self.assertEqual(redact_sensitive("password = secret"), "password = [REDACTED]")
        self.assertNotIn("hunter2", redact_sensitive('password = "hunter2"'))


class ProviderBoundPathTests(unittest.TestCase):
    def test_review_prompt_never_contains_plain_literal_secret(self):
        job = {
            "job_id": "job-1",
            "repository": "org/repo",
            "commit_sha": "abcdef1",
            "mode": "review",
        }
        contents = [
            {
                "path": "app.py",
                "content": (
                    f'cfg = "{HIGH_ENTROPY}"\n'
                    f'connect("{FAKE_OPENAI}")\n'
                    'password = os.environ["DB_PASSWORD"]\n'
                    'api_key = "your-api-key-here"\n'
                    'label = "Dashboard2026"\n'
                ),
            }
        ]
        prompt = _build_messages(job, contents)[1]["content"]
        self.assertNotIn(HIGH_ENTROPY, prompt)
        self.assertNotIn(FAKE_OPENAI, prompt)
        self.assertIn('os.environ["DB_PASSWORD"]', prompt)
        self.assertIn("your-api-key-here", prompt)
        self.assertIn("Dashboard2026", prompt)

    def test_coding_agent_prompt_redacts_plain_literal(self):
        req = coding_agent.validate_coding_request(
            {
                "message": f"fix loader, current value is {HIGH_ENTROPY}",
                "history": [{"role": "user", "content": f'cfg = "{HIGH_ENTROPY}"'}],
                "context_files": [
                    {"path": "cfg.py", "content": f'x = "{FAKE_GITHUB}"\n'}
                ],
                "all_paths": ["cfg.py"],
            }
        )
        prompt = coding_agent.build_coding_messages(req)[1]["content"]
        self.assertNotIn(HIGH_ENTROPY, prompt)
        self.assertNotIn(FAKE_GITHUB, prompt)

    def test_finding_evidence_and_logs_and_provenance_redacted(self):
        finding = {
            "severity": "high",
            "title": f"hardcoded {FAKE_STRIPE}",
            "evidence": f'cfg = "{HIGH_ENTROPY}"',
            "validated": True,
        }
        redacted = redact_sensitive(finding)
        self.assertNotIn(FAKE_STRIPE, str(redacted))
        self.assertNotIn(HIGH_ENTROPY, str(redacted))

        self.assertNotIn(FAKE_GITHUB, str(redact_log({"message": f"leaked {FAKE_GITHUB}"})))
        self.assertNotIn(HIGH_ENTROPY, str(redact_log(f'cfg = "{HIGH_ENTROPY}"')))
        self.assertNotIn(FAKE_AWS, str(redact_provenance(f"run --key {FAKE_AWS}")))
        self.assertNotIn(HIGH_ENTROPY, redact_comprehensive(f'x = "{HIGH_ENTROPY}"'))



class ReviewRegressionTests(unittest.TestCase):
    def test_camel_case_sensitive_keys_masked(self):
        self.assertNotIn(
            "correct horse battery",
            redact_sensitive('clientSecret = "correct horse battery"'),
        )
        self.assertNotIn(
            "low entropy value",
            redact_sensitive('accessToken = "low entropy value"'),
        )
        self.assertEqual(
            redact_sensitive('tokenizer = "visible value here"'),
            'tokenizer = "visible value here"',
        )

    def test_env_fallback_passphrase_masked_placeholder_preserved(self):
        redacted = redact_sensitive('cfg = os.getenv("API_KEY", "correct horse battery")')
        self.assertIn('os.getenv("API_KEY"', redacted)
        self.assertNotIn("correct horse battery", redacted)
        self.assertIn(
            "your-api-key-here",
            redact_sensitive('cfg = os.getenv("API_KEY", "your-api-key-here")'),
        )

    def test_unquoted_token_after_equals_masked(self):
        self.assertNotIn(HIGH_ENTROPY, redact_sensitive(f"x = {HIGH_ENTROPY}"))



class CodeRabbitRegressionTests(unittest.TestCase):
    def test_placeholder_prefix_does_not_exempt_real_secret(self):
        self.assertNotIn("RealSecret123", redact_sensitive('password = "test-RealSecret123"'))
        self.assertIn("test-api-key", redact_sensitive('password = "test-api-key"'))

    def test_env_name_and_header_name_labels_preserved(self):
        self.assertIn(
            "DATABASE_PASSWORD_2026",
            redact_sensitive('cfg = os.environ.get("DATABASE_PASSWORD_2026")'),
        )
        self.assertIn(
            "Content-Type",
            redact_sensitive('x = response.headers.get("Content-Type")'),
        )

    def test_completed_env_call_and_triple_quote_fallback_masked(self):
        self.assertNotIn(
            "correct horse battery",
            redact_sensitive('cfg = os.getenv("VALUE") or "correct horse battery"'),
        )
        self.assertNotIn(
            "correct horse battery",
            redact_sensitive('cfg = os.getenv("API_KEY", """correct horse battery""")'),
        )

    def test_string_prefix_and_key_suffix(self):
        self.assertNotIn("s3cr3tvalue", redact_sensitive('x = r"s3cr3tvalue"'))
        self.assertNotIn(
            "correct horse battery",
            redact_sensitive('encryption_key = "correct horse battery"'),
        )


if __name__ == "__main__":
    unittest.main()
