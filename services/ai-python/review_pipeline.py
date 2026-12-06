"""Isolated review-job execution pipeline for the Python AI service.

The pipeline deliberately knows nothing about HTTP, provider SDKs, or secrets. A
provider is supplied through the small ``ReviewModelAdapter`` protocol; the
built-in fallback is deterministic and side-effect free.
"""

from __future__ import annotations

import concurrent.futures
import dataclasses
import re
from collections.abc import Mapping
from typing import Any, Protocol


class ReviewModelAdapter(Protocol):
    """Boundary implemented by a model/provider adapter."""

    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        """Return contract-compatible findings for a validated job."""


class ModelAdapterError(RuntimeError):
    """An expected adapter failure which is safe to expose after redaction."""

    def __init__(self, code: str, message: str, *, retryable: bool = True) -> None:
        super().__init__(message)
        self.code = code
        self.retryable = retryable


class DeterministicFallbackAdapter:
    """Safe local fallback used when no provider is configured or available."""

    def review(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        del job
        return []


@dataclasses.dataclass(frozen=True)
class PipelineConfig:
    timeout_seconds: float = 2.0
    max_retries: int = 1

    def __post_init__(self) -> None:
        if self.timeout_seconds <= 0:
            raise ValueError("timeout_seconds must be positive")
        if self.max_retries < 0 or self.max_retries > 3:
            raise ValueError("max_retries must be between 0 and 3")


_SENSITIVE_KEY = re.compile(
    r"(?:secret|token|credential|password|passwd|api[_-]?key|authorization|private[_-]?key|"
    r"access[_-]?key|environment[_-]?variable|env(?:ironment)?[_-]?var)", re.I
)
_SENSITIVE_ASSIGNMENT = re.compile(
    r"(?i)(\b(?:secret|token|credential|password|passwd|api[_-]?key|authorization|"
    r"private[_-]?key|access[_-]?key|[a-z0-9_]+_TOKEN|[a-z0-9_]+_SECRET)\b\s*[:=]\s*)([^\s,;]+)"
)
_BEARER = re.compile(r"(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+")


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
        result = _BEARER.sub(r"\1[REDACTED]", value)
        return _SENSITIVE_ASSIGNMENT.sub(r"\1[REDACTED]", result)
    return value


class ReviewPipeline:
    """Execute an adapter with bounded attempts and a deterministic last resort."""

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

    def _call_with_timeout(self, job: Mapping[str, Any]) -> list[dict[str, Any]]:
        executor = concurrent.futures.ThreadPoolExecutor(max_workers=1)
        future = executor.submit(self.adapter.review, dict(job))
        try:
            result = future.result(timeout=self.config.timeout_seconds)
        except concurrent.futures.TimeoutError as exc:
            future.cancel()
            executor.shutdown(wait=False, cancel_futures=True)
            raise ModelAdapterError("adapter_timeout", "model adapter timed out") from exc
        except BaseException:
            executor.shutdown(wait=False, cancel_futures=True)
            raise
        else:
            executor.shutdown(wait=True)
        if not isinstance(result, list) or any(not isinstance(item, dict) for item in result):
            raise ModelAdapterError("adapter_invalid_output", "model adapter returned invalid output", retryable=False)
        for finding in result:
            if not {"severity", "title", "validated"}.issubset(finding):
                raise ModelAdapterError("adapter_invalid_output", "model adapter returned invalid output", retryable=False)
            if finding["severity"] not in {"critical", "high", "medium", "low", "info"}:
                raise ModelAdapterError("adapter_invalid_output", "model adapter returned invalid output", retryable=False)
            if not isinstance(finding["title"], str) or not isinstance(finding["validated"], bool):
                raise ModelAdapterError("adapter_invalid_output", "model adapter returned invalid output", retryable=False)
        return result

    def run(self, job: Mapping[str, Any]) -> dict[str, Any]:
        attempts = self.config.max_retries + 1
        last_error: ModelAdapterError | None = None
        for attempt in range(attempts):
            try:
                findings = self._call_with_timeout(job)
                return {"job_id": job["job_id"], "status": "completed", "findings": findings}
            except ModelAdapterError as exc:
                last_error = exc
                if not exc.retryable or attempt + 1 >= attempts:
                    break
            except Exception as exc:  # provider failures must not cross the boundary
                last_error = ModelAdapterError("adapter_error", "model adapter failed")
                if attempt + 1 >= attempts:
                    break

        try:
            findings = self.fallback.review(dict(job))
            return {"job_id": job["job_id"], "status": "completed", "findings": findings}
        except Exception:
            error = last_error or ModelAdapterError("pipeline_error", "review pipeline failed")
            return {
                "job_id": job["job_id"],
                "status": "failed",
                "findings": [],
                "error": {
                    "code": error.code,
                    "message": redact_sensitive(str(error)),
                    "retryable": error.retryable,
                },
            }
