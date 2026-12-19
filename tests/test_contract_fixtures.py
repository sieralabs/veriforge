"""Instance-level contract tests backed by the published JSON Schemas."""

from __future__ import annotations

import json
import unittest
from pathlib import Path

from tests.contract_validator import is_valid, validate_instance

ROOT = Path(__file__).resolve().parent

COMPLETE_TRUNCATION = {
    "truncated": False,
    "partial": False,
    "reasons": [],
    "limits": {"max_files": 50, "max_characters": 2000000, "max_chunks": 20},
    "files_received": 1,
    "files_reviewed": 1,
    "files_dropped": 0,
    "dropped_files": [],
    "dropped_files_omitted": 0,
    "partial_files": [],
    "partial_files_omitted": 0,
    "characters_received": 10,
    "characters_reviewed": 10,
    "characters_dropped": 0,
    "chunks_received": 1,
    "chunks_reviewed": 1,
    "chunks_dropped": 0,
    "received_counts_are_lower_bounds": False,
    "summary": "Complete review input: 1 of 1 files and 10 characters admitted within the review limits: 50 files, 2,000,000 characters, 20 chunks.",
}

PARTIAL_TRUNCATION = {
    **COMPLETE_TRUNCATION,
    "truncated": True,
    "partial": True,
    "reasons": ["file_limit"],
    "files_received": 60,
    "files_reviewed": 50,
    "files_dropped": 10,
    "dropped_files": ["dropped.go"],
    "dropped_files_omitted": 9,
    "characters_received": 100,
    "received_counts_are_lower_bounds": True,
    "summary": "Partial review: the input was truncated to the review limits: 50 files, 2,000,000 characters, 20 chunks. Reviewed 50 of 60 files.",
}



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
        validate_instance(
            "review-result.schema.json",
            {"job_id": "job-1", "status": "completed", "findings": [], "model_status": "reviewed", "model": "muse-ember-1.1"},
        )
        self.assertFalse(
            is_valid(
                "review-result.schema.json",
                {"job_id": "job-1", "status": "completed", "findings": [], "model_status": "reviewed", "model": "x" * 4097},
            )
        )
        # A chunked review joins the distinct chunk models with "+"; the
        # label is bounded at 4096 runes like the open-review schemas, past
        # the 128-rune single-model limit.
        validate_instance(
            "review-result.schema.json",
            {"job_id": "job-1", "status": "completed", "findings": [], "model_status": "reviewed", "model": "muse-ember-1.1+" + "x" * 128},
        )
        validate_instance(
            "review-result.schema.json",
            {"job_id": "job-1", "status": "completed", "findings": [], "model_status": "reviewed", "model": "x" * 4096},
        )

    def test_open_review_result_schema_accepts_model_provenance(self):
        base = {
            "job_id": "open-0123456789abcdef01234567",
            "status": "completed",
            "findings": [],
            "model_status": "reviewed",
            "repository": "org/repo",
            "commit_sha": "abcdef1234567",
            "mode": "review",
            "files_reviewed": 1,
            "truncated": False,
            "truncation": COMPLETE_TRUNCATION,
            "rate_limit": {"limit": 30, "remaining": 29, "reset_at": "2026-12-14T00:00:00Z"},
        }
        # A chunked review may report a "+"-joined model label bounded at
        # 4096 runes.
        validate_instance("open-review-result.schema.json", {**base, "model": "muse-ember-1.1+muse-spark-contributor"})
        validate_instance("open-review-result.schema.json", {**base, "model": "x" * 4096})
        self.assertFalse(is_valid("open-review-result.schema.json", {**base, "model": "x" * 4097}))
        self.assertFalse(is_valid("open-review-result.schema.json", {**base, "model": ""}))

    def test_open_review_result_schema_requires_partial_truncation_metadata(self):
        base = {
            "job_id": "open-0123456789abcdef01234567",
            "status": "completed",
            "findings": [],
            "model_status": "reviewed",
            "repository": "org/repo",
            "commit_sha": "abcdef1234567",
            "mode": "review",
            "files_reviewed": 50,
            "truncated": True,
            "truncation": PARTIAL_TRUNCATION,
            "rate_limit": {"limit": 30, "remaining": 29, "reset_at": "2026-12-14T00:00:00Z"},
        }
        validate_instance("open-review-result.schema.json", base)
        # The truncation object is required, closed, and reason-bounded.
        self.assertFalse(is_valid("open-review-result.schema.json", {k: v for k, v in base.items() if k != "truncation"}))
        self.assertFalse(is_valid("open-review-result.schema.json", {**base, "truncation": {**PARTIAL_TRUNCATION, "reasons": ["bogus"]}}))
        self.assertFalse(is_valid("open-review-result.schema.json", {**base, "truncation": {**PARTIAL_TRUNCATION, "extra": 1}}))
        self.assertFalse(is_valid("open-review-result.schema.json", {**base, "truncation": {**PARTIAL_TRUNCATION, "dropped_files": ["x.go"] * 51}}))

    def test_open_review_recording_schema_accepts_minimal_terminal_recording(self):
        validate_instance(
            "open-review-recording.schema.json",
            {
                "version": 1,
                "job_id": "open-0123456789abcdef01234567",
                "status": "completed",
                "repository": "org/repo",
                "pull_request": 7,
                "pull_request_url": "https://github.com/org/repo/pull/7",
                "commit_sha": "abcdef1234567",
                "mode": "review",
                "model_status": "reviewed",
                "model": "muse-ember-1.1",
                "findings": [],
                "files_reviewed": 1,
                "truncated": False,
                "comparator_fetch": {
                    "status": "success",
                    "fetched_at": "2026-12-14T00:00:00Z",
                    "truncated": False,
                },
                "comparator_comments": [
                    {
                        "id": 1,
                        "author": "coderabbitai[bot]",
                        "path": "main.go",
                        "line": 2,
                        "body": "possible nil dereference",
                        "created_at": "2026-12-14T00:00:00Z",
                    }
                ],
                "submitted_at": "2026-12-14T00:00:00Z",
                "updated_at": "2026-12-14T00:00:00Z",
                "completed_at": "2026-12-14T00:00:00Z",
            },
        )

    def test_open_review_recording_schema_accepts_fifty_file_recording(self):
        # Open reviews retain up to 50 files since the per-call caps were
        # raised; the recording schema's excerpt array and files_reviewed
        # bounds must accept a full 50-file recording.
        contents = [{"path": f"f{i}.go", "content": "package main\n"} for i in range(50)]
        validate_instance(
            "open-review-recording.schema.json",
            {
                "version": 1,
                "job_id": "open-0123456789abcdef01234567",
                "status": "completed",
                "repository": "org/repo",
                "pull_request": 7,
                "pull_request_url": "https://github.com/org/repo/pull/7",
                "commit_sha": "abcdef1234567",
                "mode": "review",
                "model_status": "reviewed",
                "model": "muse-ember-1.1",
                "findings": [],
                "contents": contents,
                "files_reviewed": 50,
                "truncated": False,
                "comparator_fetch": {
                    "status": "success",
                    "fetched_at": "2026-12-14T00:00:00Z",
                    "truncated": False,
                },
                "submitted_at": "2026-12-14T00:00:00Z",
                "updated_at": "2026-12-14T00:00:00Z",
            },
        )
        self.assertFalse(
            is_valid(
                "open-review-recording.schema.json",
                {
                    "version": 1,
                    "job_id": "open-0123456789abcdef01234567",
                    "status": "completed",
                    "repository": "org/repo",
                    "commit_sha": "abcdef1234567",
                    "mode": "review",
                    "findings": [],
                    "contents": [{"path": f"f{i}.go", "content": "x"} for i in range(51)],
                    "files_reviewed": 51,
                    "truncated": False,
                    "comparator_fetch": {"status": "success", "truncated": False},
                    "submitted_at": "2026-12-14T00:00:00Z",
                    "updated_at": "2026-12-14T00:00:00Z",
                },
            )
        )

    def test_open_review_recording_schema_rejects_extra_review_input(self):
        self.assertFalse(
            is_valid(
                "open-review-recording.schema.json",
                {
                    "version": 1,
                    "job_id": "open-0123456789abcdef01234567",
                    "status": "completed",
                    "repository": "org/repo",
                    "commit_sha": "abcdef1234567",
                    "mode": "review",
                    "findings": [],
                    "files_reviewed": 0,
                    "truncated": False,
                    "comparator_fetch": {"status": "success", "truncated": False},
                    "submitted_at": "2026-12-14T00:00:00Z",
                    "updated_at": "2026-12-14T00:00:00Z",
                    "reviewer_prompt": "must never retain prompt or ground truth input",
                },
            )
        )

    def test_open_review_recording_schema_accepts_persisted_citation_counts(self):
        # New recordings persist the citation-verification counts as
        # optional top-level fields; old recordings without them stay valid.
        base = {
            "version": 1,
            "job_id": "open-0123456789abcdef01234567",
            "status": "completed",
            "repository": "org/repo",
            "commit_sha": "abcdef1234567",
            "mode": "review",
            "findings": [],
            "files_reviewed": 1,
            "truncated": False,
            "comparator_fetch": {"status": "success", "truncated": False},
            "submitted_at": "2026-12-14T00:00:00Z",
            "updated_at": "2026-12-14T00:00:00Z",
        }
        validate_instance(
            "open-review-recording.schema.json",
            {
                **base,
                "chunked": False,
                "citations_run": True,
                "citations_verified": 1,
                "citations_dropped": 1,
            },
        )
        validate_instance("open-review-recording.schema.json", base)
        self.assertFalse(
            is_valid(
                "open-review-recording.schema.json",
                {**base, "citations_verified": -1},
            )
        )

    def test_eval_dataset_entry_schema_accepts_synthetic_minimal_entry(self):
        # Synthetic placeholder only: the bug bank never stores real dataset
        # entries in the repository, so the instance is a one-line dummy.
        validate_instance(
            "eval-dataset-entry.schema.json",
            {
                "version": 1,
                "id": "vb-dummy0001",
                "purpose": "eval-fixture-intentionally-buggy",
                "origin": "test",
                "kind": "false-negative",
                "repository": "org/repo",
                "commit_sha": "abcdef1234567",
                "language": "Go",
                "defect_pattern": "other",
                "status": "candidate",
                "diff_hunk": "@@ -1 +1 @@\n- dummy",
                "file_context": {"path": "tool/main.go", "excerpt": "func dummy() {}"},
                "veriforge_report": {"reference": "job-1", "findings": []},
                "comparator_finding": {
                    "author": "some-bot[bot]",
                    "file": "tool/main.go",
                    "line": 1,
                    "text": "dummy finding",
                },
                "created_at": "2026-12-10T00:00:00Z",
            },
        )

    def test_eval_dataset_entry_schema_rejects_broken_entries(self):
        def base() -> dict:
            return {
                "version": 1,
                "id": "vb-dummy0001",
                "purpose": "eval-fixture-intentionally-buggy",
                "origin": "test",
                "kind": "false-negative",
                "repository": "org/repo",
                "commit_sha": "abcdef1234567",
                "language": "Go",
                "defect_pattern": "other",
                "status": "candidate",
                "diff_hunk": "",
                "file_context": {"path": "tool/main.go", "excerpt": "func dummy() {}"},
                "veriforge_report": {"reference": "job-1", "findings": []},
                "comparator_finding": {"author": "some-bot[bot]", "text": "dummy finding"},
                "created_at": "2026-12-10T00:00:00Z",
            }

        broken = {
            "wrong purpose marker": lambda e: e.update({"purpose": "unknown-marker"}),
            "unknown language": lambda e: e.update({"language": "Perl"}),
            "unknown status": lambda e: e.update({"status": "done"}),
            "unknown kind": lambda e: e.update({"kind": "mystery"}),
            "missing comparator text": lambda e: e["comparator_finding"].pop("text"),
            "extra field": lambda e: e.update({"unexpected": True}),
            "report missing findings": lambda e: e["veriforge_report"].pop("findings"),
            "confirmed without metadata": lambda e: e.update({"status": "confirmed"}),
        }
        for name, mutate in broken.items():
            with self.subTest(case=name):
                entry = base()
                mutate(entry)
                self.assertFalse(
                    is_valid("eval-dataset-entry.schema.json", entry), name
                )

    def test_eval_dataset_entry_schema_allows_confirmed_with_metadata(self):
        self.assertTrue(
            is_valid(
                "eval-dataset-entry.schema.json",
                {
                    "version": 1,
                    "id": "vb-dummy0002",
                    "purpose": "eval-fixture-intentionally-buggy",
                    "origin": "test",
                    "kind": "seed-fixture",
                    "repository": "org/repo",
                    "commit_sha": "abcdef1234567",
                    "language": "Go",
                    "defect_pattern": "other",
                    "status": "confirmed",
                    "diff_hunk": "",
                    "file_context": {
                        "path": "tool/main.go",
                        "excerpt": "func dummy() {}",
                        "start_line": 0,
                    },
                    "veriforge_report": {"reference": "job-1", "findings": []},
                    "comparator_finding": {"text": "dummy finding"},
                    "created_at": "2026-12-10T00:00:00Z",
                    "confirmed_at": "2026-12-11T00:00:00Z",
                    "confirmed_by": "test",
                },
            )
        )


if __name__ == "__main__":
    unittest.main()
