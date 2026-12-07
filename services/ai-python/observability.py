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

_SECRET = re.compile(r"(?:authorization|token|secret|password|passwd|credential|api[_-]?key|private[_-]?key)", re.I)
MAX_LATENCY_OBSERVATIONS = 256


def redact(value: Any) -> Any:
    if isinstance(value, Mapping):
        return {str(k): "[REDACTED]" if _SECRET.search(str(k)) else redact(v) for k, v in value.items()}
    if isinstance(value, list):
        return [redact(v) for v in value]
    if isinstance(value, tuple):
        return [redact(v) for v in value]
    if isinstance(value, str):
        value = re.sub(r"(?i)(bearer\s+)[^\s]+", r"\1[REDACTED]", value)
        return re.sub(r"(?i)(authorization\s*:\s*)[^\s]+(?:\s+[^\s]+)?", r"\1[REDACTED]", value)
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
