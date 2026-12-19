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
        self.assertEqual(schema["properties"]["context_files"]["maxItems"], 20)
        self.assertEqual(schema["properties"]["diff_context"]["maxLength"], 65536)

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
            {"job_id", "status", "findings", "repository", "commit_sha", "mode", "files_reviewed", "truncated", "truncation", "rate_limit"},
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

    def test_bug_bank_entry_contract_is_closed_and_validates_instances(self):
        schema = self.load("bug-bank-entry.schema.json")
        jsonschema.Draft202012Validator.check_schema(schema)
        self.assertEqual(schema["$schema"], "https://json-schema.org/draft/2020-12/schema")
        self.assertEqual(schema["$id"], "https://veriforge.dev/contracts/bug-bank-entry.schema.json")
        self.assertEqual(schema["title"], "Veriforge production bug-bank entry")
        self.assertEqual(schema["type"], "object")
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(
            set(schema["required"]),
            {"version", "id", "bank", "language", "class", "trigger", "guard_missing", "example", "trap"},
        )
        self.assertEqual(schema["properties"]["version"]["const"], 1)
        self.assertEqual(schema["properties"]["id"]["pattern"], "^pb-[a-z0-9-]+$")
        self.assertEqual(schema["properties"]["bank"]["const"], "production")
        self.assertEqual(
            schema["properties"]["language"]["enum"],
            ["Go", "Rust", "TypeScript", "JavaScript", "Python", "Gno", "Markdown", "CSS", "TOML", "YAML"],
        )
        self.assertEqual(schema["properties"]["class"]["minLength"], 1)
        self.assertEqual(schema["properties"]["class"]["maxLength"], 120)
        for field in ("trigger", "guard_missing", "example", "trap"):
            self.assertEqual(schema["properties"][field]["minLength"], 1)
            self.assertEqual(schema["properties"][field]["maxLength"], 240)
        provenance = schema["properties"]["provenance"]
        self.assertFalse(provenance["additionalProperties"])
        self.assertIn("NEVER injected into model prompts", provenance["description"])
        self.assertEqual(provenance["properties"]["pr_number"]["minimum"], 1)
        self.assertIs(provenance["properties"]["held_out"]["const"], False)
        embedding = schema["properties"]["embedding"]
        self.assertEqual(embedding["minItems"], 384)
        self.assertEqual(embedding["maxItems"], 384)

        minimal = {
            "version": 1,
            "id": "pb-go-unchecked-close-01",
            "bank": "production",
            "language": "Go",
            "class": "unchecked-close-error",
            "trigger": "deferred f.Close() on writable file",
            "guard_missing": "capture and return close error on flush",
            "example": "defer f.Close() after f.Write(buf)",
            "trap": "read-only file close does not lose writes",
        }
        jsonschema.validate(minimal, schema)
        jsonschema.validate({**minimal, "language": "Markdown"}, schema)
        jsonschema.validate({**minimal, "language": "CSS"}, schema)
        seed_dir = ROOT / "services" / "platform-go" / "bugbank" / "seed"
        seed_files = sorted(seed_dir.glob("*.json"))
        self.assertEqual(len(seed_files), 8142)
        for seed_path in seed_files:
            with self.subTest(seed=seed_path.name):
                with seed_path.open("r", encoding="utf-8-sig") as handle:
                    jsonschema.validate(json.load(handle), schema)
        full = {
            **minimal,
            "provenance": {
                "source": "adjudicated-review",
                "repository": "org/repo",
                "commit_sha": "abcdef1234567",
                "pr_number": 42,
                "eval_entry_id": "vb-0001",
                "adjudicated_by": "reviewer",
                "adjudicated_at": "2026-12-15T00:00:00Z",
                "note": "verified pattern",
                "held_out": False,
                "tags": ["io", "error-handling"],
            },
            "embedding": [0.0] * 384,
        }
        jsonschema.validate(full, schema)

        invalid_cases = [
            {**minimal, "id": "vb-wrong-prefix"},
            {**minimal, "bank": "eval"},
            {**minimal, "language": "Java"},
            {**minimal, "language": "css"},
            {**minimal, "class": ""},
            {**minimal, "class": "c" * 121},
            {**minimal, "trigger": "t" * 241},
            {**minimal, "extra": True},
            {**minimal, "provenance": {"held_out": True}},
            {**minimal, "provenance": {"pr_number": 0}},
            {**minimal, "provenance": {"unexpected": "no"}},
            {**minimal, "embedding": [0.0] * 383},
            {**minimal, "embedding": [0.0] * 385},
        ]
        for instance in invalid_cases:
            with self.subTest(instance=instance):
                with self.assertRaises(jsonschema.ValidationError):
                    jsonschema.validate(instance, schema)

    def test_review_job_optional_bug_bank_hints_contract(self):
        schema = self.load("review-job.schema.json")
        jsonschema.Draft202012Validator.check_schema(schema)
        self.assertNotIn("bug_bank_hints", schema["required"])
        base_job = {
            "job_id": "job-1",
            "repository": "org/repo",
            "commit_sha": "abcdef1",
            "mode": "review",
        }
        hint = {
            "class": "unchecked-close-error",
            "trigger": "deferred f.Close() on writable file",
            "guard_missing": "capture and return close error",
            "example": "defer f.Close()",
            "trap": "read-only files",
        }
        jsonschema.validate(base_job, schema)
        jsonschema.validate({**base_job, "bug_bank_hints": []}, schema)
        jsonschema.validate({**base_job, "bug_bank_hints": [hint] * 5}, schema)

        for invalid in (
            {**base_job, "bug_bank_hints": [hint] * 6},
            {**base_job, "bug_bank_hints": [{**hint, "provenance": {"repository": "org/repo"}}]},
            {**base_job, "bug_bank_hints": [{k: v for k, v in hint.items() if k != "trap"}]},
            {**base_job, "bug_bank_hints": [{**hint, "class": "x" * 121}]},
            {**base_job, "bug_bank_hints": [{**hint, "trigger": ""}]},
        ):
            with self.subTest(invalid=invalid):
                with self.assertRaises(jsonschema.ValidationError):
                    jsonschema.validate(invalid, schema)

    def test_result_and_recording_optional_bug_bank_metadata_contracts(self):
        valid_bug_bank = {
            "assisted": True,
            "entries": [
                {
                    "id": "pb-go-unchecked-close-01",
                    "class": "unchecked-close-error",
                    "language": "Go",
                    "similarity": 0.87,
                }
            ],
        }
        valid_markdown_bug_bank = {
            "assisted": True,
            "entries": [
                {
                    "id": "pb-md-webhook-tenant-identity",
                    "class": "docs-missing-webhook-tenant-identity",
                    "language": "Markdown",
                    "similarity": 0.42,
                }
            ],
        }
        valid_css_bug_bank = {
            "assisted": True,
            "entries": [
                {
                    "id": "pb-css-focus-outline-suppressed",
                    "class": "css-focus-outline-removed-without-fallback",
                    "language": "CSS",
                    "similarity": 0.51,
                }
            ],
        }
        empty_bug_bank = {"assisted": False, "entries": []}
        invalid_bug_banks = [
            {"assisted": True},
            {"entries": []},
            {"assisted": True, "entries": valid_bug_bank["entries"] * 6},
            {"assisted": True, "entries": [], "extra": 1},
            {"assisted": True, "entries": [{**valid_bug_bank["entries"][0], "similarity": 1.1}]},
            {"assisted": True, "entries": [{**valid_bug_bank["entries"][0], "similarity": -0.01}]},
            {"assisted": True, "entries": [{**valid_bug_bank["entries"][0], "language": "Ruby"}]},
            {"assisted": True, "entries": [{**valid_bug_bank["entries"][0], "language": "css"}]},
            {"assisted": True, "entries": [{**valid_bug_bank["entries"][0], "provenance": "nope"}]},
        ]

        targets = [
            (
                "review-result.schema.json",
                {"job_id": "job-1", "status": "completed", "findings": []},
            ),
            (
                "open-review-result.schema.json",
                {
                    "job_id": "open-0123456789abcdef01234567",
                    "status": "completed",
                    "findings": [],
                    "repository": "org/repo",
                    "commit_sha": "abcdef1234567",
                    "mode": "review",
                    "files_reviewed": 1,
                    "truncated": False,
                    "truncation": {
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
                },
                    "rate_limit": {"limit": 30, "remaining": 29, "reset_at": "2026-12-15T00:00:00Z"},
                },
            ),
            (
                "open-review-recording.schema.json",
                {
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
                    "submitted_at": "2026-12-15T00:00:00Z",
                    "updated_at": "2026-12-15T00:00:00Z",
                },
            ),
        ]

        for filename, base in targets:
            with self.subTest(schema=filename):
                schema = self.load(filename)
                jsonschema.Draft202012Validator.check_schema(schema)
                self.assertNotIn("bug_bank", schema["required"])
                jsonschema.validate(base, schema)
                jsonschema.validate({**base, "bug_bank": valid_bug_bank}, schema)
                jsonschema.validate({**base, "bug_bank": valid_markdown_bug_bank}, schema)
                jsonschema.validate({**base, "bug_bank": valid_css_bug_bank}, schema)
                jsonschema.validate({**base, "bug_bank": empty_bug_bank}, schema)
                for bad in invalid_bug_banks:
                    with self.assertRaises(jsonschema.ValidationError):
                        jsonschema.validate({**base, "bug_bank": bad}, schema)

    def test_outcome_record_contract_is_closed_and_validates_dogfood_seed(self):
        schema = self.load("outcome-record.schema.json")
        jsonschema.Draft202012Validator.check_schema(schema)
        self.assertEqual(schema["type"], "object")
        self.assertFalse(schema["additionalProperties"])
        self.assertEqual(
            schema["properties"]["outcome"]["enum"],
            ["accepted", "fixed", "rejected", "false_positive", "ignored"],
        )
        self.assertEqual(
            schema["properties"]["source"]["enum"],
            ["github_app", "cli", "mcp", "dashboard", "api", "bounty", "seed_dogfood"],
        )

        valid = {
            "version": 1,
            "id": "out-0123456789abcdef01234567",
            "finding_fingerprint": "a" * 64,
            "outcome": "fixed",
            "pattern_ids": ["pb-go-nil-check"],
            "category": "error-handling",
            "language": "Go",
            "actor_hash": "b" * 64,
            "timestamp": "2026-12-19T12:00:00Z",
            "source": "api",
        }
        jsonschema.validate(valid, schema)

        for invalid in (
            {**valid, "code": "func leak() {}"},
            {**valid, "diff": "@@ -1 +1 @@"},
            {**valid, "outcome": "unknown"},
            {**valid, "finding_fingerprint": "not-a-hash"},
            {**valid, "actor_hash": "owner/repo"},
            {**valid, "pattern_ids": ["pb-a-1"] * 11},
            {**valid, "source": "random"},
        ):
            with self.subTest(invalid=invalid):
                with self.assertRaises(jsonschema.ValidationError):
                    jsonschema.validate(invalid, schema)

        seed_path = ROOT / "services" / "platform-go" / "outcomebank" / "seed_dogfood.json"
        with seed_path.open(encoding="utf-8-sig") as fh:
            seed = json.load(fh)
        self.assertEqual(seed["version"], 1)
        self.assertGreater(len(seed["records"]), 0)
        for idx, rec in enumerate(seed["records"]):
            with self.subTest(seed_index=idx):
                jsonschema.validate(rec, schema)
                self.assertEqual(rec["source"], "seed_dogfood")

    def test_audit_contracts_are_closed_and_validate_instances(self):
        req_schema = self.load("audit-request.schema.json")
        res_schema = self.load("audit-result.schema.json")
        jsonschema.Draft202012Validator.check_schema(req_schema)
        jsonschema.Draft202012Validator.check_schema(res_schema)

        self.assertFalse(req_schema["additionalProperties"])
        self.assertFalse(res_schema["additionalProperties"])

        valid_req = {
            "repository": "wordpress/sample-plugin",
            "ref": "1.2.3",
            "ecosystem": "wordpress",
            "files": [
                {"path": "sample.php", "content": "<?php echo 'ok';"}
            ],
            "wait": True,
            "wait_seconds": 120,
        }
        jsonschema.validate(valid_req, req_schema)
        for bad_req in (
            {"repository": "wordpress/sample-plugin", "files": []},
            {"repository": "wordpress/sample-plugin", "files": [{"path": "a.php", "content": "x"}], "unknown": 1},
            {"repository": "bad repo", "files": [{"path": "a.php", "content": "x"}]},
            {"repository": "wordpress/sample-plugin", "ecosystem": "cobol", "files": [{"path": "a.php", "content": "x"}]},
        ):
            with self.assertRaises(jsonschema.ValidationError):
                jsonschema.validate(bad_req, req_schema)

        valid_res = {
            "job_id": "audit-0123456789abcdef01234567",
            "status": "completed",
            "repository": "wordpress/sample-plugin",
            "ref": "1.2.3",
            "mode": "audit",
            "surface_map": {
                "ecosystems_detected": ["wordpress"],
                "files_scanned": 1,
                "entry_points": [
                    {
                        "kind": "wp_ajax_nopriv",
                        "ecosystem": "wordpress",
                        "file": "sample.php",
                        "line": 2,
                        "symbol": "wp_ajax_nopriv_export",
                        "handler": "sample_export",
                        "exposure": "unauthenticated",
                        "missing_guards": ["missing_nonce_check"],
                        "evidence_snippet": "add_action('wp_ajax_nopriv_export', 'sample_export');",
                    }
                ],
                "access_control": {
                    "capability_checks": [],
                    "nonce_checks": [],
                    "auth_guards": [],
                },
                "summary": {
                    "total_entry_points": 1,
                    "unauthenticated_count": 1,
                    "authenticated_count": 0,
                    "admin_count": 0,
                    "unknown_exposure_count": 0,
                    "unguarded_entry_points": 1,
                    "capability_check_count": 0,
                    "nonce_check_count": 0,
                    "auth_guard_count": 0,
                },
            },
            "findings": [
                {
                    "finding_id": "audf-0123456789abcdef",
                    "rank": 1,
                    "risk_score": 15,
                    "severity": "critical",
                    "exposure": "unauthenticated",
                    "file": "sample.php",
                    "line": 8,
                    "category": "security",
                    "title": "Unparameterized SQL query",
                    "evidence": "$wpdb->query(\"DELETE FROM t WHERE id = \" . $_POST['id']);",
                    "evidence_ref": "sample.php:8",
                    "pattern_hint_ids": ["pb-go-sql-injection-01"],
                    "surface_entry": "wp_ajax_nopriv_export",
                    "source": "deterministic",
                    "validated": True,
                    "citation_verified": True,
                }
            ],
            "truncation": {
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
                "characters_received": 100,
                "characters_reviewed": 100,
                "characters_dropped": 0,
                "chunks_received": 1,
                "chunks_reviewed": 1,
                "chunks_dropped": 0,
                "received_counts_are_lower_bounds": False,
                "summary": "",
            },
            "bank_context": {
                "bug_bank_available": True,
                "bug_bank_total": 7858,
                "bug_bank_security_total": 676,
                "security_bank_available": False,
                "security_bank_total": 0,
                "injected_hint_ids": ["pb-go-sql-injection-01"],
            },
            "rate_limit": {
                "limit": 60,
                "remaining": 59,
                "reset_at": "2026-12-19T17:00:00Z",
                "unlimited": False,
            },
            "created_at": "2026-12-19T16:00:00Z",
        }
        jsonschema.validate(valid_res, res_schema)

        # Max 5 pattern_hint_ids per finding enforced by contract.
        over_hints = json.loads(json.dumps(valid_res))
        over_hints["findings"][0]["pattern_hint_ids"] = [
            "pb-a-1", "pb-a-2", "pb-a-3", "pb-a-4", "pb-a-5", "pb-a-6"
        ]
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate(over_hints, res_schema)

    def test_poc_prover_contracts_are_closed_and_validate_instances(self):
        req_schema = self.load("poc-prove-request.schema.json")
        res_schema = self.load("poc-prove-result.schema.json")
        jsonschema.Draft202012Validator.check_schema(req_schema)
        jsonschema.Draft202012Validator.check_schema(res_schema)

        self.assertFalse(req_schema["additionalProperties"])
        self.assertFalse(res_schema["additionalProperties"])

        jsonschema.validate({"finding_id": "audf-0123456789abcdef"}, req_schema)
        jsonschema.validate({"finding_index": 0, "language": "python"}, req_schema)
        for bad_req in (
            {},
            {"finding_id": "audf-0123456789abcdef", "finding_index": 0},
            {"finding_id": "bad-id"},
            {"finding_index": 0, "language": "ruby"},
        ):
            with self.assertRaises(jsonschema.ValidationError):
                jsonschema.validate(bad_req, req_schema)

        valid_res = {
            "proof_id": "poc-0123456789abcdef01234567",
            "job_id": "audit-0123456789abcdef01234567",
            "finding_id": "audf-0123456789abcdef",
            "verdict": "proven",
            "verdict_reason": "Exploit condition reproduced inside isolated E2B sandbox with verified per-run canary",
            "sandbox": {
                "runtime": "e2b",
                "language": "python",
                "entrypoint": "__veriforge_poc__.py",
                "internet_access": False,
                "exit_code": 0,
                "timed_out": False,
                "truncated": False,
                "duration_ms": 1450,
            },
            "evidence": {
                "stdout": "VERIFORGE_POC_VERDICT:PROVEN:VF_POC_CANARY_0123456789abcdef",
                "stderr": "",
                "marker_matched": True,
                "evidence_hash": "a" * 64,
            },
            "poc": {
                "generator": "deterministic_harness",
                "execution_mode": "php_wp_e2b_harness",
                "entrypoint": "__veriforge_poc__.py",
                "script": "print('poc')",
                "script_hash": "b" * 64,
            },
            "rate_limit": {
                "limit": 30,
                "remaining": 29,
                "reset_at": "2026-12-19T18:00:00Z",
                "unlimited": False,
            },
            "created_at": "2026-12-19T17:15:00Z",
        }
        jsonschema.validate(valid_res, res_schema)

        bad_net = json.loads(json.dumps(valid_res))
        bad_net["sandbox"]["internet_access"] = True
        with self.assertRaises(jsonschema.ValidationError):
            jsonschema.validate(bad_net, res_schema)

    def test_advisory_dedupe_contracts_are_closed_and_validate_instances(self):
        req_schema = self.load("advisory-dedupe-request.schema.json")
        res_schema = self.load("advisory-dedupe-result.schema.json")
        jsonschema.Draft202012Validator.check_schema(req_schema)
        jsonschema.Draft202012Validator.check_schema(res_schema)
        self.assertFalse(req_schema["additionalProperties"])
        self.assertFalse(res_schema["additionalProperties"])

        valid_req = {
            "ecosystem": "Packagist",
            "package": "vendor/plugin",
            "version": "1.2.3",
            "finding_title": "SQL injection in wp_ajax_nopriv handler",
            "cwe": "CWE-89",
            "keywords": ["sqli", "wpdb"],
        }
        jsonschema.validate(valid_req, req_schema)
        for bad_req in (
            {"ecosystem": "Unknown", "package": "a", "finding_title": "x"},
            {"ecosystem": "npm", "package": "lodash", "finding_title": "x", "cwe": "SQLI"},
            {"ecosystem": "npm", "package": "lodash", "finding_title": "x", "extra": True},
        ):
            with self.assertRaises(jsonschema.ValidationError):
                jsonschema.validate(bad_req, req_schema)

        valid_res = {
            "read_only": True,
            "source": "osv.dev",
            "ecosystem": "Packagist",
            "package": "vendor/plugin",
            "version": "1.2.3",
            "advisories_checked": 1,
            "likely_duplicate": True,
            "confidence": "high",
            "matches": [
                {
                    "id": "GHSA-xxxx-yyyy-zzzz",
                    "aliases": ["CVE-2026-12345"],
                    "summary": "SQL injection in AJAX endpoint",
                    "advisory_url": "https://osv.dev/vulnerability/GHSA-xxxx-yyyy-zzzz",
                    "cwe_ids": ["CWE-89"],
                    "matched_signals": ["affected_version_match", "cwe_match:CWE-89"],
                    "score": 0.9,
                }
            ],
            "note": "Read-only public advisory check via OSV.dev.",
            "rate_limit": {
                "limit": 60,
                "remaining": 59,
                "reset_at": "2026-12-19T19:00:00Z",
                "unlimited": False,
            },
            "checked_at": "2026-12-19T18:00:00Z",
        }
        jsonschema.validate(valid_res, res_schema)


if __name__ == "__main__":
    unittest.main()
