"""Contract regression tests."""

import json
import unittest

import jsonschema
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

    def test_open_review_contracts_are_closed_and_bounded(self):
        request = self.load("open-review-request.schema.json")
        self.assertEqual(request["type"], "object")
        self.assertFalse(request["additionalProperties"])
        self.assertEqual(request["properties"]["mode"]["enum"], ["review", "security", "qa"])
        self.assertEqual(request["properties"]["wait_seconds"]["maximum"], 900)
        self.assertEqual(len(request["oneOf"]), 2)
        jsonschema.validate({"pull_request_url": "https://github.com/sieralabs/veriforge/pull/58"}, request)
        jsonschema.validate({"pull_request_url": "https://github.com/sieralabs/veriforge/pull/58/"}, request)
        jsonschema.validate({"diff": "diff --git a/a.go b/a.go\n"}, request)
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate({"pull_request_url": "https://github.com/siera labs/veriforge/pull/58"}, request)
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate({"pull_request_url": "", "diff": "diff --git a/a.go b/a.go\n"}, request)
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate({"pull_request_url": "https://github.com/sieralabs/veriforge/pull/58", "diff": "x"}, request)
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate({}, request)

        result = self.load("open-review-result.schema.json")
        self.assertEqual(result["type"], "object")
        self.assertFalse(result["additionalProperties"])
        self.assertEqual(
            set(result["required"]),
            {"job_id", "status", "findings", "repository", "commit_sha", "mode", "files_reviewed", "truncated", "rate_limit"},
        )
        self.assertEqual(
            result["properties"]["status"]["enum"],
            ["queued", "running", "completed", "failed", "cancelled"],
        )
        self.assertFalse(result["properties"]["rate_limit"]["additionalProperties"])
        self.assertEqual(result["properties"]["rate_limit"]["properties"]["unlimited"]["type"], "boolean")


    def test_open_review_recording_contract_is_closed_and_comparator_bounded(self):
        schema = self.load("open-review-recording.schema.json")
        self.assertEqual(schema["type"], "object")
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(schema["properties"]["version"]["const"], 1)
        self.assertEqual(
            schema["properties"]["comparator_fetch"]["properties"]["status"]["enum"],
            ["pending", "not_applicable", "success", "failed", "rate_limited"],
        )
        self.assertEqual(
            schema["properties"]["comparator_comments"]["items"]["properties"]["author"]["const"],
            "coderabbitai[bot]",
        )
        self.assertEqual(schema["properties"]["comparator_comments"]["maxItems"], 200)

    def test_eval_dataset_entry_contract_is_closed_and_labels_fixtures(self):
        schema = self.load("eval-dataset-entry.schema.json")
        self.assertEqual(schema["type"], "object")
        self.assertEqual(
            set(schema["required"]),
            {
                "version",
                "id",
                "purpose",
                "origin",
                "kind",
                "repository",
                "commit_sha",
                "language",
                "defect_pattern",
                "status",
                "diff_hunk",
                "file_context",
                "veriforge_report",
                "comparator_finding",
                "created_at",
            },
        )
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(schema["properties"]["version"]["const"], 1)
        self.assertEqual(
            schema["properties"]["purpose"]["const"],
            "eval-fixture-intentionally-buggy",
        )
        self.assertEqual(
            schema["properties"]["language"]["enum"],
            ["Go", "Rust", "TypeScript", "Python", "Gno"],
        )
        self.assertEqual(
            schema["properties"]["kind"]["enum"],
            ["false-negative", "caught-reference", "seed-fixture"],
        )
        self.assertEqual(
            schema["properties"]["status"]["enum"], ["candidate", "confirmed"]
        )
        self.assertFalse(schema["properties"]["file_context"]["additionalProperties"])
        self.assertEqual(
            set(schema["properties"]["file_context"]["required"]), {"path", "excerpt"}
        )
        self.assertEqual(
            set(schema["properties"]["veriforge_report"]["required"]),
            {"reference", "findings"},
        )
        self.assertEqual(
            set(schema["properties"]["comparator_finding"]["required"]), {"text"}
        )
        # pr_number stays optional: entries without a pull request are valid.
        self.assertNotIn("pr_number", schema["required"])


if __name__ == "__main__":
    unittest.main()
