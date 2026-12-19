"""Isolated review-job execution pipeline for the Python AI service."""

from __future__ import annotations

import dataclasses
import math
import queue
import re
import threading
from collections.abc import Mapping
from typing import Any, Protocol

from secret_redaction import env_reference_span, is_safe_assignment_value, redact_comprehensive

# The review wait derived from the provider timeout is capped so a
# misconfigured provider budget cannot hold a worker slot for an unbounded
# time. The provider timeout itself is bounded the same way in the adapter.
MAX_TIMEOUT_SECONDS = 3600.0
PIPELINE_HEADROOM_SECONDS = 30.0
MAX_PROVIDER_TIMEOUT_SECONDS = MAX_TIMEOUT_SECONDS - PIPELINE_HEADROOM_SECONDS


class ReviewModelAdapter(Protocol):
    # Adapters that perform blocking network I/O expose the socket timeout
    # so the pipeline can keep it at or below the remaining attempt budget.
    request_timeout_seconds: float | None

    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        """Return contract-compatible findings for a validated job."""


class ModelAdapterError(RuntimeError):
    """An expected adapter failure which is safe to expose after redaction."""

    def __init__(self, code: str, message: str, *, retryable: bool = True) -> None:
        super().__init__(message)
        self.code = code
        self.retryable = retryable


class AttemptInFlightError(ModelAdapterError):
    """A provider attempt for the same job is already outstanding.

    Raised instead of starting a second concurrent attempt for one job, so
    a slow provider call cannot overlap its own retry or outlive the
    pipeline deadline unnoticed.
    """

    def __init__(self, message: str = "model attempt already in flight for this job") -> None:
        super().__init__("adapter_attempt_in_flight", message, retryable=False)


class DeterministicFallbackAdapter:
    request_timeout_seconds = None

    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        del job
        return []


@dataclasses.dataclass(frozen=True)
class PipelineConfig:
    timeout_seconds: float = 2.0
    max_retries: int = 1

    def __post_init__(self) -> None:
        if not (self.timeout_seconds > 0 and math.isfinite(self.timeout_seconds)):
            raise ValueError("timeout_seconds must be positive and finite")
        if self.timeout_seconds > MAX_TIMEOUT_SECONDS:
            raise ValueError("timeout_seconds must be at most one hour")
        if self.max_retries < 0 or self.max_retries > 3:
            raise ValueError("max_retries must be between 0 and 3")


_SENSITIVE_KEY = re.compile(
    r"(?:secret|token|credential|password|passwd|api[_-]?key|authorization|private[_-]?key|"
    r"access[_-]?key|environment[_-]?variable|env(?:ironment)?[_-]?var)", re.I
)
_SENSITIVE_ASSIGNMENT_KEY = re.compile(
    r'^(?:auth[_-]?token|secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key'
    r'|[a-z0-9_]+_(?:token|secret|password|passwd|key)'
    r'|[a-z0-9_]*?(?:api[_-]?key|access[_-]?key|private[_-]?key|token|secret|password|passwd)|(?-i:[a-z0-9_]*?Key))$',
    re.I,
)
_CANDIDATE_ASSIGNMENT_PREFIX = re.compile(r"""(["']?)\b([A-Za-z0-9_-]+)\b\1(\s*[:=]\s*)""")
_DIGEST_AUTHORIZATION = re.compile(
    r'''(?i)(["']?\bauthorization["']?\s*[:=]\s*)'''
    r'''(Digest\b(?:\s+[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+)'''
    r'''(?:\s*,\s*[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+))*)?)'''
)
_AUTHORIZATION = re.compile('(?i)(["\\\']?\\bauthorization["\\\']?\\s*[:=]\\s*)("""(?:\\\\[\\s\\S]|(?!""")[^\\\\])*?"""|\'\'\'(?:\\\\[\\s\\S]|(?!\'\'\')[^\\\\])*?\'\'\'|"""[\\s\\S]*\\Z|\'\'\'[\\s\\S]*\\Z|"(?:\\\\[\\s\\S]|[^"\\\\])*"|\'(?:\\\\[\\s\\S]|[^\'\\\\])*\'|(?:(?:bearer|basic|token|negotiate|oauth)\\s+)?[^\\s,;}]+)')
# A bearer-like credential is one contiguous non-whitespace value. It may be
# embedded in a diagnostic label (for example, ``api_bearer``), so no leading
# word boundary is required; punctuation remains part of the opaque value.
_BEARER = re.compile(r'''(?i)(bearer\s+)\S+''')

_LINE_BREAK = re.compile(r"\r\n|[\n\r\v\f\x1c\x1d\x1e\x85\u2028\u2029]")

def _preserved_breaks(text: str) -> str:
    """Return every splitlines() separator in *text*, joined so that
    _numbered (which numbers with splitlines()) sees the same lines."""
    return "".join(chr(10) for _ in _LINE_BREAK.findall(text))

def redact_sensitive(value: Any) -> Any:
    """Return a JSON-like value with secrets redacted.

    Masks secret-bearing keys, credential assignments, authorization
    and bearer values, known token formats, PEM private keys, URL
    passwords, and secret-shaped plain string literals. Placeholder
    and environment-lookup traps are preserved. See
    ``secret_redaction`` for the detection tiers and honest limits.
    """
    if isinstance(value, Mapping):
        return {
            str(key): "[REDACTED]" if _SENSITIVE_KEY.search(str(key)) else redact_sensitive(item)
            for key, item in value.items()
        }
    if isinstance(value, list):
        return [redact_sensitive(item) for item in value]
    if isinstance(value, tuple):
        return tuple(redact_sensitive(item) for item in value)
    if isinstance(value, str):
        def mask_authorization(match: re.Match[str]) -> str:
            prefix, credential = match.groups()
            nl = chr(10)
            if credential[:3] in {chr(34) * 3, chr(39) * 3}:
                closed = len(credential) >= 6 and credential[-3:] == credential[:3]
                inner = credential[3:-3] if closed else credential[3:]
                closing = credential[-3:] if closed else ''
                preserved = _preserved_breaks(inner)
                tail = closing if closing else ("x" if preserved and not credential.endswith(tuple(_LINE_BREAK.findall(credential)[-1:]) or ("\n",)) else "")
                return prefix + credential[:3] + "[REDACTED]" + preserved + tail
            preserved = _preserved_breaks(credential)
            if credential[:1] in {chr(34), chr(39)} and credential[-1:] == credential[:1]:
                return prefix + credential[:1] + "[REDACTED]" + preserved + credential[:1]
            return prefix + "[REDACTED]" + preserved

        def _consume_assignment_value(text: str, start: int) -> int:
            n = len(text)
            j = start
            while j < n:
                ch = text[j]
                if ch in ('"', "'"):
                    if j + 2 < n and text[j : j + 3] == ch * 3:
                        quote3 = ch * 3
                        j += 3
                        while j < n:
                            if text[j] == "\\" and j + 1 < n:
                                j += 2
                                continue
                            if text[j : j + 3] == quote3:
                                j += 3
                                break
                            j += 1
                        continue
                    quote = ch
                    j += 1
                    while j < n:
                        if text[j] == "\\" and j + 1 < n:
                            j += 2
                            continue
                        if text[j] == quote:
                            j += 1
                            break
                        j += 1
                    continue
                if ch.isspace() or ch == ";":
                    break
                if j > start and text[j - 1] in ('"', "'") and ch in ",)}]":
                    break
                j += 1
            return j

        def _redact_assignments(text: str) -> str:
            out: list[str] = []
            pos = 0
            n = len(text)
            for match in _CANDIDATE_ASSIGNMENT_PREFIX.finditer(text):
                if match.start() < pos:
                    continue
                if not _SENSITIVE_ASSIGNMENT_KEY.match(match.group(2)):
                    continue
                val_start = match.end()
                if val_start >= n:
                    continue
                env_end = env_reference_span(text, val_start)
                if env_end > val_start:
                    # Environment lookup trap: preserve verbatim so the
                    # reviewer can see no literal secret is present. A
                    # fallback literal after the lookup is still scanned
                    # by the comprehensive pass below.
                    out.append(text[pos:env_end])
                    pos = env_end
                    continue
                val_end = _consume_assignment_value(text, val_start)
                if val_end <= val_start:
                    continue
                credential = text[val_start:val_end]
                if is_safe_assignment_value(credential):
                    # Placeholder / null / dotted-reference trap.
                    out.append(text[pos:val_end])
                    pos = val_end
                    continue
                newlines = _preserved_breaks(credential)
                out.append(text[pos:val_start])
                if credential[:3] in {chr(34) * 3, chr(39) * 3}:
                    closing = credential[-3:] if len(credential) >= 6 and credential[-3:] == credential[:3] else ""
                    tail = closing if closing else ("x" if newlines and not credential.endswith(("\n", "\r")) else "")
                    out.append(f"{credential[:3]}[REDACTED]{newlines}{tail}")
                else:
                    out.append(f"[REDACTED]{newlines}")
                pos = val_end
            if not out:
                return text
            out.append(text[pos:])
            return "".join(out)

        result = _DIGEST_AUTHORIZATION.sub(mask_authorization, value)
        result = _AUTHORIZATION.sub(mask_authorization, result)
        result = _BEARER.sub(r"\1[REDACTED]", result)
        # Known token formats, PEM blocks, URL passwords, and
        # secret-shaped plain literals carry no sensitive name, so they
        # need the comprehensive pass after assignment masking.
        return redact_comprehensive(_redact_assignments(result))
    return value


_ALLOWED_FINDING_FIELDS = {"severity", "file", "line", "title", "evidence", "validated"}
_VALID_SEVERITIES = {"critical", "high", "medium", "low", "info"}


def _validate_findings(value: Any) -> list[dict[str, Any]]:
    if not isinstance(value, list):
        raise ValueError("findings must be a list")
    validated: list[dict[str, Any]] = []
    for finding in value:
        if not isinstance(finding, dict) or set(finding) - _ALLOWED_FINDING_FIELDS:
            raise ValueError("invalid finding")
        if not {"severity", "title", "validated"}.issubset(finding):
            raise ValueError("invalid finding")
        if not isinstance(finding["severity"], str) or finding["severity"] not in _VALID_SEVERITIES:
            raise ValueError("invalid finding")
        if not isinstance(finding["title"], str) or not isinstance(finding["validated"], bool):
            raise ValueError("invalid finding")
        if "file" in finding and not isinstance(finding["file"], str):
            raise ValueError("invalid finding")
        if "line" in finding and (
            isinstance(finding["line"], bool) or not isinstance(finding["line"], int) or finding["line"] < 1
        ):
            raise ValueError("invalid finding")
        if "evidence" in finding and not isinstance(finding["evidence"], str):
            raise ValueError("invalid finding")
        redacted = redact_sensitive(finding)
        if isinstance(redacted, dict) and redacted.get("file") != finding.get("file"):
            raise ValueError("invalid finding")
        validated.append(redacted)
    return validated


_INTERNAL_RUBRIC_FIELDS = frozenset({"reasoning_rubric", "reasoning_rubric_domains"})


def attach_state_machine_rubric(job: Mapping[str, Any]) -> dict[str, Any]:
    """Return a shallow copy of *job* with deterministic invariant rubric metadata.

    Any caller-supplied rubric fields are stripped first so untrusted input can
    never inject instructions. Plain diffs without state-machine primitives are
    returned without rubric keys (zero prompt bloat).
    """
    from reasoning_layer import build_job_state_machine_rubric

    prepared = {key: value for key, value in job.items() if key not in _INTERNAL_RUBRIC_FIELDS}
    rubric = build_job_state_machine_rubric(prepared)
    if rubric.active:
        prepared["reasoning_rubric"] = rubric.prompt_text
        prepared["reasoning_rubric_domains"] = list(rubric.domains)
    return prepared


class ReviewPipeline:
    def __init__(
        self,
        adapter: ReviewModelAdapter | None = None,
        *,
        fallback: ReviewModelAdapter | None = None,
        model_fallback: ReviewModelAdapter | None = None,
        config: PipelineConfig | None = None,
    ) -> None:
        self.adapter = adapter or DeterministicFallbackAdapter()
        self.fallback = fallback or DeterministicFallbackAdapter()
        # model_fallback is a second model adapter (the fallback model), not
        # the deterministic fallback: it runs only after primary timeout
        # exhaustion and must never be reached by other error classes.
        self.model_fallback = model_fallback
        self.config = config or PipelineConfig()
        # True only when a real model adapter was supplied. A pipeline
        # built without one keeps deterministic behaviour and reports
        # model_status="skipped" (see run()).
        self._model_configured = adapter is not None
        self._inflight_lock = threading.Lock()
        self._inflight_jobs: set[tuple[str, ...]] = set()

    def _guard_key(self, job: Mapping[str, Any]) -> tuple[str, str, str, str, str]:
        """Scope the in-flight marker beyond the raw job_id (finding D).

        Two distinct requests that merely reuse a job_id (different
        repository, commit, or contents) must not block each other, and
        the deterministic fallback must never be blocked by a provider
        attempt. The key binds job_id to repository, commit_sha, mode and a
        digest of the supplied contents, so only a retry of the *same*
        request collides; see _guarded_attempt.
        """
        import hashlib

        contents = job.get("contents") or []
        try:
            digest = hashlib.sha256(repr(contents).encode("utf-8", "surrogatepass")).hexdigest()
        except Exception:
            digest = "unhashable-contents"
        return (
            str(job.get("job_id", "")),
            str(job.get("repository", "")),
            str(job.get("commit_sha", "")),
            str(job.get("mode", "")),
            digest,
        )

    def _guarded_attempt(
        self,
        adapter: ReviewModelAdapter,
        job: Mapping[str, Any],
        *,
        identity: str,
    ) -> list[dict[str, Any]]:
        """Run one attempt, refusing duplicates while one is outstanding.

        The per-request marker is held until the provider worker truly
        finishes (finding C): on a pipeline timeout the caller stops
        waiting, but the marker stays held and the worker releases it in
        its own finally block, so a retry cannot overlap a still-running
        attempt. The key also binds the adapter identity: the fallback
        model attempt for the same job must not be blocked by (or collide
        with) a still-running primary attempt marker, so "primary" and
        "model-fallback" guard separate keys. The deterministic fallback
        is never guarded (finding D): it does no provider work, so it
        always returns promptly even while a distinct request holds its
        provider marker.
        """
        if isinstance(adapter, DeterministicFallbackAdapter):
            return self._call_with_timeout(adapter, job, guard_key=None)
        key = (identity,) + self._guard_key(job)
        with self._inflight_lock:
            if key in self._inflight_jobs:
                raise AttemptInFlightError()
            self._inflight_jobs.add(key)
        return self._call_with_timeout(adapter, job, guard_key=key)

    def _release_inflight(self, key: tuple[str, ...]) -> None:
        with self._inflight_lock:
            self._inflight_jobs.discard(key)

    def _call_with_timeout(
        self,
        adapter: ReviewModelAdapter,
        job: Mapping[str, Any],
        *,
        guard_key: tuple[str, ...] | None = None,
    ) -> list[dict[str, Any]]:
        result_queue: queue.Queue[tuple[bool, Any]] = queue.Queue(maxsize=1)

        def invoke() -> None:
            # Release the marker after the provider call finishes but
            # before publishing, so a retrying caller that consumes the
            # result can start its retry immediately. A caller-side
            # timeout still leaves the marker held because this worker
            # is still inside adapter.review.
            try:
                outcome = (True, adapter.review(dict(job)))
            except BaseException as exc:  # noqa: BLE001 - worker boundary
                outcome = (False, exc)
            if guard_key is not None:
                self._release_inflight(guard_key)
            try:
                result_queue.put(outcome)
            except Exception:
                pass

        # Keep the provider socket timeout at or below the pipeline budget:
        # urlopen(timeout=...) aborts a stalled attempt at the socket layer,
        # so outstanding provider work is bounded even without a thread kill.
        request_timeout = getattr(adapter, "request_timeout_seconds", None)
        if request_timeout is not None and not request_timeout <= self.config.timeout_seconds:
            if guard_key is not None:
                self._release_inflight(guard_key)
            raise ModelAdapterError(
                "adapter_config_error",
                "model request timeout exceeds pipeline timeout",
                retryable=False,
            )

        # A daemon worker prevents an uncooperative provider from blocking process exit.
        worker = threading.Thread(target=invoke, name="veriforge-adapter", daemon=True)
        try:
            worker.start()
        except BaseException:
            if guard_key is not None:
                self._release_inflight(guard_key)
            raise
        try:
            ok, result = result_queue.get(timeout=self.config.timeout_seconds)
        except queue.Empty as exc:
            raise ModelAdapterError("adapter_timeout", "model adapter timed out") from exc
        if not ok:
            if isinstance(result, Exception):
                raise result
            raise ModelAdapterError("adapter_error", "model adapter failed") from result
        try:
            return _validate_findings(result)
        except ValueError as exc:
            raise ModelAdapterError("adapter_invalid_output", "model adapter returned invalid output", retryable=False) from exc

    def _model_name(self, adapter: ReviewModelAdapter | None = None) -> str:
        if adapter is None:
            # The default probe reports the primary's name only when a
            # model adapter was configured. A fallback adapter passed
            # explicitly must always report its own name: a fallback-
            # produced result carries the fallback model or nothing.
            if not self._model_configured:
                return ""
            adapter = self.adapter
        value = getattr(adapter, "model_name", "")
        if not isinstance(value, str):
            return ""
        value = value.strip()
        if not value or len(value) > 128 or any(ord(char) < 32 or ord(char) == 127 for char in value):
            return ""
        return value

    def _result(
        self,
        job: Mapping[str, Any],
        status: str,
        findings: list[dict[str, Any]],
        model_status: str,
        include_model: bool = False,
        model_adapter: ReviewModelAdapter | None = None,
    ) -> dict[str, Any]:
        result: dict[str, Any] = {
            "job_id": job["job_id"],
            "status": status,
            "findings": findings,
            "model_status": model_status,
        }
        if include_model:
            model = self._model_name(model_adapter)
            if model:
                result["model"] = model
        return result

    def run(self, job: Mapping[str, Any]) -> dict[str, Any]:
        attempts = self.config.max_retries + 1
        last_error: ModelAdapterError | None = None
        # Compute deterministic state-machine rubric once per job (zero extra
        # LLM calls, never mutates caller's job mapping, strips spoofed keys).
        prepared_job = attach_state_machine_rubric(job)
        # Whether ANY primary attempt timed out. The final error alone can
        # hide a timeout: when attempt 1 times out at the pipeline wait the
        # worker thread keeps running and holds the marker, so the retry
        # fails with AttemptInFlightError and overwrites last_error — the
        # fallback must still run in that case.
        saw_timeout = False
        # model_status distinguishes a model review from the deterministic
        # fallback: skipped when no model adapter is configured or the job
        # has no excerpts (no provider request is sent), failed when a
        # configured adapter was attempted and the fallback was used.
        _contents = prepared_job.get("contents")
        _empty = _contents is None or _contents == [] or _contents == ()
        # Only the real Ember adapter returns [] early for empty contents
        # without sending a request; other adapters (tests, deterministic)
        # keep their existing reviewed/skipped semantics for such jobs.
        _ember_empty = _empty and type(self.adapter).__name__ == "EmberModelAdapter"
        model_status = "skipped" if not self._model_configured else "failed"
        for attempt in range(attempts):
            try:
                findings = self._guarded_attempt(self.adapter, prepared_job, identity="primary")
                return self._result(
                    prepared_job,
                    "completed",
                    findings,
                    "skipped" if _ember_empty else (model_status if not self._model_configured else "reviewed"),
                    include_model=self._model_configured and not _ember_empty,
                )
            except ModelAdapterError as exc:
                last_error = exc
                if exc.code in ("model_timeout", "adapter_timeout"):
                    saw_timeout = True
                if not exc.retryable or attempt + 1 >= attempts:
                    break
            except Exception:
                last_error = ModelAdapterError("adapter_error", "model adapter failed")
                if attempt + 1 >= attempts:
                    break

        # The fallback model runs ONLY after primary timeout exhaustion
        # ("model_timeout" from the adapter's transport classification,
        # "adapter_timeout" from the pipeline queue wait): a timeout is the
        # one failure a slower/second model can plausibly recover from. A
        # timeout on an earlier attempt followed by a retry refused by the
        # still-held marker (AttemptInFlightError) counts as exhausted too.
        # Any other error class must go straight to the deterministic
        # fallback: a timeout followed by model_error or invalid output
        # still gets no fallback, because the final failure is no longer
        # one a second model can plausibly recover from.
        final_is_timeout = last_error is not None and last_error.code in {
            "model_timeout",
            "adapter_timeout",
        }
        inflight_after_timeout = saw_timeout and isinstance(last_error, AttemptInFlightError)
        if self.model_fallback is not None and (final_is_timeout or inflight_after_timeout):
            try:
                findings = self._guarded_attempt(self.model_fallback, prepared_job, identity="model-fallback")
                return self._result(
                    prepared_job,
                    "completed",
                    findings,
                    "skipped" if _ember_empty else "reviewed",
                    include_model=not _ember_empty,
                    model_adapter=self.model_fallback,
                )
            except Exception:
                # Fallback failure: deterministic result below. It must not
                # be labelled with the fallback model either — the fallback
                # did not produce it.
                pass

        try:
            findings = self._guarded_attempt(self.fallback, prepared_job, identity="deterministic-fallback")
            return self._result(prepared_job, "completed", findings, "skipped" if _ember_empty else model_status)
        except Exception:
            error = last_error or ModelAdapterError("pipeline_error", "review pipeline failed")
            code = str(redact_sensitive(str(error.code))).strip() or "pipeline_error"
            message = str(redact_sensitive(str(error))).strip() or "review pipeline failed"
            result = self._result(prepared_job, "failed", [], model_status)
            result["error"] = {"code": code, "message": message, "retryable": bool(error.retryable)}
            return result
