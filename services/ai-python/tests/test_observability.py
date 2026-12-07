import unittest

from observability import MAX_LATENCY_OBSERVATIONS, Metrics, correlation_id, redact


class ObservabilityTests(unittest.TestCase):
    def test_correlation_ids_accept_safe_values_and_replace_unsafe_values(self):
        self.assertEqual(correlation_id("operator-42"), "operator-42")
        generated = correlation_id("bad id")
        self.assertTrue(generated.startswith("req-"))
        self.assertLessEqual(len(generated), 128)

    def test_redaction_is_recursive_and_does_not_modify_input(self):
        value = {"token": "secret", "nested": [{"password": "pw"}], "message": "Bearer abc"}
        redacted = redact(value)
        self.assertEqual(value["token"], "secret")
        self.assertEqual(redacted["token"], "[REDACTED]")
        self.assertEqual(redacted["nested"][0]["password"], "[REDACTED]")
        self.assertEqual(redacted["message"], "Bearer [REDACTED]")

    def test_diagnostic_assignment_redaction_masks_quoted_credentials(self):
        self.assertEqual(redact('message={"token":"secret"}'), 'message={"token":[REDACTED]}')
        self.assertEqual(redact("password=secret"), "password=[REDACTED]")

    def test_bearer_redaction_masks_non_token_alphabet_values(self):
        self.assertEqual(redact("Bearer abc$%^:opaque/value"), "Bearer [REDACTED]")

    def test_bearer_redaction_is_independent_of_authorization_header_masking(self):
        self.assertEqual(redact("diagnostic Bearer abc$%^:opaque/value"), "diagnostic Bearer [REDACTED]")

    def test_bearer_redaction_preserves_whitespace_and_following_prose(self):
        value = "before Bearer $secret, after prose\nnext=visible"
        self.assertEqual(redact(value), "before Bearer [REDACTED] after prose\nnext=visible")

    def test_assignment_redaction_decodes_escaped_quote_and_newline_boundaries(self):
        value = r'password="a\"decoded-secret\nline" token=keep ordinary prose'
        self.assertEqual(redact(value), "password=[REDACTED] token=[REDACTED] ordinary prose")

    def test_structured_access_keys_and_quoted_authorization_are_redacted(self):
        self.assertEqual(
            redact({"access_key": "secret", "access-key": "secret-2", "message": 'Authorization: "Bearer secret"'}),
            {"access_key": "[REDACTED]", "access-key": "[REDACTED]", "message": 'Authorization: "[REDACTED]"'},
        )

    def test_authorization_assignments_mask_quoted_keys_and_basic_values(self):
        value = '"Authorization": "Basic dXNlcjpwYXNz" Authorization=Basic Zm9vOmJhcg== ordinary authorizationist: visible'
        self.assertEqual(
            redact(value),
            '"Authorization": "[REDACTED]" Authorization=[REDACTED] ordinary authorizationist: visible',
        )

    def test_digest_authorization_masks_all_comma_separated_fields_and_preserves_boundary(self):
        value = (
            'Authorization: Digest username="Mufasa", realm="test", nonce="abc", '
            'uri="/dir", response="deadbeef", token="follow-secret"; ordinary text'
        )
        self.assertEqual(redact(value), "Authorization: [REDACTED]; ordinary text")

    def test_authorization_does_not_consume_following_sensitive_assignments(self):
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
            redacted = redact(value)
            self.assertEqual(redacted, expected)
            self.assertNotIn("bearer-secret", redacted)
            self.assertNotIn("basic-secret", redacted)
            self.assertNotIn("token-secret", redacted)

    def test_quoted_auth_token_assignment_is_redacted_without_hiding_ordinary_text(self):
        self.assertEqual(
            redact('diagnostic {"authToken": "quoted-secret", "ordinary": "visible"}'),
            'diagnostic {"authToken": [REDACTED], "ordinary": "visible"}',
        )

    def test_metrics_snapshot_is_local_and_deterministic(self):
        metrics = Metrics()
        metrics.inc("queue_depth", 2)
        metrics.inc("queue_depth", -1)
        metrics.observe_latency(0.125)
        snapshot = metrics.snapshot()
        self.assertEqual(snapshot["queue_depth"], 1)
        self.assertEqual(snapshot["latency_observations"], [0.125])

    def test_latency_observations_are_bounded_to_newest_values(self):
        metrics = Metrics()
        for value in range(MAX_LATENCY_OBSERVATIONS + 3):
            metrics.observe_latency(value)
        observations = metrics.snapshot()["latency_observations"]
        self.assertEqual(len(observations), MAX_LATENCY_OBSERVATIONS)
        self.assertEqual(observations[0], 3)
        self.assertEqual(observations[-1], MAX_LATENCY_OBSERVATIONS + 2)


if __name__ == "__main__":
    unittest.main()
