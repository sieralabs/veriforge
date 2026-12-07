"""Contract regression tests that require no external schema package."""

import json
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


class ContractTests(unittest.TestCase):
    def load(self, filename: str) -> dict:
        with (ROOT / "contracts" / filename).open(encoding="utf-8") as stream:
            return json.load(stream)

    def test_review_job_contract_is_closed_and_has_expected_constraints(self):
        schema = self.load("review-job.schema.json")
        self.assertEqual(schema["type"], "object")
        self.assertEqual(
            set(schema["required"]), {"job_id", "repository", "commit_sha", "mode"}
        )
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(schema["properties"]["mode"]["enum"], ["review", "security", "qa"])
        self.assertEqual(schema["properties"]["pull_request"]["minimum"], 1)
        self.assertEqual(schema["properties"]["commit_sha"]["minLength"], 7)

    def test_review_result_contract_is_closed_and_has_expected_statuses(self):
        schema = self.load("review-result.schema.json")
        self.assertEqual(schema["type"], "object")
        self.assertEqual(set(schema["required"]), {"job_id", "status", "findings"})
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(
            schema["properties"]["status"]["enum"],
            ["queued", "running", "completed", "failed", "cancelled"],
        )
        finding = schema["properties"]["findings"]["items"]
        self.assertFalse(finding["additionalProperties"])
        self.assertEqual(
            set(finding["required"]), {"severity", "title", "validated"}
        )

    def test_sandbox_result_contract_is_closed_and_bounded(self):
        schema = self.load("sandbox-result.schema.json")
        self.assertEqual(schema["type"], "object")
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(
            set(schema["required"]),
            {"commit", "exit_code", "timed_out", "stdout", "stderr", "artifacts"},
        )
        self.assertEqual(schema["properties"]["artifacts"]["maxItems"], 16)
        self.assertEqual(
            schema["properties"]["artifacts"]["items"]["properties"]["size_bytes"]["maximum"],
            4194304,
        )


if __name__ == "__main__":
    unittest.main()
