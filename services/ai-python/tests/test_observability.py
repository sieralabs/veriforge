import unittest

from observability import Metrics, correlation_id, redact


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

    def test_metrics_snapshot_is_local_and_deterministic(self):
        metrics = Metrics()
        metrics.inc("queue_depth", 2)
        metrics.inc("queue_depth", -1)
        metrics.observe_latency(0.125)
        snapshot = metrics.snapshot()
        self.assertEqual(snapshot["queue_depth"], 1)
        self.assertEqual(snapshot["latency_observations"], [0.125])


if __name__ == "__main__":
    unittest.main()
