# Veriforge security gateway

The gateway listens on port `8091`. `/healthz` is intentionally unauthenticated for liveness checks. `POST /v1/validate` requires an `Authorization: Bearer <token>` header and accepts only the exact command strings defined in `src/main.rs`.

The process fails closed at startup unless `VERIFORGE_SECURITY_TOKEN` is set to a non-empty, non-control-character value no longer than 512 bytes. The token is compared in constant time and is never logged or returned in errors.

Requests are limited to 16 KiB and five seconds. Validation JSON rejects unknown fields, malformed JSON, control characters, empty or oversized commands, and commands outside the explicit allowlist. The gateway validates command intent only; it does not execute commands or invoke a shell.

Example:

```sh
VERIFORGE_SECURITY_TOKEN='replace-with-a-secret-from-the-runtime-secret-store' cargo run

curl -H 'Authorization: Bearer replace-with-a-secret-from-the-runtime-secret-store' \
  -H 'Content-Type: application/json' \
  --data '{"command":"git diff --check"}' \
  http://127.0.0.1:8091/v1/validate
```
