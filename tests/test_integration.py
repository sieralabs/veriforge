"""Local cross-service smoke tests using only synthetic requests and local processes."""

from __future__ import annotations

import json
import errno
import os
import signal
import socket
import subprocess
import tempfile
import sys
import time
import unittest
from contextlib import contextmanager
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import Request, urlopen

if __package__:
    from tests.contract_validator import validate_instance
else:
    from contract_validator import validate_instance

ROOT = Path(__file__).resolve().parents[1]
HARNESS_TIMEOUT_SECONDS = float(os.getenv("VERIFORGE_INTEGRATION_TIMEOUT", "90"))
SERVICE_DEFINITIONS = {
    "platform": (["go", "run", "."], ROOT / "services/platform-go", "VERIFORGE_PLATFORM_PORT"),
    "ai": (["python3", "server.py"], ROOT / "services/ai-python", "VERIFORGE_AI_PORT"),
    "security": (["cargo", "run", "--locked"], ROOT / "services/security-rust", "VERIFORGE_SECURITY_PORT"),
}
SERVICES: dict[str, tuple[str, list[str], Path]] = {}
# The platform worker POSTs to the AI analyze endpoint; the default in
# services/platform-go (http://ai:8090/v1/analyze) only resolves inside the
# staging compose network, so the harness points it at the allocated local
# AI port. configure_services() builds the URL once the ports are known.
AI_ANALYZE_ENV: dict[str, str] = {}


def ai_analyze_env(ports: dict[str, int]) -> dict[str, str]:
    return {"VERIFORGE_AI_ANALYZE_URL": f"http://127.0.0.1:{ports['ai']}/v1/analyze"}


SERVICE_ENV = {
    "platform": {
        "VERIFORGE_PLATFORM_STATE_PATH": "",
        "VERIFORGE_PLATFORM_AUTH_MODE": "enforced",
        "VERIFORGE_PLATFORM_AUTH_IDENTITIES": json.dumps([{
            "token": "integration-platform-token",
            "id": "integration-user",
            "tenant_id": "integration-tenant",
            "repository": "example/repository",
            "role": "owner",
        }]),
    },
    "security": {"VERIFORGE_SECURITY_TOKEN": "integration-test-token"},
    "ai": {"VERIFORGE_AI_MODEL_API_KEY": ""},
}


def allocate_ports(count: int, excluded: set[int] | None = None) -> list[int]:
    excluded = excluded or set()
    reservations = []
    try:
        while len(reservations) < count:
            reservation = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            reservation.bind(("127.0.0.1", 0))
            port = reservation.getsockname()[1]
            if port in excluded or any(port == existing.getsockname()[1] for existing in reservations):
                reservation.close()
                continue
            reservations.append(reservation)
        return [int(reservation.getsockname()[1]) for reservation in reservations]
    finally:
        for reservation in reservations:
            reservation.close()


def configure_services() -> dict[str, dict[str, str]]:
    explicit: dict[str, int] = {}
    for name, (_, _, env_name) in SERVICE_DEFINITIONS.items():
        value = os.getenv(env_name)
        if value:
            try:
                port = int(value)
            except ValueError as error:
                raise RuntimeError(f"{env_name} must be an integer between 1 and 65535") from error
            if not 1 <= port <= 65535:
                raise RuntimeError(f"{env_name} must be an integer between 1 and 65535")
            if port in explicit.values():
                raise RuntimeError(f"duplicate explicit service port: {port}")
            explicit[name] = port
    allocated = iter(allocate_ports(len(SERVICE_DEFINITIONS) - len(explicit), set(explicit.values())))
    ports = {
        name: explicit[name] if name in explicit else next(allocated)
        for name in SERVICE_DEFINITIONS
    }
    configured = {}
    AI_ANALYZE_ENV.clear()
    AI_ANALYZE_ENV.update(ai_analyze_env(ports))
    SERVICES.clear()
    for name, (command, cwd, env_name) in SERVICE_DEFINITIONS.items():
        SERVICES[name] = (f"http://127.0.0.1:{ports[name]}", command, cwd)
        configured[name] = {env_name: str(ports[name])}
    return configured

VALID_JOB = {
    "job_id": "integration-job",
    "repository": "example/repository",
    "commit_sha": "abcdef1234567",
    "mode": "review",
    "files": ["src/example.go"],
}

COMPLETE_TRUNCATION = {
    "truncated": False,
    "partial": False,
    "reasons": [],
    "limits": {"max_files": 50, "max_characters": 2000000, "max_chunks": 20},
    "files_received": 0,
    "files_reviewed": 0,
    "files_dropped": 0,
    "dropped_files": [],
    "dropped_files_omitted": 0,
    "partial_files": [],
    "partial_files_omitted": 0,
    "characters_received": 0,
    "characters_reviewed": 0,
    "characters_dropped": 0,
    "chunks_received": 0,
    "chunks_reviewed": 0,
    "chunks_dropped": 0,
    "received_counts_are_lower_bounds": False,
    "summary": "Complete review input: 0 of 0 files and 0 characters admitted within the review limits: 50 files, 2,000,000 characters, 20 chunks.",
}


def request_json(
    url: str,
    method: str = "GET",
    payload: object | None = None,
    headers: dict[str, str] | None = None,
    timeout: float = 3,
) -> tuple[int, object]:
    body = None if payload is None else json.dumps(payload).encode("utf-8")
    request = Request(url, data=body, method=method)
    if "/v1/reviews" in url and not any(name.lower() == "authorization" for name in (headers or {})):
        request.add_header("Authorization", "Bearer integration-platform-token")
        request.add_header("X-Veriforge-Tenant", "integration-tenant")
    if body is not None:
        request.add_header("Content-Type", "application/json")
    for name, value in (headers or {}).items():
        request.add_header(name, value)
    try:
        with urlopen(request, timeout=timeout) as response:
            return response.status, json.loads(response.read())
    except HTTPError as error:
        return error.code, json.loads(error.read())


def stderr_file(name: str):
    fd, path = tempfile.mkstemp(prefix=f"veriforge-{name}-", suffix=".stderr")
    os.close(fd)
    return open(path, "w+b")


def assert_ports_available() -> None:
    occupied = []
    for name, (base_url, _, _) in SERVICES.items():
        port = urlsplit(base_url).port
        if port is None:
            raise RuntimeError(f"service {name} has no configured port")
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as probe:
            probe.settimeout(0.2)
            if probe.connect_ex(("127.0.0.1", port)) == 0:
                occupied.append(f"{name}:{port}")
    if occupied:
        raise RuntimeError(f"service ports already occupied: {', '.join(occupied)}")


def wait_for_readiness(
    processes: dict[str, subprocess.Popen[bytes]],
    timeout_seconds: float,
    request_func=request_json,
) -> None:
    deadline = time.monotonic() + timeout_seconds
    pending = set(SERVICES)
    while pending:
        if time.monotonic() >= deadline:
            raise TimeoutError(f"services did not become healthy before global timeout: {sorted(pending)}")
        for name, process in processes.items():
            returncode = process.poll()
            if returncode is not None:
                stderr = getattr(process, "stderr", None)
                detail = ""
                if stderr is not None:
                    stderr.seek(0)
                    raw = stderr.read(8192)
                    if raw:
                        if isinstance(raw, bytes):
                            raw = raw.decode("utf-8", errors="replace")
                        detail = f"; stderr: {raw.strip()}"
                raise RuntimeError(f"{name} service exited before readiness completed: {returncode}{detail}")
        for name in tuple(pending):
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError(f"services did not become healthy before global timeout: {sorted(pending)}")
            try:
                status, payload = request_func(f"{SERVICES[name][0]}/healthz", timeout=remaining)
            except (URLError, TimeoutError, OSError, json.JSONDecodeError):
                continue
            if time.monotonic() >= deadline:
                raise TimeoutError(f"services did not become healthy before global timeout: {sorted(pending)}")
            if status == 200 and isinstance(payload, dict) and payload.get("status") == "ok":
                pending.remove(name)
        if pending:
            time.sleep(min(0.25, max(0, deadline - time.monotonic())))
    for name, process in processes.items():
        returncode = process.poll()
        if returncode is not None:
            stderr = getattr(process, "stderr", None)
            detail = ""
            if stderr is not None:
                stderr.seek(0)
                raw = stderr.read(8192)
                if raw:
                    if isinstance(raw, bytes):
                        raw = raw.decode("utf-8", errors="replace")
                    detail = f"; stderr: {raw.strip()}"
            raise RuntimeError(f"{name} service exited before readiness completed: {returncode}{detail}")


def process_group_exists(pgid: int) -> bool:
    proc_root = Path("/proc")
    if proc_root.is_dir():
        for _ in range(2):
            for entry in proc_root.iterdir():
                if not entry.name.isdigit():
                    continue
                try:
                    fields = (entry / "stat").read_bytes().rsplit(b") ", 1)[1].split()
                except OSError as error:
                    if error.errno in (errno.ENOENT, errno.ESRCH):
                        continue
                    try:
                        os.killpg(pgid, 0)
                    except ProcessLookupError:
                        continue
                    except PermissionError:
                        return True
                    return True
                except IndexError:
                    try:
                        os.killpg(pgid, 0)
                    except ProcessLookupError:
                        continue
                    except PermissionError:
                        return True
                    return True
                if len(fields) > 2 and fields[0] != b"Z" and fields[2] == str(pgid).encode():
                    return True
        return False
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    return True


def wait_for_process_group_exit(pgid: int, timeout: float) -> bool:
    deadline = time.monotonic() + timeout
    while process_group_exists(pgid):
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.05)
    return True


def terminate_process_groups(
    processes: list[subprocess.Popen[bytes]], grace_seconds: float = 5
) -> list[int]:
    """Stop every launched process group without letting one timeout abort cleanup."""
    unresolved: list[int] = []
    for process in processes:
        try:
            os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass

    for process in processes:
        try:
            process.wait(timeout=grace_seconds)
        except subprocess.TimeoutExpired:
            should_escalate = True
        else:
            should_escalate = process_group_exists(process.pid)
        if not should_escalate:
            if process.stderr is not None:
                process.stderr.close()
            continue
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        try:
            process.wait(timeout=grace_seconds)
        except subprocess.TimeoutExpired:
            pass
        if not wait_for_process_group_exit(process.pid, grace_seconds):
            unresolved.append(process.pid)
        if process.stderr is not None:
            process.stderr.close()
    return unresolved


@contextmanager
def sigint_blocked():
    previous_mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT})
    try:
        yield
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, previous_mask)


class ServiceSmokeTests(unittest.TestCase):
    processes: dict[str, subprocess.Popen[bytes]] = {}
    stderr_streams: dict[str, object] = {}

    @classmethod
    def setUpClass(cls) -> None:
        cls.processes = {}
        cls.stderr_streams = {}
        service_ports = configure_services()
        assert_ports_available()
        cls.addClassCleanup(cls.tearDownClass)
        try:
            for name, (_, command, cwd) in SERVICES.items():
                stderr = stderr_file(name)
                cls.processes[name] = subprocess.Popen(
                    command,
                    cwd=cwd,
                    env={
                        k: v
                        for k, v in {
                            **os.environ,
                            **SERVICE_ENV.get(name, {}),
                            **AI_ANALYZE_ENV,
                            **service_ports[name],
                            "GOTOOLCHAIN": "auto",
                        }.items()
                        if not (name == "ai" and k == "VERIFORGE_AI_MODEL_API_KEY")
                    },
                    stdout=subprocess.DEVNULL,
                    stderr=stderr,
                    start_new_session=True,
                )
                cls.stderr_streams[name] = stderr
            wait_for_readiness(cls.processes, HARNESS_TIMEOUT_SECONDS)
        except BaseException:
            with sigint_blocked():
                unresolved = terminate_process_groups(list(cls.processes.values()))
                if unresolved:
                    cls.processes = {
                        name: process
                        for name, process in cls.processes.items()
                        if process.pid in unresolved
                    }
                    raise RuntimeError(f"process groups survived startup cleanup: {unresolved}")
                cls.processes.clear()
                for stream in cls.stderr_streams.values():
                    stream.close()
                cls.stderr_streams.clear()
            raise

    @classmethod
    def tearDownClass(cls) -> None:
        with sigint_blocked():
            unresolved = terminate_process_groups(list(cls.processes.values()))
            if unresolved:
                cls.processes = {
                    name: process
                    for name, process in cls.processes.items()
                    if process.pid in unresolved
                }
                raise RuntimeError(f"process groups survived cleanup: {unresolved}")
            cls.processes.clear()
            for stream in cls.stderr_streams.values():
                stream.close()
            cls.stderr_streams.clear()

    def test_health_endpoints_report_service_status(self):
        for name, (base_url, _, _) in SERVICES.items():
            with self.subTest(service=name):
                status, payload = request_json(f"{base_url}/healthz")
                self.assertEqual(status, 200)
                self.assertIsInstance(payload, dict)
                self.assertEqual(payload["status"], "ok")

    def test_harness_detects_occupied_service_ports(self):
        with self.assertRaisesRegex(RuntimeError, "service ports already occupied"):
            assert_ports_available()

    def test_readiness_reports_dependency_failure(self):
        exited = subprocess.Popen([sys.executable, "-c", "raise SystemExit(17)"], start_new_session=True)
        try:
            with self.assertRaisesRegex(RuntimeError, "platform service exited before readiness completed: 17"):
                wait_for_readiness({"platform": exited}, 1, lambda _url, timeout: (503, {}))
        finally:
            terminate_process_groups([exited], grace_seconds=0.2)

    def test_platform_accepts_valid_job_and_returns_queued_result(self):
        status, payload = request_json(
            f"{SERVICES['platform'][0]}/v1/reviews", "POST", VALID_JOB
        )
        self.assertEqual(status, 202)
        validate_instance("review-result.schema.json", payload)
        self.assertEqual(payload, {"job_id": "integration-job", "status": "queued", "findings": [], "truncation": COMPLETE_TRUNCATION})

    def test_platform_worker_completes_review_via_ai_service(self):
        # End to end: submit through the platform, then poll the platform
        # status endpoint until the worker (aimed at the allocated AI
        # port) completes the review. The AI service runs without a model
        # key in this harness, so model_status must be "skipped".
        job = {**VALID_JOB, "job_id": "integration-worker-job"}
        status, payload = request_json(f"{SERVICES['platform'][0]}/v1/reviews", "POST", job)
        self.assertEqual(status, 202)
        validate_instance("review-result.schema.json", payload)
        self.assertEqual(
            payload, {"job_id": "integration-worker-job", "status": "queued", "findings": [], "truncation": COMPLETE_TRUNCATION}
        )
        deadline = time.monotonic() + 60
        result = None
        while time.monotonic() < deadline:
            status, payload = request_json(
                f"{SERVICES['platform'][0]}/v1/reviews/integration-worker-job"
            )
            self.assertEqual(status, 200)
            validate_instance("review-result.schema.json", payload)
            result = payload
            if payload.get("status") == "completed":
                break
            self.assertIn(payload.get("status"), ("queued", "running"))
            time.sleep(0.5)
        self.assertIsNotNone(result)
        self.assertEqual(result.get("status"), "completed", f"last payload: {result}")
        self.assertEqual(
            result,
            {
                "job_id": "integration-worker-job",
                "status": "completed",
                "findings": [],
                "model_status": "skipped",
                # Deterministic citation verification ran with no
                # findings: both counts are present at zero, so a client
                # can tell this checked-empty review from an unchecked one.
                "citations_verified": 0,
                "citations_dropped": 0,
                "truncation": COMPLETE_TRUNCATION,
            },
        )

    def test_ai_accepts_valid_job_and_returns_completed_result(self):
        status, payload = request_json(f"{SERVICES['ai'][0]}/v1/analyze", "POST", VALID_JOB)
        self.assertEqual(status, 200)
        validate_instance("review-result.schema.json", payload)
        self.assertEqual(payload, {"job_id": "integration-job", "status": "completed", "findings": [], "model_status": "skipped"})

    def test_malformed_json_is_rejected_by_http_boundaries(self):
        # The platform enforces auth before body decoding, so the same
        # malformed payload splits on authentication: an authenticated
        # request reaches the JSON decoder and gets 400, while an
        # unauthenticated one is rejected by auth with 403 first. The AI
        # service has no auth gate, so it always answers 400.
        malformed_cases = (
            ("platform", "reviews", 400, {
                "Authorization": "Bearer integration-platform-token",
                "X-Veriforge-Tenant": "integration-tenant",
            }),
            ("platform", "reviews", 403, {}),
            ("ai", "analyze", 400, {}),
        )
        for name, path, expected_status, headers in malformed_cases:
            request = Request(f"{SERVICES[name][0]}/v1/{path}", data=b"not-json", method="POST")
            request.add_header("Content-Type", "application/json")
            for header_name, header_value in headers.items():
                request.add_header(header_name, header_value)
            with self.subTest(service=name, authenticated=bool(headers)):
                try:
                    with urlopen(request, timeout=3) as response:
                        status = response.status
                except HTTPError as error:
                    status = error.code
                self.assertEqual(status, expected_status)

    def test_security_gateway_allows_safe_and_rejects_dangerous_command(self):
        base_url = SERVICES["security"][0]
        safe_status, safe_payload = request_json(
            f"{base_url}/v1/validate",
            "POST",
            {"command": "git diff --check"},
            {"Authorization": "Bearer integration-test-token"},
        )
        blocked_status, blocked_payload = request_json(
            f"{base_url}/v1/validate",
            "POST",
            {"command": "rm -rf /tmp/example"},
            {"Authorization": "Bearer integration-test-token"},
        )
        self.assertEqual(safe_status, 200)
        self.assertEqual(blocked_status, 200)
        self.assertEqual(safe_payload["allowed"], True)
        self.assertEqual(blocked_payload["allowed"], False)


class ProcessCleanupTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        if not Path("/proc/self/stat").is_file():
            raise unittest.SkipTest("process cleanup regression tests require procfs")

    @staticmethod
    def process_is_live(pid: int) -> bool:
        try:
            with open(f"/proc/{pid}/stat", encoding="ascii") as stat_file:
                state = stat_file.read().rsplit(") ", 1)[1].split(" ", 1)[0]
        except (FileNotFoundError, ProcessLookupError):
            return False
        if state == "Z":
            return False
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            return False
        return True

    def assert_process_exits(self, pid: int) -> None:
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            if not self.process_is_live(pid):
                return
            time.sleep(0.05)
        self.fail(f"cleanup left process {pid} running")

    def test_cleanup_terminates_descendant_after_launcher_exit(self):
        launcher = subprocess.Popen(
            [
                sys.executable,
                "-c",
                (
                    "import subprocess, sys, time; "
                    "child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)']); "
                    "print(child.pid, flush=True); time.sleep(0.1)"
                ),
            ],
            stdout=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        cleanup_complete = False
        try:
            child_pid = int(launcher.stdout.readline().strip())
            launcher.wait(timeout=2)
            cleanup_complete = not terminate_process_groups([launcher])
            self.assert_process_exits(child_pid)
        finally:
            if not cleanup_complete:
                terminate_process_groups([launcher], grace_seconds=0.2)
            if launcher.stdout is not None:
                launcher.stdout.close()

    def test_cleanup_escalates_to_sigkill_for_stuck_launcher(self):
        launcher = subprocess.Popen(
            [
                sys.executable,
                "-c",
                (
                    "import signal, subprocess, sys, time; "
                    "signal.signal(signal.SIGTERM, signal.SIG_IGN); "
                    "child = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)']); "
                    "print(child.pid, flush=True); time.sleep(30)"
                ),
            ],
            stdout=subprocess.PIPE,
            text=True,
            start_new_session=True,
        )
        cleanup_complete = False
        try:
            child_pid = int(launcher.stdout.readline().strip())
            cleanup_complete = not terminate_process_groups([launcher], grace_seconds=0.2)
            self.assert_process_exits(child_pid)
            self.assertIsNotNone(launcher.poll())
        finally:
            if not cleanup_complete:
                terminate_process_groups([launcher], grace_seconds=0.2)
            if launcher.stdout is not None:
                launcher.stdout.close()


if __name__ == "__main__":
    unittest.main()
