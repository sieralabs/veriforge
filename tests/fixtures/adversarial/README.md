# Adversarial security fixtures

These fixtures are inert, synthetic inputs for boundary and redaction tests. They
are intentionally kept outside service namespaces so they do not alter HTTP
handlers or contracts. The adversarial test module from the source workspace is
not included here because its `server.py` assertions depend on the pending PR #22
file-count hardening; that dependency should be integrated separately after PR #22
is resolved.
