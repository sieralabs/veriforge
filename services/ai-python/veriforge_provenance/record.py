"""Tamper-evident, redacted provenance records for review evidence.

The record digest covers every field except ``record_digest`` itself.  Callers
should treat records as immutable evidence: a changed field must be rejected
by :func:`verify` rather than silently normalized.
"""

from __future__ import annotations

import dataclasses
import hashlib
import json
import re
from collections.abc import Mapping
from typing import Any

try:
    from secret_redaction import redact_comprehensive
except ImportError:  # package imported with services/ai-python as parent
    from ..secret_redaction import redact_comprehensive  # type: ignore[no-redef]

RECORD_VERSION = "veriforge.provenance/v1"
ARTIFACT_CHECKSUM_ALGORITHM = "sha256"
_SHA256 = re.compile(r"^[0-9a-f]{64}$")
_COMMIT_SHA = re.compile(r"^[0-9a-f]{7,64}$")
_SENSITIVE_KEY = re.compile(
    r"(?:secret|token|credential|password|passwd|api[_-]?key|authorization|private[_-]?key|"
    r"access[_-]?key|environment[_-]?variable|env(?:ironment)?[_-]?var)", re.I
)
MAX_REDACT_TEXT_LENGTH = 1_048_576
_SENSITIVE_NAME_SUBSTR = re.compile(
    r"(?:secret|token|credential|password|passwd|api[_-]?key|private[_-]?key|access[_-]?key)",
    re.I,
)
# Linear-time candidate assignment prefix: captures one full identifier token
# without overlapping quantifiers, then checks _SENSITIVE_NAME_SUBSTR in Python.
_CANDIDATE_ASSIGNMENT = re.compile(r"""(["']?)\b([A-Za-z0-9_-]+)\b\1(\s*[:=]\s*)""")
_CANDIDATE_OPTION = re.compile(
    r"(?i)(--(?:secret|token|credential|password|passwd|api[-_]?key|authorization|private[-_]?key|access[-_]?key))(=|\s+)"
)
_DIGEST_AUTHORIZATION = re.compile(
    r"""(?i)(["']?\bauthorization["']?\s*[:=]\s*)"""
    r"""(Digest\b(?:\s+[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+)"""
    r"""(?:\s*,\s*[A-Za-z][A-Za-z0-9_-]*\s*=\s*(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*'|[^,\s;}]+))*)?)"""
)
_AUTHORIZATION = re.compile(r"""(?i)(["']?\bauthorization["']?\s*[:=]\s*)""")
# A bearer-like credential is one contiguous non-whitespace value. It may be
# embedded in a diagnostic label (for example, ``api_bearer``), so no leading
# word boundary is required; punctuation remains part of the opaque value.
_BEARER = re.compile(r'''(?i)(bearer\s+)\S+''')


class ProvenanceError(ValueError):
    """Raised when an evidence record is malformed or unsafe to verify."""


@dataclasses.dataclass(frozen=True)
class ValidationResult:
    """The recorded outcome of patch and test validation."""

    patch: str
    tests: str
    details: str = ""

    def __post_init__(self) -> None:
        if self.patch not in {"not_applicable", "applied", "rejected"}:
            raise ProvenanceError("patch must be not_applicable, applied, or rejected")
        if self.tests not in {"not_run", "passed", "failed"}:
            raise ProvenanceError("tests must be not_run, passed, or failed")
        if not isinstance(self.details, str):
            raise ProvenanceError("validation details must be a string")

    def as_dict(self) -> dict[str, str]:
        return dataclasses.asdict(self)


@dataclasses.dataclass(frozen=True)
class ProvenanceRecord:
    """A versioned, JSON-serializable evidence record."""

    commit_sha: str
    tool: str
    tool_version: str
    command: str
    environment: Mapping[str, Any]
    output_digest: str
    reproducer: str
    validation: ValidationResult
    artifact_checksum: str
    validator_decision: str
    record_digest: str
    version: str = RECORD_VERSION

    def __post_init__(self) -> None:
        if self.version != RECORD_VERSION:
            raise ProvenanceError(f"unsupported provenance version: {self.version!r}")
        if not isinstance(self.commit_sha, str) or not _COMMIT_SHA.fullmatch(self.commit_sha):
            raise ProvenanceError("commit_sha must be 7-64 lowercase hexadecimal characters")
        for name in ("tool", "tool_version", "command", "reproducer"):
            value = getattr(self, name)
            if not isinstance(value, str) or not value.strip():
                raise ProvenanceError(f"{name} must be a non-empty string")
        if not isinstance(self.environment, Mapping):
            raise ProvenanceError("environment must be an object")
        for name in ("output_digest", "artifact_checksum", "record_digest"):
            value = getattr(self, name)
            if not isinstance(value, str) or not _SHA256.fullmatch(value):
                raise ProvenanceError(f"{name} must be a lowercase SHA-256 digest")
        if self.validator_decision not in {"accepted", "rejected", "inconclusive"}:
            raise ProvenanceError("validator_decision must be accepted, rejected, or inconclusive")
        if not isinstance(self.validation, ValidationResult):
            raise ProvenanceError("validation must be a ValidationResult")

    def _unsigned(self) -> dict[str, Any]:
        return {
            "version": self.version,
            "commit_sha": self.commit_sha,
            "tool": {"name": self.tool, "version": self.tool_version},
            "command": self.command,
            "environment": self.environment,
            "output_digest": {"algorithm": "sha256", "digest": self.output_digest},
            "reproducer": self.reproducer,
            "validation": self.validation.as_dict(),
            "artifact_checksum": {"algorithm": ARTIFACT_CHECKSUM_ALGORITHM, "digest": self.artifact_checksum},
            "validator_decision": self.validator_decision,
        }

    def as_dict(self) -> dict[str, Any]:
        result = self._unsigned()
        result["record_digest"] = self.record_digest
        return result

    def to_json(self) -> str:
        return canonical_json(self.as_dict())

    @classmethod
    def create(
        cls,
        *,
        commit_sha: str,
        tool: str,
        tool_version: str,
        command: str,
        environment: Mapping[str, Any],
        output: Any,
        reproducer: str,
        validation: ValidationResult,
        artifact: bytes | bytearray | memoryview,
        validator_decision: str,
    ) -> "ProvenanceRecord":
        """Create a record after recursively redacting evidence-bearing inputs."""
        safe_environment = redact(environment)
        safe_command = redact(command)
        safe_reproducer = redact(reproducer)
        unsigned = {
            "version": RECORD_VERSION,
            "commit_sha": commit_sha,
            "tool": {"name": tool, "version": tool_version},
            "command": safe_command,
            "environment": safe_environment,
            "output_digest": {"algorithm": "sha256", "digest": sha256_digest(output)},
            "reproducer": safe_reproducer,
            "validation": redact(validation.as_dict()),
            "artifact_checksum": {"algorithm": ARTIFACT_CHECKSUM_ALGORITHM, "digest": sha256_digest(artifact)},
            "validator_decision": validator_decision,
        }
        digest = hashlib.sha256(canonical_json(unsigned).encode("utf-8")).hexdigest()
        return cls(
            commit_sha=commit_sha,
            tool=tool,
            tool_version=tool_version,
            command=safe_command,
            environment=safe_environment,
            output_digest=unsigned["output_digest"]["digest"],
            reproducer=safe_reproducer,
            validation=ValidationResult(**unsigned["validation"]),
            artifact_checksum=unsigned["artifact_checksum"]["digest"],
            validator_decision=validator_decision,
            record_digest=digest,
        )


def canonical_json(value: Any) -> str:
    """Serialize JSON deterministically for hashing and cross-runtime checks."""
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"), allow_nan=False)


def sha256_digest(value: Any) -> str:
    """Hash bytes directly, or hash canonical JSON for structured output."""
    if isinstance(value, bytes):
        payload = value
    elif isinstance(value, (bytearray, memoryview)):
        payload = bytes(value)
    else:
        payload = canonical_json(value).encode("utf-8")
    return hashlib.sha256(payload).hexdigest()


def _consume_quoted_or_unquoted_value(
    text: str,
    start: int,
    *,
    stop_chars: str = ";",
    allow_auth_scheme_space: bool = False,
) -> int:
    """Consume a complete credential value starting at *start* in linear time.

    Handles triple-quoted strings (including multiline and unclosed), adjacent
    quoted/unquoted fragments (e.g. ``""secret``, ``"part1""part2"``,
    ``'a'"b"``), and escaped quotes without regex backtracking.
    """
    n = len(text)
    i = start
    if i >= n:
        return i

    def _consume_one_word(pos: int) -> int:
        j = pos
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
            if ch.isspace() or ch in stop_chars:
                break
            if j > pos and text[j - 1] in ('"', "'") and ch in ",)}]":
                break
            j += 1
        return j

    first_end = _consume_one_word(i)
    if allow_auth_scheme_space and first_end > i and text[i] not in ('"', "'"):
        ws = first_end
        while ws < n and text[ws] in (" ", "\t"):
            ws += 1
        if ws > first_end and ws < n and not text[ws].isspace() and text[ws] not in stop_chars:
            second_end = _consume_one_word(ws)
            if second_end > ws:
                return second_end
    return first_end


def _redact_assignments_and_options(text: str) -> str:
    """Linear-time redaction for sensitive key=value assignments and --option flags."""
    out: list[str] = []
    pos = 0
    n = len(text)
    for match in _CANDIDATE_ASSIGNMENT.finditer(text):
        if match.start() < pos:
            continue
        name = match.group(2)
        if not _SENSITIVE_NAME_SUBSTR.search(name):
            continue
        val_start = match.end()
        if val_start >= n:
            continue
        val_end = _consume_quoted_or_unquoted_value(text, val_start, stop_chars=";")
        if val_end <= val_start:
            continue
        out.append(text[pos:val_start])
        out.append("[REDACTED]")
        pos = val_end
    if out:
        out.append(text[pos:])
        text = "".join(out)

    out = []
    pos = 0
    n = len(text)
    for match in _CANDIDATE_OPTION.finditer(text):
        if match.start() < pos:
            continue
        val_start = match.end()
        if val_start >= n:
            continue
        val_end = _consume_quoted_or_unquoted_value(text, val_start, stop_chars=";")
        if val_end <= val_start:
            continue
        out.append(text[pos:val_start])
        out.append("[REDACTED]")
        pos = val_end
    if out:
        out.append(text[pos:])
        text = "".join(out)
    return text


def _redact_authorization_headers(text: str) -> str:
    out: list[str] = []
    pos = 0
    n = len(text)
    for match in _AUTHORIZATION.finditer(text):
        if match.start() < pos:
            continue
        val_start = match.end()
        if val_start >= n:
            continue
        val_end = _consume_quoted_or_unquoted_value(
            text,
            val_start,
            stop_chars=",;}",
            allow_auth_scheme_space=True,
        )
        if val_end <= val_start:
            continue
        credential = text[val_start:val_end]
        out.append(text[pos:val_start])
        if (
            len(credential) >= 2
            and credential[0] in {'"', "'"}
            and credential[-1] == credential[0]
            and credential.count(credential[0]) == 2
        ):
            out.append(f"{credential[0]}[REDACTED]{credential[0]}")
        else:
            out.append("[REDACTED]")
        pos = val_end
    if not out:
        return text
    out.append(text[pos:])
    return "".join(out)


def redact(value: Any) -> Any:
    """Redact secret-bearing keys and common inline credentials recursively."""
    if isinstance(value, Mapping):
        return {str(key): "[REDACTED]" if _SENSITIVE_KEY.search(str(key)) else redact(item) for key, item in value.items()}
    if isinstance(value, list):
        return [redact(item) for item in value]
    if isinstance(value, tuple):
        return [redact(item) for item in value]
    if isinstance(value, str):
        if len(value) > MAX_REDACT_TEXT_LENGTH:
            value = value[:MAX_REDACT_TEXT_LENGTH] + "...[TRUNCATED]"

        def mask_authorization(match: re.Match[str]) -> str:
            prefix, credential = match.groups()
            if credential[:1] in {'"', "'"} and credential[-1:] == credential[:1]:
                return f"{prefix}{credential[:1]}[REDACTED]{credential[:1]}"
            return f"{prefix}[REDACTED]"

        result = _DIGEST_AUTHORIZATION.sub(mask_authorization, value)
        result = _redact_authorization_headers(result)
        result = _BEARER.sub(r"\1[REDACTED]", result)
        return redact_comprehensive(_redact_assignments_and_options(result))
    return value

def verify(record: ProvenanceRecord | Mapping[str, Any]) -> bool:
    """Return true only when shape, digests, and canonical record evidence agree."""
    try:
        if isinstance(record, ProvenanceRecord):
            candidate = record
        else:
            candidate = from_dict(record)
        expected = hashlib.sha256(canonical_json(candidate._unsigned()).encode("utf-8")).hexdigest()
        return expected == candidate.record_digest
    except (ProvenanceError, TypeError, ValueError, RecursionError, json.JSONDecodeError):
        return False


def from_dict(value: Mapping[str, Any]) -> ProvenanceRecord:
    """Parse the public JSON shape strictly; unknown or missing fields fail closed."""
    if not isinstance(value, Mapping):
        raise ProvenanceError("record must be an object")
    required = {"version", "commit_sha", "tool", "command", "environment", "output_digest", "reproducer", "validation", "artifact_checksum", "validator_decision", "record_digest"}
    if set(value) != required:
        raise ProvenanceError("record fields do not match the v1 provenance shape")
    tool = value["tool"]
    output_digest = value["output_digest"]
    artifact_checksum = value["artifact_checksum"]
    if not isinstance(tool, Mapping) or set(tool) != {"name", "version"}:
        raise ProvenanceError("tool must contain name and version")
    for digest in (output_digest, artifact_checksum):
        if not isinstance(digest, Mapping) or set(digest) != {"algorithm", "digest"} or digest["algorithm"] != "sha256":
            raise ProvenanceError("digests must use sha256")
    validation = value["validation"]
    if not isinstance(validation, Mapping) or set(validation) != {"patch", "tests", "details"}:
        raise ProvenanceError("validation must contain patch, tests, and details")
    return ProvenanceRecord(
        version=value["version"], commit_sha=value["commit_sha"], tool=tool["name"], tool_version=tool["version"],
        command=value["command"], environment=value["environment"], output_digest=output_digest["digest"],
        reproducer=value["reproducer"], validation=ValidationResult(**validation),
        artifact_checksum=artifact_checksum["digest"], validator_decision=value["validator_decision"],
        record_digest=value["record_digest"],
    )
