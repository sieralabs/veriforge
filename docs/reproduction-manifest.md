# Reproduction manifest

This manifest records regressions that can be reproduced from a clean checkout. Each entry names the observed environment, exact reproduction steps, expected behavior, and the scope of the corresponding fix or follow-up.

## RM-001 — Python 3.13 HTTP 413 reason phrase compatibility

- **Status:** documented; implementation/test adjustment is intentionally out of scope for this documentation-only integration PR.
- **Owner:** Python implementation PR / AI service maintainers.
- **Component:** `services/ai-python/server.py` and `services/ai-python/tests/test_server.py`
- **Observed behavior:** the oversized-request test asserts the complete status line `HTTP/1.0 413 Request Entity Too Large`. Python's `http.server.BaseHTTPRequestHandler.send_response()` obtains the reason phrase from `http.HTTPStatus`. On Python 3.13, status 413 uses the RFC 9110 phrase `Content Too Large`; therefore the same handler can emit `HTTP/1.0 413 Content Too Large`, while older Python versions emit `HTTP/1.0 413 Request Entity Too Large`.
- **Why it matters:** the service behavior (rejecting a body over `MAX_BODY_BYTES` with status 413 and the stable JSON error body) is correct, but a test that treats the legacy reason phrase as a wire-level invariant is version-sensitive.
- **Reproduction:**

  ```bash
  cd services/ai-python
  python3.13 --version
  python3.13 - <<'PY'
  from http import HTTPStatus
  print(HTTPStatus(413).phrase)
  PY
  python3.13 -m unittest discover -s tests -p 'test_server.py' -k test_oversized_request_is_rejected -v
  ```

  Use the `python3.13` interpreter explicitly; an unqualified `python3` can resolve to Python 3.12 and pass with the legacy phrase. On Python 3.13, the status-phrase probe prints `Content Too Large`; the final test assertion fails if the test still requires `Request Entity Too Large`. The failure is a compatibility signal, not evidence that the request-size guard is absent.
- **Stable assertions:** status code `413` and JSON body `{"error":"request too large"}` are the portable contract. A follow-up Python implementation PR should assert the parsed status code (or use the runtime's `HTTPStatus(413).phrase`) rather than hard-code one historical phrase.
- **Change boundary for this PR:** this PR adds documentation only. It deliberately does not modify `services/ai-python/tests/test_server.py` or the Python implementation, avoiding overlap with the Python implementation PR.

## Verification record

The final PR verification records the exact commit, sandbox ID, commands, and outcomes in the PR handoff. Re-run this manifest's commands from the final head when the implementation PR lands.
