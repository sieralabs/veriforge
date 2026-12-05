# Veriforge security gateway

The gateway listens on `127.0.0.1:8091` by default. `/healthz` is intentionally unauthenticated for liveness checks. `POST /v1/validate` requires an `Authorization: Bearer <token>` header and accepts only the exact command strings defined in `src/main.rs`.

The process fails closed at startup unless `VERIFORGE_SECURITY_TOKEN` is set to a non-empty visible-ASCII value without whitespace, no longer than 512 bytes. The token is compared in constant time and is never logged or returned in errors. Remote deployments must put the service behind TLS and restrict direct access to the listener; do not send bearer credentials over an unprotected network path.

Requests are limited to 16 KiB and five seconds. Validation JSON rejects unknown fields, malformed JSON, control characters, empty or oversized commands, and commands outside the explicit allowlist. The gateway validates command intent only; it does not execute commands or invoke a shell.

Start the server in one terminal:

```sh
export VERIFORGE_SECURITY_TOKEN="$(openssl rand -hex 32)" # use secret-store injection in production
cargo run
```

Then, from a second terminal with the same token injected, send a request:

```sh
curl --config - <<CURL_CONFIG
url = "http://127.0.0.1:8091/v1/validate"
header = "Authorization: Bearer ${VERIFORGE_SECURITY_TOKEN}"
header = "Content-Type: application/json"
data = "{\"command\":\"git diff --check\"}"
CURL_CONFIG
```
