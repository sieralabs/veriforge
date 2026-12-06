"""Instance-level contract tests backed by the published JSON Schemas."""

from __future__ import annotations

import json
import unittest
from pathlib import Path

from tests.contract_validator import is_valid, validate_instance

ROOT = Path(__file__).resolve().parent


class ContractFixtureTests(unittest.TestCase):
    def assert_fixture_directory(self, schema: str, relative: str, expected: bool) -> None:
        directory = ROOT / "fixtures" / relative
        paths = sorted(directory.glob("*.json"))
        self.assertTrue(paths, f"no fixtures found in {directory}")
        for path in paths:
            with self.subTest(fixture=str(path)):
                payload = json.loads(path.read_text(encoding="utf-8"))
                instances = payload if isinstance(payload, list) else [payload]
                for index, instance in enumerate(instances):
                    with self.subTest(index=index):
                        self.assertEqual(is_valid(schema, instance), expected)

    def test_review_job_valid_fixtures(self):
        self.assert_fixture_directory("review-job.schema.json", "review-job/valid", True)

    def test_review_job_invalid_fixtures(self):
        self.assert_fixture_directory("review-job.schema.json", "review-job/invalid", False)

    def test_review_result_valid_fixtures(self):
        self.assert_fixture_directory("review-result.schema.json", "review-result/valid", True)

    def test_review_result_invalid_fixtures(self):
        self.assert_fixture_directory("review-result.schema.json", "review-result/invalid", False)

    def test_schema_validator_accepts_expected_boundary_instances(self):
        # Explicitly exercise the minimum commit SHA length and Unicode handling.
        validate_instance(
            "review-job.schema.json",
            {"job_id": "é", "repository": "组织/仓库", "commit_sha": "ééééééé", "mode": "security"},
        )
        validate_instance(
            "review-result.schema.json",
            {"job_id": "é", "status": "failed", "findings": []},
        )


if __name__ == "__main__":
    unittest.main()
