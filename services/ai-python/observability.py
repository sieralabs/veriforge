"""Small local observability primitives; no collector or network sink is required."""
from __future__ import annotations

import json
import logging
import re
import time
import uuid
from collections import deque
from collections.abc import Mapping
from threading import Lock
from typing import Any

from secret_redaction import redact_comprehensive

_SECRET = re.compile(r"(?:authorization|token|secret|password|passwd|credential|api[_-]?key|private[_-]?key|access[_-]?key)", re.I)
_SENSITIVE_ASSIGNMENT = re.compile(
    r"(?i)([\"']?\b(?:auth[_-]?token|secret|token|credential|password|passwd|api[_-]?key|"
    r"private[_-]?key|access[_-]?key|[a-z0-9_]+_(?:TOKEN|SECRET|PASSWORD|PASSWD)|[a-z0-9_]*?(?:api[_-]?key|access[_-]?key|private[_-]?key|token|secret|password|passwd))\b[\"']?\s*[:=]\s*)"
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
_BEARER = re.compile(r"(?i)(bearer\s+)\S+")
MAX_LATENCY_OBSERVATIONS = 256


def _redact_text(value: str) -> str:
    """Redact credentials in diagnostic text before it reaches the logger."""
    def mask_authorization(match: re.Match[str]) -> str:
        prefix, credential = match.groups()
        if credential[:1] in {"\"", "'"} and credential[-1:] == credential[:1]:
            return f"{prefix}{credential[:1]}[REDACTED]{credential[:1]}"
        return f"{prefix}[REDACTED]"

    result = _DIGEST_AUTHORIZATION.sub(mask_authorization, value)
    result = _AUTHORIZATION.sub(mask_authorization, result)
    result = _BEARER.sub(r"\1[REDACTED]", result)
    result = _SENSITIVE_ASSIGNMENT.sub(r"\1[REDACTED]", result)
    return redact_comprehensive(result)


def redact(value: Any) -> Any:
    if isinstance(value, Mapping):
        return {str(k): "[REDACTED]" if _SECRET.search(str(k)) else redact(v) for k, v in value.items()}
    if isinstance(value, list):
        return [redact(v) for v in value]
    if isinstance(value, tuple):
        return [redact(v) for v in value]
    if isinstance(value, str):
        return _redact_text(value)
    return value


def correlation_id(candidate: str | None) -> str:
    if candidate and re.fullmatch(r"[A-Za-z0-9._:-]{1,128}", candidate):
        return candidate
    return f"req-{uuid.uuid4().hex}"


class Metrics:
    def __init__(self) -> None:
        self._lock = Lock()
        self._values: dict[str, float] = {"queue_depth": 0, "request_count": 0, "failure_count": 0, "audit_events": 0}
        self._latencies: deque[float] = deque(maxlen=MAX_LATENCY_OBSERVATIONS)

    def inc(self, name: str, value: float = 1) -> None:
        with self._lock:
            self._values[name] = self._values.get(name, 0) + value

    def observe_latency(self, seconds: float) -> None:
        with self._lock:
            self._latencies.append(round(seconds, 6))

    def snapshot(self) -> dict[str, Any]:
        with self._lock:
            values = dict(self._values)
            values["latency_observations"] = list(self._latencies)
            return values


METRICS = Metrics()


def emit(event: str, *, request_id: str, **fields: Any) -> None:
    payload = {"event": event, "request_id": request_id, **redact(fields)}
    logging.getLogger("veriforge.observability").info(json.dumps(payload, sort_keys=True, separators=(",", ":")))


def timed() -> float:
    return time.perf_counter()
