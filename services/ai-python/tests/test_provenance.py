import copy
import json
import unittest

from veriforge_provenance import (
    ProvenanceError,
    ProvenanceRecord,
    ValidationResult,
    from_dict,
    sha256_digest,
    verify,
)


class ProvenanceTests(unittest.TestCase):
    def make_record(self):
        return ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567",
            tool="veriforge-review",
            tool_version="0.1.0",
            command="veriforge review --repo org/repo --token=super-secret",
            environment={
                "runner": "sandbox",
                "CI_TOKEN": "environment-secret",
                "nested": {"safe": "value", "password": "hidden"},
            },
            output={"findings": [], "message": "clean"},
            reproducer="git checkout 0123456 && veriforge review --api-key=secret",
            validation=ValidationResult(patch="not_applicable", tests="passed", details="unit tests passed"),
            artifact=b"review-artifact",
            validator_decision="accepted",
        )

    def test_record_is_versioned_canonical_and_self_verifying(self):
        record = self.make_record()
        self.assertEqual(record.version, "veriforge.provenance/v1")
        self.assertTrue(verify(record))
        self.assertTrue(verify(record.as_dict()))
        self.assertEqual(record.as_dict(), from_dict(record.as_dict()).as_dict())
        self.assertEqual(record.to_json(), record.to_json())

    def test_creation_redacts_commands_environment_and_nested_values(self):
        record = self.make_record()
        decoded = json.loads(record.to_json())
        self.assertEqual(decoded, record.as_dict())
        self.assertEqual(decoded["command"], "veriforge review --repo org/repo --token=[REDACTED]")
        self.assertEqual(decoded["environment"], {
            "runner": "sandbox",
            "CI_TOKEN": "[REDACTED]",
            "nested": {"safe": "value", "password": "[REDACTED]"},
        })
        self.assertEqual(decoded["reproducer"], "git checkout 0123456 && veriforge review --api-key=[REDACTED]")

    def test_creation_redacts_credential_options_and_escaped_quoted_values(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command='review --token super-secret OPENAI_API_KEY=api-secret AWS_SECRET_ACCESS_KEY=aws-secret',
            environment={}, output={}, reproducer='review --password="a\\"secret"suffix',
            validation=ValidationResult("not_applicable", "not_run", details='password="a\\"secret"suffix'),
            artifact=b"x", validator_decision="inconclusive",
        )
        rendered = record.to_json()
        for secret in ("super-secret", "api-secret", "aws-secret", 'secret"suffix'):
            self.assertNotIn(secret, rendered)
        self.assertIn("--token [REDACTED]", rendered)

    def test_redaction_masks_bearers_outside_token_alphabet_and_decoded_escaped_values(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command=r'Bearer abc$%^:opaque/value password="a\"decoded-secret"',
            environment={}, output={}, reproducer="run",
            validation=ValidationResult("not_applicable", "not_run", details=r'password="a\"decoded-secret"'), artifact=b"x",
            validator_decision="inconclusive",
        )
        decoded = json.loads(record.to_json())
        self.assertEqual(decoded["command"], "Bearer [REDACTED] password=[REDACTED]")
        self.assertEqual(decoded["validation"]["details"], "password=[REDACTED]")
        self.assertNotIn("abc$%^:opaque/value", decoded["command"])
        self.assertNotIn("decoded-secret", decoded["validation"]["details"])

    def test_redaction_masks_escaped_newlines_without_consuming_following_assignment(self):
        details = "password=\"first\\\nsecond\" token=\"next-secret\""
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command="run", environment={}, output={}, reproducer="run",
            validation=ValidationResult("not_applicable", "not_run", details=details), artifact=b"x",
            validator_decision="inconclusive",
        )
        self.assertEqual(record.validation.details, "password=[REDACTED] token=[REDACTED]")

    def test_redaction_masks_comma_containing_command_credentials_and_preserves_auth_quotes(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command='run --token=,secret,with,commas Authorization: "Bearer quoted-secret" next=visible',
            environment={"access_key": "structured-secret", "access-key": "another-secret"}, output={},
            reproducer="run", validation=ValidationResult("not_applicable", "not_run"), artifact=b"x",
            validator_decision="inconclusive",
        )
        decoded = json.loads(record.to_json())
        self.assertEqual(decoded["command"], 'run --token=[REDACTED] Authorization: "[REDACTED]" next=visible')
        self.assertEqual(decoded["environment"]["access_key"], "[REDACTED]")
        self.assertEqual(decoded["environment"]["access-key"], "[REDACTED]")

    def test_redaction_masks_quoted_authorization_assignments_without_overmatching(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command='"Authorization": "Basic dXNlcjpwYXNz" Authorization=Basic Zm9vOmJhcg== ordinary authorizationist: visible',
            environment={}, output={}, reproducer="run", validation=ValidationResult("not_applicable", "not_run"),
            artifact=b"x", validator_decision="inconclusive",
        )
        self.assertEqual(
            record.command,
            '"Authorization": "[REDACTED]" Authorization=[REDACTED] ordinary authorizationist: visible',
        )

    def test_redaction_masks_complete_digest_authorization_and_preserves_following_text(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command=(
                'Authorization: Digest username="Mufasa", realm="test", nonce="abc", '
                'uri="/dir", response="deadbeef", token="follow-secret"; ordinary text'
            ),
            environment={}, output={}, reproducer="run", validation=ValidationResult("not_applicable", "not_run"),
            artifact=b"x", validator_decision="inconclusive",
        )
        self.assertEqual(record.command, "Authorization: [REDACTED]; ordinary text")

    def test_redaction_masks_quoted_auth_token_diagnostics(self):
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command='diagnostic {"authToken": "quoted-secret", "ordinary": "visible"}',
            environment={}, output={}, reproducer="run", validation=ValidationResult("not_applicable", "not_run"),
            artifact=b"x", validator_decision="inconclusive",
        )
        self.assertEqual(record.command, 'diagnostic {"authToken": [REDACTED], "ordinary": "visible"}')

    def test_redaction_preserves_evidence_reference_identity_in_structured_output(self):
        evidence_ref = "Bearer ev$%^/id"
        output = {"evidence_refs": [evidence_ref]}
        record = ProvenanceRecord.create(
            commit_sha="0123456789abcdef0123456789abcdef01234567", tool="tool", tool_version="1",
            command="run", environment={}, output=output, reproducer="run",
            validation=ValidationResult("not_applicable", "not_run"), artifact=b"x",
            validator_decision="inconclusive",
        )
        self.assertEqual(record.output_digest, sha256_digest(output))
        self.assertTrue(verify(record))

    def test_deeply_nested_records_fail_closed(self):
        record = self.make_record().as_dict()
        nested = value = {}
        for _ in range(1100):
            value["nested"] = {}
            value = value["nested"]
        record["environment"] = nested
        self.assertFalse(verify(record))

    def test_any_field_tampering_is_rejected(self):
        original = self.make_record().as_dict()
        for field, replacement in (
            ("commit_sha", "fedcba987654321fedcba987654321fedcba98"),
            ("command", "different command"),
            ("validator_decision", "rejected"),
            ("output_digest", {"algorithm": "sha256", "digest": "0" * 64}),
            ("artifact_checksum", {"algorithm": "sha256", "digest": "f" * 64}),
        ):
            tampered = copy.deepcopy(original)
            tampered[field] = replacement
            self.assertFalse(verify(tampered), field)

    def test_unknown_or_missing_fields_fail_closed(self):
        original = self.make_record().as_dict()
        unknown = copy.deepcopy(original)
        unknown["extra"] = "not covered by v1"
        self.assertFalse(verify(unknown))
        missing = copy.deepcopy(original)
        del missing["reproducer"]
        self.assertFalse(verify(missing))
        with self.assertRaises(ProvenanceError):
            from_dict(unknown)

    def test_invalid_digest_and_decision_cannot_construct_record(self):
        with self.assertRaises(ProvenanceError):
            ProvenanceRecord(
                commit_sha="0123456", tool="tool", tool_version="1", command="run", environment={},
                output_digest="not-a-digest", reproducer="reproduce", validation=ValidationResult("not_applicable", "not_run"),
                artifact_checksum="0" * 64, validator_decision="accepted", record_digest="0" * 64,
            )
        with self.assertRaises(ProvenanceError):
            ValidationResult("applied", "passed", details=123)

    def test_artifact_and_output_digests_are_bound_to_bytes_and_canonical_json(self):
        record = self.make_record()
        self.assertEqual(record.artifact_checksum, sha256_digest(b"review-artifact"))
        self.assertEqual(record.output_digest, sha256_digest({"message": "clean", "findings": []}))


    def test_redact_handles_adjacent_and_triple_quoted_credentials_in_linear_time(self):
        import time
        from veriforge_provenance.record import redact

        self.assertNotIn("real_secret", redact('password=""real_secret'))
        self.assertNotIn("part2", redact('password="part1""part2"'))
        self.assertNotIn("multiline_tok", redact('token="""line1\nmultiline_tok"""'))
        self.assertNotIn("opt_secret", redact('--token ""opt_secret'))
        self.assertNotIn("opt_part2", redact('--password="a""opt_part2"'))

        pathological = "secret_" * 8000
        started = time.monotonic()
        self.assertEqual(redact(pathological), pathological)
        self.assertLess(time.monotonic() - started, 1.0)


if __name__ == "__main__":
    unittest.main()
