# Versioned evidence and provenance

`services/ai-python/veriforge_provenance` provides the namespaced `veriforge.provenance/v1` record used to carry reproducible review evidence without changing the shared contracts.

## Record contents

A record binds the analyzed commit, tool and version, exact command, sanitized environment, canonical output digest, reproducer, patch/test result, artifact checksum, and validator decision. `output_digest` is SHA-256 over canonical JSON for structured output; `artifact_checksum` is SHA-256 over artifact bytes. `record_digest` is SHA-256 over canonical JSON of the complete record excluding `record_digest` itself.

Canonical JSON uses UTF-8, sorted object keys, compact separators, and rejects non-finite numbers. This makes the same evidence hash stable across repeated serialization. `verify(record)` fails closed for malformed records, unknown fields, unsupported versions, invalid digests, and any field tampering.

## Redaction rules

`ProvenanceRecord.create` recursively redacts values under keys matching secret, token, credential, password, passwd, API key, authorization, private key, access key, or environment-variable names. Strings also redact known token formats, PEM private keys, URL passwords, secret-shaped plain string literals, `Authorization` headers, bearer credentials, and common `NAME=value` assignments. Redaction happens before the record digest is calculated, so the stored digest covers exactly what is safe to disclose. Tuples are represented as JSON arrays.

Redaction is not a substitute for access control: callers must still restrict who can read provenance records. A record should be created from the final output and artifact bytes, not from a path whose contents may change later.

## Example

```python
from veriforge_provenance import ProvenanceRecord, ValidationResult, verify

record = ProvenanceRecord.create(
    commit_sha="0123456789abcdef0123456789abcdef01234567",
    tool="veriforge-review",
    tool_version="0.1.0",
    command="veriforge review --repo org/repo",
    environment={"runner": "sandbox"},
    output={"findings": []},
    reproducer="git checkout 0123456 && veriforge review --repo org/repo",
    validation=ValidationResult(patch="not_applicable", tests="passed"),
    artifact=b"artifact bytes",
    validator_decision="accepted",
)
assert verify(record)
```
