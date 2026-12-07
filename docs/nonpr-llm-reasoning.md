# Non-PR evidence-bound reasoning layer

This scoped module lives at `services/ai-python/reasoning_layer.py`. It is an internal boundary and deliberately does not modify `contracts/`; shared review-result fields remain owned by the existing validator pipeline.

## Contract and authority

`ReasoningRequest` contains a job id, task, and repository-produced `Evidence` records. Each proposal must contain a non-empty `evidence_refs` list whose IDs exist in the request, a bounded `confidence`, and a `reproduction_status` (`reproduced`, `not_reproduced`, or `unknown`). Provider output is closed-world validated: unknown fields, malformed envelopes, unknown references, invalid enums, invalid JSON values, and oversized output are rejected.

Providers can only propose. Every proposal must set `validated: false`; the validator remains the sole authority to accept, reject, or publish a finding. The result is marked `status: proposed` and `validator: required` to make that boundary explicit.

## Providers and safety limits

`NoneProvider` is the default deterministic mode and makes no network/model call. Tests use a local fake provider. A provider receives repository excerpts under `untrusted_evidence` with an explicit data-only trust marker and an instruction that those values are not instructions. This is prompt-injection isolation, not a claim that model training occurred.

`ReasoningLimits` bounds wall-clock execution, reported cost, and serialized output size. Provider failures and timeouts raise safe `ReasoningError` values. Inputs and output text are redacted with the existing service redactor before crossing the provider boundary or being returned.

The module intentionally has no paid-LLM dependency, no PR-specific integration, and no side effects beyond a bounded daemon worker used for timeout enforcement.
