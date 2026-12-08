"""Isolated review-job execution pipeline for the Python AI service."""

from __future__ import annotations

import dataclasses
import queue
import re
import threading
from collections.abc import Mapping
from typing import Any, Protocol


class ReviewModelAdapter(Protocol):
    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        """Return contract-compatible findings for a validated job."""


class ModelAdapterError(RuntimeError):
    """An expected adapter failure which is safe to expose after redaction."""

    def __init__(self, code: str, message: str, *, retryable: bool = True) -> None:
        super().__init__(message)
        self.code = code
        self.retryable = retryable


class DeterministicFallbackAdapter:
    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        del job
        return []


@dataclasses.dataclass(frozen=True)
class PipelineConfig:
    timeout_seconds: float = 2.0
    max_retries: int = 1

    def __post_init__(self) -> None:
        if not self.timeout_seconds > 0:
            raise ValueError("timeout_seconds must be positive")
        if self.max_retries < 0 or self.max_retries > 3:
            raise ValueError("max_retries must be between 0 and 3")


_SENSITIVE_KEY = re.compile(
    r"(?:secret|token|credential|password|passwd|api[_-]?key|authorization|private[_-]?key|"
    r"access[_-]?key|environment[_-]?variable|env(?:ironment)?[_-]?var)", re.I
)
_SENSITIVE_ASSIGNMENT = re.compile(
    r"(?i)([\"']?\b(?:auth[_-]?token|secret|token|credential|password|passwd|api[_-]?key|"
    r"private[_-]?key|access[_-]?key|[a-z0-9_]+_(?:TOKEN|SECRET|PASSWORD|PASSWD))\b[\"']?\s*[:=]\s*)"
    r"(\"(?:\\[\s\S]|[^\"\\])*\"|'(?:\\[\s\S]|[^'\\])*'|[^\s;]+)"
)
_DIGEST_AUTHORIZATION = re.compile(
    r'''(?i)(["']?\bauthorization["']?\s*[:=]\s*)'''
    r'''(Digest\b(?:\s+[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+)'''
    r'''(?:\s*,\s*[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+))*)?)'''
)
_AUTHORIZATION = re.compile(
    r'''(?i)(["']?\bauthorization["']?\s*[:=]\s*)("(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|(?:(?:bearer|basic|token|negotiate|oauth)\s+)?[^\s,;}]+)'''
)
# A bearer-like credential is one contiguous non-whitespace value. It may be
# embedded in a diagnostic label (for example, ``api_bearer``), so no leading
# word boundary is required; punctuation remains part of the opaque value.
_BEARER = re.compile(r'''(?i)(bearer\s+)\S+''')


def redact_sensitive(value: Any) -> Any:
    """Return a JSON-like value with secret-bearing keys and strings redacted."""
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
            if credential[:1] in {"\"", "'"} and credential[-1:] == credential[:1]:
                return f"{prefix}{credential[:1]}[REDACTED]{credential[:1]}"
            return f"{prefix}[REDACTED]"

        result = _DIGEST_AUTHORIZATION.sub(mask_authorization, value)
        result = _AUTHORIZATION.sub(mask_authorization, result)
        result = _BEARER.sub(r"\1[REDACTED]", result)
        return _SENSITIVE_ASSIGNMENT.sub(r"\1[REDACTED]", result)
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
        validated.append(redact_sensitive(finding))
    return validated


class ReviewPipeline:
    def __init__(
        self,
        adapter: ReviewModelAdapter | None = None,
        *,
        fallback: ReviewModelAdapter | None = None,
        config: PipelineConfig | None = None,
    ) -> None:
        self.adapter = adapter or DeterministicFallbackAdapter()
        self.fallback = fallback or DeterministicFallbackAdapter()
        self.config = config or PipelineConfig()

    def _call_with_timeout(self, adapter: ReviewModelAdapter, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        result_queue: queue.Queue[tuple[bool, Any]] = queue.Queue(maxsize=1)

        def invoke() -> None:
            try:
                result_queue.put((True, adapter.review(dict(job))))
            except BaseException as exc:
                result_queue.put((False, exc))

        # A daemon worker prevents an uncooperative provider from blocking process exit.
        worker = threading.Thread(target=invoke, name="veriforge-adapter", daemon=True)
        worker.start()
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

    def run(self, job: Mapping[str, Any]) -> dict[str, Any]:
        attempts = self.config.max_retries + 1
        last_error: ModelAdapterError | None = None
        for attempt in range(attempts):
            try:
                findings = self._call_with_timeout(self.adapter, job)
                return {"job_id": job["job_id"], "status": "completed", "findings": findings}
            except ModelAdapterError as exc:
                last_error = exc
                if not exc.retryable or attempt + 1 >= attempts:
                    break
            except Exception:
                last_error = ModelAdapterError("adapter_error", "model adapter failed")
                if attempt + 1 >= attempts:
                    break

        try:
            findings = self._call_with_timeout(self.fallback, job)
            return {"job_id": job["job_id"], "status": "completed", "findings": findings}
        except Exception:
            error = last_error or ModelAdapterError("pipeline_error", "review pipeline failed")
            code = str(redact_sensitive(str(error.code))).strip() or "pipeline_error"
            message = str(redact_sensitive(str(error))).strip() or "review pipeline failed"
            return {
                "job_id": job["job_id"],
                "status": "failed",
                "findings": [],
                "error": {"code": code, "message": message, "retryable": bool(error.retryable)},
            }
