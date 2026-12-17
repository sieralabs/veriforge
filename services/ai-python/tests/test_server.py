import json
import os
import socket
import threading
import time
import unittest
from http.client import HTTPConnection
from http.server import ThreadingHTTPServer
from unittest import mock

from server import Handler, InvalidReviewJob, MAX_BODY_BYTES, RequestTimeoutHTTPServer, validate_review_job


VALID_JOB = {
    "job_id": "job-123",
    "repository": "org/repo",
    "commit_sha": "abcdef1234567",
    "mode": "review",
}

VALID_HINT = {
    "class": "unchecked-close-error",
    "trigger": "deferred f.Close() after writes",
    "guard_missing": "check and return f.Close() error",
    "example": "defer f.Close() in writeFile",
    "trap": "read-only file close does not drop data",
}


def read_until_eof(connection):
    response = b""
    while True:
        chunk = connection.recv(4096)
        if not chunk:
            return response
        response += chunk


class ValidationTests(unittest.TestCase):
    def test_valid_job_is_normalized_without_optional_fields(self):
        self.assertEqual(validate_review_job(VALID_JOB), VALID_JOB)
        self.assertEqual(validate_review_job({**VALID_JOB, "pull_request": 1.0})["pull_request"], 1)

    def test_required_fields_and_contract_types_are_enforced(self):
        for field in ("job_id", "repository", "commit_sha", "mode"):
            with self.subTest(field=field):
                job = VALID_JOB.copy()
                del job[field]
                with self.assertRaises(ValueError):
                    validate_review_job(job)

        for invalid in (
            {**VALID_JOB, "pull_request": True},
            {**VALID_JOB, "pull_request": 1.5},
            {**VALID_JOB, "pull_request": float("nan")},
            {**VALID_JOB, "pull_request": float("inf")},
            {**VALID_JOB, "files": "server.py"},
            {**VALID_JOB, "mode": "unknown"},
            {**VALID_JOB, "mode": []},
            {**VALID_JOB, "mode": {}},
            {**VALID_JOB, "unexpected": "value"},
            {**VALID_JOB, "commit_sha": "short"},
        ):
            with self.subTest(invalid=invalid):
                with self.assertRaises(ValueError):
                    validate_review_job(invalid)

    def test_files_are_bounded_and_must_be_strings(self):
        with self.assertRaises(ValueError):
            validate_review_job({**VALID_JOB, "files": ["ok.py", 7]})
        self.assertEqual(len(validate_review_job({**VALID_JOB, "files": ["a"] * 1001})["files"]), 1001)

    def test_bug_bank_hints_valid_cases_are_accepted(self):
        self.assertNotIn("bug_bank_hints", validate_review_job(VALID_JOB))
        empty = validate_review_job({**VALID_JOB, "bug_bank_hints": []})
        self.assertEqual(empty["bug_bank_hints"], [])
        five = validate_review_job({**VALID_JOB, "bug_bank_hints": [VALID_HINT] * 5})
        self.assertEqual(len(five["bug_bank_hints"]), 5)
        self.assertEqual(five["bug_bank_hints"][0], VALID_HINT)
        # Exactly 4500 total characters across 5 hints (900 chars per hint).
        at_total_cap = {
            "class": "c" * 120,
            "trigger": "t" * 240,
            "guard_missing": "g" * 240,
            "example": "e" * 240,
            "trap": "p" * 60,
        }
        validated = validate_review_job({**VALID_JOB, "bug_bank_hints": [at_total_cap] * 5})
        self.assertEqual(len(validated["bug_bank_hints"]), 5)
        curated = {
            **VALID_HINT,
            "category": "resource-lifecycle",
            "root_cause": "close error discarded after buffered writes",
            "fix_example": "err := f.Close(); return err",
        }
        validated = validate_review_job({**VALID_JOB, "bug_bank_hints": [curated]})
        self.assertEqual(validated["bug_bank_hints"][0], curated)

    def test_bug_bank_hints_invalid_cases_are_rejected(self):
        at_total_cap = {
            "class": "c" * 120,
            "trigger": "t" * 240,
            "guard_missing": "g" * 240,
            "example": "e" * 240,
            "trap": "p" * 60,
        }
        over_total_cap = {**at_total_cap, "trap": "p" * 61}
        invalid_cases = [
            None,
            "not-a-list",
            {},
            [VALID_HINT] * 6,
            ["not-a-dict"],
            [{**VALID_HINT, "provenance": {"repository": "org/repo"}}],
            [{**VALID_HINT, "id": "pb-01"}],
            [{**VALID_HINT, "extra": "nope"}],
            [{k: v for k, v in VALID_HINT.items() if k != "trap"}],
            [{**VALID_HINT, "class": ""}],
            [{**VALID_HINT, "trigger": "   \t\n  "}],
            [{**VALID_HINT, "class": 123}],
            [{**VALID_HINT, "class": "c" * 121}],
            [{**VALID_HINT, "trigger": "t" * 241}],
            [{**VALID_HINT, "guard_missing": "g" * 241}],
            [{**VALID_HINT, "example": "e" * 241}],
            [{**VALID_HINT, "trap": "p" * 241}],
            [at_total_cap, at_total_cap, at_total_cap, at_total_cap, over_total_cap],
            [{**VALID_HINT, "category": "security"}],
            [{**VALID_HINT, "category": "performance", "root_cause": "r", "fix_example": "f"}],
            [{**VALID_HINT, "root_cause": "r", "fix_example": "f"}],
            [{**VALID_HINT, "category": ["security"], "root_cause": "r", "fix_example": "f"}],
        ]
        for hints in invalid_cases:
            with self.subTest(hints=hints):
                with self.assertRaisesRegex(InvalidReviewJob, "invalid bug_bank_hints"):
                    validate_review_job({**VALID_JOB, "bug_bank_hints": hints})


class HTTPTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = RequestTimeoutHTTPServer(("127.0.0.1", 0), Handler)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.port = cls.server.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join(timeout=2)

    def request(self, method, path, body=None, headers=None):
        connection = HTTPConnection("127.0.0.1", self.port, timeout=2)
        connection.request(method, path, body=body, headers=headers or {})
        response = connection.getresponse()
        payload = response.read()
        connection.close()
        return response.status, json.loads(payload)

    def wait_for_idle_slots(self):
        deadline = time.monotonic() + 2
        while self.server._concurrency_slots._value != self.server.max_workers:
            if time.monotonic() >= deadline:
                self.fail("server did not release all concurrency slots")
            time.sleep(0.01)

    def test_health_endpoint(self):
        status, payload = self.request("GET", "/healthz")
        self.assertEqual(status, 200)
        self.assertEqual(payload, {"service": "ai-python", "status": "ok"})

    def test_valid_analysis_is_deterministic_and_contract_compatible(self):
        body = json.dumps(VALID_JOB).encode()
        headers = {"Content-Type": "application/json", "Content-Length": str(len(body))}
        first = self.request("POST", "/v1/analyze", body, headers)
        second = self.request("POST", "/v1/analyze", body, headers)
        self.assertEqual(first, second)
        self.assertEqual(
            first,
            (200, {"job_id": "job-123", "status": "completed", "findings": [], "model_status": "skipped"}),
        )

    def test_aggregate_content_limit_is_rejected_at_acceptance(self):
        # Three individually valid 140000-char excerpts (420000 total)
        # exceed the shared 400000 aggregate limit: HTTP 400, no provider
        # request.
        job = {
            **VALID_JOB,
            "contents": [
                {"path": f"f{i}.py", "content": "x" * 140_000} for i in range(3)
            ],
        }
        body = json.dumps(job).encode()
        provider_calls = []

        def fake_run(job_arg):
            provider_calls.append(job_arg)
            return {"job_id": job_arg["job_id"], "status": "completed", "findings": []}

        with mock.patch("server.PIPELINE") as pipeline:
            pipeline.run.side_effect = fake_run
            status, payload = self.request(
                "POST", "/v1/analyze", body, {"Content-Length": str(len(body))}
            )
        self.assertEqual(status, 400)
        self.assertEqual(payload, {"error": "invalid review job"})
        self.assertEqual(provider_calls, [])

    def test_duplicate_contents_paths_are_rejected_at_acceptance(self):
        job = {
            **VALID_JOB,
            "job_id": "dup-paths",
            "contents": [
                {"path": "a.py", "content": "x = 1\n"},
                {"path": "a.py", "content": "y = 2\n"},
            ],
        }
        with self.assertRaises(ValueError):
            validate_review_job(job)
        body = json.dumps(job).encode()
        status, payload = self.request(
            "POST", "/v1/analyze", body, {"Content-Length": str(len(body))}
        )
        self.assertEqual(status, 400)
        self.assertEqual(payload, {"error": "invalid review job"})

    def test_aggregate_content_limit_boundary_is_accepted(self):
        # Exactly 400000 total chars (two files at the 200000 per-file cap)
        # stays valid.
        job = {
            **VALID_JOB,
            "contents": [
                {"path": "a.py", "content": "x" * 200_000},
                {"path": "b.py", "content": "y" * 200_000},
            ],
        }
        validated = validate_review_job(job)
        self.assertEqual(sum(len(c["content"]) for c in validated["contents"]), 400_000)

    def test_contents_file_count_boundary(self):
        # Exactly 50 files stay valid; one more is rejected at acceptance.
        job = {
            **VALID_JOB,
            "contents": [
                {"path": f"f{i}.py", "content": "x = 1\n"} for i in range(50)
            ],
        }
        validated = validate_review_job(job)
        self.assertEqual(len(validated["contents"]), 50)
        job = {
            **VALID_JOB,
            "contents": [
                {"path": f"f{i}.py", "content": "x = 1\n"} for i in range(51)
            ],
        }
        with self.assertRaises(ValueError):
            validate_review_job(job)

    def test_surrogate_job_id_is_escaped_in_response(self):
        job = {**VALID_JOB, "job_id": "job-\ud800"}
        body = json.dumps(job).encode()
        status, payload = self.request(
            "POST", "/v1/analyze", body, {"Content-Length": str(len(body))}
        )
        self.assertEqual(status, 200)
        self.assertEqual(payload["job_id"], "job-\ud800")

    def test_malformed_and_invalid_requests_are_rejected_without_details(self):
        cases = (b"not-json", b"[]", json.dumps({"job_id": "only"}).encode())
        for body in cases:
            with self.subTest(body=body):
                status, payload = self.request(
                    "POST", "/v1/analyze", body, {"Content-Length": str(len(body))}
                )
                self.assertEqual(status, 400)
                self.assertEqual(payload, {"error": "invalid review job"})

    def test_non_string_mode_returns_json_error(self):
        for mode in ([], {}):
            with self.subTest(mode=mode):
                body = json.dumps({**VALID_JOB, "mode": mode}).encode()
                status, payload = self.request(
                    "POST", "/v1/analyze", body, {"Content-Length": str(len(body))}
                )
                self.assertEqual(status, 400)
                self.assertEqual(payload, {"error": "invalid review job"})

    def test_oversized_request_is_rejected(self):
        with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
            connection.sendall(
                (
                    "POST /v1/analyze HTTP/1.1\r\n"
                    "Host: 127.0.0.1\r\n"
                    f"Content-Length: {MAX_BODY_BYTES + 1}\r\n"
                    "\r\n"
                ).encode()
            )
            connection.shutdown(socket.SHUT_WR)
            response = b""
            while True:
                chunk = connection.recv(4096)
                if not chunk:
                    break
                response += chunk
        status_line, _, response_body = response.partition(b"\r\n\r\n")
        self.assertEqual(int(status_line.split()[1]), 413)
        self.assertIn(b'{"error":"request too large"}', response_body)

    def test_duplicate_content_length_headers_are_rejected_even_when_identical(self):
        body = json.dumps(VALID_JOB).encode()
        with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
            connection.sendall(
                (
                    "POST /v1/analyze HTTP/1.1\r\n"
                    "Host: 127.0.0.1\r\n"
                    f"Content-Length: {len(body)}\r\n"
                    f"Content-Length: {len(body)}\r\n"
                    "\r\n"
                ).encode()
                + body
            )
            response = b""
            while True:
                chunk = connection.recv(4096)
                if not chunk:
                    break
                response += chunk
        self.assertEqual(int(response.split(b" ", 2)[1]), 400)
        self.assertIn(b'{"error":"invalid review job"}', response)

    def test_content_length_must_use_ascii_digits(self):
        body = json.dumps(VALID_JOB).encode()
        status, payload = self.request(
            "POST", "/v1/analyze", body, {"Content-Length": f"+{len(body)}"}
        )
        self.assertEqual(status, 400)
        self.assertEqual(payload, {"error": "invalid review job"})

    def test_server_has_bounded_concurrency_slots(self):
        self.assertEqual(self.server.max_workers, 32)
        self.wait_for_idle_slots()
        self.assertEqual(self.server._concurrency_slots._value, 32)

    def test_server_rejects_requests_when_all_concurrency_slots_are_exhausted(self):
        self.wait_for_idle_slots()
        acquired = []
        try:
            acquired = [
                self.server._concurrency_slots.acquire(blocking=False)
                for _ in range(self.server.max_workers)
            ]
            self.assertTrue(all(acquired))
            with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
                connection.sendall(b"GET /healthz HTTP/1.0\r\nHost: localhost\r\n\r\n")
                response = b""
                while True:
                    chunk = connection.recv(4096)
                    if not chunk:
                        break
                    response += chunk
            self.assertIn(b"HTTP/1.0 200 OK", response)
            self.assertIn(b'{"service":"ai-python","status":"ok"}', response)
        finally:
            for slot in acquired:
                if slot:
                    self.server._concurrency_slots.release()

    def test_non_liveness_requests_are_rejected_when_all_slots_are_exhausted(self):
        self.wait_for_idle_slots()
        acquired = []
        try:
            acquired = [
                self.server._concurrency_slots.acquire(blocking=False)
                for _ in range(self.server.max_workers)
            ]
            self.assertTrue(all(acquired))
            with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
                connection.sendall(b"GET /v1/unknown HTTP/1.0\r\nHost: localhost\r\n\r\n")
                response = b""
                while True:
                    chunk = connection.recv(4096)
                    if not chunk:
                        break
                    response += chunk
            self.assertIn(b"HTTP/1.0 503 Service Unavailable", response)
            self.assertIn(b'{"error":"server busy"}', response)
        finally:
            for slot in acquired:
                if slot:
                    self.server._concurrency_slots.release()

    def test_health_bypasses_saturated_general_classifier_queue(self):
        queued_peer, queued_server = socket.socketpair()
        enqueued = False
        try:
            self.server._classification_queue.put_nowait((queued_server, ("queued", 0)))
            enqueued = True
            with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
                connection.sendall(b"GET /healthz HTTP/1.0\r\nHost: localhost\r\n\r\n")
                response = b""
                while True:
                    chunk = connection.recv(4096)
                    if not chunk:
                        break
                    response += chunk
            self.assertIn(b"HTTP/1.0 200 OK", response)
            self.assertIn(b'{"service":"ai-python","status":"ok"}', response)
        finally:
            queued_peer.close()
            if not enqueued:
                queued_server.close()

    def test_classifier_survives_dispatch_failure_and_releases_slot(self):
        failures = [RuntimeError("dispatch failed") for _ in range(self.server.general_dispatcher_workers)]
        with mock.patch.object(ThreadingHTTPServer, "process_request", side_effect=failures):
            for _ in range(self.server.general_dispatcher_workers):
                with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
                    connection.sendall(b"GET /v1/unknown HTTP/1.0\r\nHost: localhost\r\n\r\n")
                    response = read_until_eof(connection)
                self.assertIn(b"HTTP/1.0 503 Service Unavailable", response)
        status, payload = self.request("GET", "/v1/unknown")
        self.assertEqual((status, payload), (404, {"error": "not found"}))
        self.wait_for_idle_slots()

    def test_idle_connection_without_bytes_does_not_block_accept_loop(self):
        idle = socket.create_connection(("127.0.0.1", self.port), timeout=2)
        try:
            started = time.monotonic()
            status, payload = self.request("GET", "/healthz")
            elapsed = time.monotonic() - started
            self.assertEqual((status, payload), (200, {"service": "ai-python", "status": "ok"}))
            self.assertLess(elapsed, 0.5)
        finally:
            idle.close()

    def test_idle_partial_connection_does_not_block_accept_loop_progress(self):
        idle = socket.create_connection(("127.0.0.1", self.port), timeout=2)
        try:
            idle.sendall(b"GET /healthz HTTP/1.1")
            started = time.monotonic()
            status, payload = self.request("GET", "/healthz")
            elapsed = time.monotonic() - started
            self.assertEqual((status, payload), (200, {"service": "ai-python", "status": "ok"}))
            self.assertLess(elapsed, 0.5)
        finally:
            idle.close()

    def test_partial_health_request_is_classified_with_bounded_read(self):
        connection = socket.create_connection(("127.0.0.1", self.port), timeout=2)
        try:
            connection.sendall(b"GET /healthz HTTP/1.1\r\nHost: localhost")
            connection.sendall(b"\r\n\r\n")
            response = b""
            while True:
                chunk = connection.recv(4096)
                if not chunk:
                    break
                response += chunk
            self.assertIn(b"HTTP/1.0 200 OK", response)
            self.assertIn(b'{"service":"ai-python","status":"ok"}', response)
        finally:
            connection.close()

    def test_delayed_health_fragment_bypasses_saturated_general_admission(self):
        self.wait_for_idle_slots()
        acquired = [
            self.server._concurrency_slots.acquire(blocking=False)
            for _ in range(self.server.max_workers)
        ]
        connection = socket.create_connection(("127.0.0.1", self.port), timeout=2)
        finisher = None
        try:
            self.assertTrue(all(acquired))
            connection.sendall(b"GET /he")

            def finish_request() -> None:
                time.sleep(0.2)
                try:
                    connection.sendall(b"althz HTTP/1.1\r\nHost: localhost\r\n\r\n")
                except OSError:
                    pass

            finisher = threading.Thread(target=finish_request, daemon=True)
            finisher.start()
            response = read_until_eof(connection)
            self.assertIn(b"HTTP/1.0 200 OK", response)
            self.assertIn(b'{"service":"ai-python","status":"ok"}', response)
        finally:
            connection.close()
            if finisher is not None:
                finisher.join(timeout=1)
            for slot in acquired:
                if slot:
                    self.server._concurrency_slots.release()

    def test_incomplete_health_heads_do_not_consume_health_slots(self):
        old_timeout = self.server.partial_request_timeout
        self.server.partial_request_timeout = 0.2
        connections = []
        try:
            for _ in range(self.server.health_workers):
                connection = socket.create_connection(("127.0.0.1", self.port), timeout=2)
                connection.sendall(b"GET /healthz HTTP/1.1\r\nHost: localhost")
                connections.append(connection)
            time.sleep(0.05)
            status, payload = self.request("GET", "/healthz")
            self.assertEqual((status, payload), (200, {"service": "ai-python", "status": "ok"}))
        finally:
            self.server.partial_request_timeout = old_timeout
            for connection in connections:
                connection.close()

    def test_fragmented_health_request_bypasses_saturated_general_admission(self):
        self.wait_for_idle_slots()
        acquired = []
        try:
            acquired = [
                self.server._concurrency_slots.acquire(blocking=False)
                for _ in range(self.server.max_workers)
            ]
            self.assertTrue(all(acquired))
            with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
                connection.sendall(b"GET /he")
                time.sleep(0.02)
                connection.sendall(b"althz HTTP/1.0\r\nHost: localhost\r\n\r\n")
                response = read_until_eof(connection)
            self.assertIn(b"HTTP/1.0 200 OK", response)
            self.assertIn(b'{"service":"ai-python","status":"ok"}', response)
        finally:
            for slot in acquired:
                if slot:
                    self.server._concurrency_slots.release()

    def test_shutdown_completes_when_admission_is_full(self):
        server = RequestTimeoutHTTPServer(("127.0.0.1", 0), Handler)
        serving_thread = threading.Thread(target=server.serve_forever, daemon=True)
        serving_thread.start()
        acquired = []
        shutdown_thread = None
        admission_started = threading.Event()

        class AdmissionProbe:
            def __init__(self, semaphore):
                self.semaphore = semaphore

            def acquire(self, *args, **kwargs):
                admission_started.set()
                return self.semaphore.acquire(*args, **kwargs)

            def release(self):
                self.semaphore.release()

        try:
            acquired = [
                server._concurrency_slots.acquire(blocking=False)
                for _ in range(server.max_workers)
            ]
            self.assertTrue(all(acquired))
            server._concurrency_slots = AdmissionProbe(server._concurrency_slots)
            with socket.create_connection(server.server_address, timeout=2) as connection:
                connection.sendall(b"GET /v1/unknown HTTP/1.0\r\nHost: localhost\r\n\r\n")
                self.assertTrue(admission_started.wait(timeout=1))
                shutdown_thread = threading.Thread(target=server.shutdown)
                shutdown_thread.start()
                shutdown_thread.join(timeout=1)
                self.assertFalse(shutdown_thread.is_alive())
                response = read_until_eof(connection)
            self.assertIn(b"HTTP/1.0 503 Service Unavailable", response)
            self.assertIn(b'{"error":"server busy"}', response)
        finally:
            if shutdown_thread is not None and shutdown_thread.is_alive():
                server.shutdown()
            for slot in acquired:
                if slot:
                    server._concurrency_slots.release()
            server.server_close()
            serving_thread.join(timeout=2)
            self.assertFalse(serving_thread.is_alive())

    def test_shutdown_is_bounded_with_idle_partial_connection(self):
        server = RequestTimeoutHTTPServer(("127.0.0.1", 0), Handler)
        serving_thread = threading.Thread(target=server.serve_forever, daemon=True)
        serving_thread.start()
        connection = socket.create_connection(server.server_address, timeout=2)
        try:
            connection.sendall(b"GET /healthz")
            started = time.monotonic()
            server.shutdown()
            server.server_close()
            self.assertLess(time.monotonic() - started, 1.0)
            serving_thread.join(timeout=1)
            self.assertFalse(serving_thread.is_alive())
        finally:
            connection.close()

    def test_unknown_route_is_not_found(self):
        status, payload = self.request("POST", "/v1/unknown", b"{}", {"Content-Length": "2"})
        self.assertEqual(status, 404)
        self.assertEqual(payload, {"error": "not found"})

    def test_analyze_accepts_valid_bug_bank_hints_and_rejects_provenance(self):
        valid_body = json.dumps({**VALID_JOB, "bug_bank_hints": [VALID_HINT]}).encode()
        status, payload = self.request(
            "POST", "/v1/analyze", valid_body, {"Content-Length": str(len(valid_body))}
        )
        self.assertEqual(status, 200)
        self.assertEqual(payload["status"], "completed")

        bad_body = json.dumps(
            {**VALID_JOB, "bug_bank_hints": [{**VALID_HINT, "provenance": {"source": "audit"}}]}
        ).encode()
        provider_calls = []
        with mock.patch("server.PIPELINE") as pipeline:
            pipeline.run.side_effect = lambda j: provider_calls.append(j)
            status, payload = self.request(
                "POST", "/v1/analyze", bad_body, {"Content-Length": str(len(bad_body))}
            )
        self.assertEqual(status, 400)
        self.assertEqual(payload, {"error": "invalid review job"})
        self.assertEqual(provider_calls, [])

    def test_analyze_accepts_and_validates_context_files_and_diff_context(self):
        valid_body = json.dumps(
            {
                **VALID_JOB,
                "context_files": [{"path": "src/tokens.css", "content": ":root { --bg: #050505; }\n"}],
                "diff_context": "=== src/tokens.css ===\n-  --bg: #ffffff;\n",
            }
        ).encode()
        status, payload = self.request(
            "POST", "/v1/analyze", valid_body, {"Content-Length": str(len(valid_body))}
        )
        self.assertEqual(status, 200)
        self.assertEqual(payload["status"], "completed")

        invalid_payloads = [
            {**VALID_JOB, "context_files": "not-a-list"},
            {**VALID_JOB, "context_files": [{"path": "a.ts", "content": "x"}, {"path": "a.ts", "content": "y"}]},
            {**VALID_JOB, "context_files": [{"path": "a.ts\n--- injected ---", "content": "x"}]},
            {**VALID_JOB, "context_files": [{"path": "a.ts", "content": "x", "extra": 1}]},
            {**VALID_JOB, "diff_context": 123},
            {**VALID_JOB, "diff_context": "x" * 65_537},
        ]
        for bad in invalid_payloads:
            body = json.dumps(bad).encode()
            status, payload = self.request("POST", "/v1/analyze", body, {"Content-Length": str(len(body))})
            self.assertEqual(status, 400)
            self.assertEqual(payload, {"error": "invalid review job"})

    def test_absolute_form_target_is_not_routed_to_analysis(self):
        body = json.dumps(VALID_JOB).encode()
        with socket.create_connection(("127.0.0.1", self.port), timeout=2) as connection:
            connection.sendall(
                (
                    f"POST http://127.0.0.1:{self.port}/v1/analyze HTTP/1.1\r\n"
                    "Host: 127.0.0.1\r\n"
                    f"Content-Length: {len(body)}\r\n"
                    "\r\n"
                ).encode()
                + body
            )
            response = b""
            while True:
                chunk = connection.recv(4096)
                if not chunk:
                    break
                response += chunk
        self.assertIn(b"HTTP/1.0 404 Not Found", response)
        self.assertIn(b'{"error":"not found"}', response)


class PipelineBudgetTests(unittest.TestCase):
    def test_pipeline_budget_stays_above_the_adapter_socket_timeout(self):
        env = {
            "VERIFORGE_AI_MODEL_BASE_URL": "https://api.meta.ai/v1",
            "VERIFORGE_AI_MODEL_NAME": "muse-ember-1.1",
            "VERIFORGE_AI_MODEL_API_KEY": "test-key",
        }
        with mock.patch.dict(os.environ, env, clear=False):
            from server import _build_pipeline

            pipeline = _build_pipeline()
        self.assertIsNotNone(pipeline.adapter)
        self.assertGreater(
            pipeline.config.timeout_seconds,
            pipeline.adapter.request_timeout_seconds,
            "the guard refuses every attempt whose socket timeout exceeds the pipeline budget",
        )


    def test_escape_log_controls_neutralizes_terminal_and_newline_injections(self):
        from server import _escape_log_controls

        raw = "GET /\x1b[31mred\r\nFAKE LOG\x07 HTTP/1.1"
        escaped = _escape_log_controls(raw)
        self.assertNotIn("\x1b", escaped)
        self.assertNotIn("\r", escaped)
        self.assertNotIn("\n", escaped)
        self.assertNotIn("\x07", escaped)
        self.assertIn("\\x1b", escaped)
        self.assertIn("\\r\\n", escaped)


if __name__ == "__main__":
    unittest.main()
