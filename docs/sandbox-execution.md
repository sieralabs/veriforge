# Real sandbox execution boundary

The security gateway now exposes `sandbox::SandboxExecutor` as the execution boundary for untrusted repository work. It is deliberately fail-closed: execution is refused unless `bwrap`, `prlimit`, `git`, and `tar` are available.

## Contract

1. The caller supplies a repository directory, an exact hexadecimal commit object id, one command from the gateway allowlist, and zero or more relative artifact paths.
2. The commit is verified with `git rev-parse --verify <commit>^{commit}` and materialized with `git archive` into a fresh temporary directory. No caller-controlled branch, ref expression, or shell is accepted.
3. The source is mounted read-only at `/workspace`. The only writable mounts are an ephemeral `/tmp` and the explicit `/artifacts` directory. Artifact paths must be relative and cannot contain `..`, absolute roots, symlinks, or non-regular files.
4. `bubblewrap --unshare-all` provides a separate mount, PID, IPC, UTS, user, and network namespace. Network egress is therefore denied by default; no host socket, platform secret, or repository parent directory is mounted.
5. `prlimit` applies an address-space and CPU limit. The executor also enforces a wall-clock timeout and bounded stdout/stderr and artifact sizes. A timed-out child is killed before result collection.
6. The temporary checkout and artifact directory are removed on every return path by RAII cleanup. The result includes the resolved commit, exit status, timeout flag, bounded output, and requested artifacts.

The existing Rust command policy remains exact-match and fail-closed. This executor is a boundary primitive, not an HTTP endpoint or an authorization system; orchestration should call it only after job-level authorization and provenance have been established.

## Escape/regression coverage

The Rust tests reject shell metacharacters and non-allowlisted commands, malformed or traversal commit values, absolute and parent-directory artifact paths, and unbounded timeout configuration. Deployment validation must additionally run an integration fixture with bubblewrap enabled that attempts network access, writes outside `/artifacts`, reads `/proc` host details, and sleeps beyond the configured deadline; each attempt must be denied or terminated and the temporary root must be absent afterward.

The current development sandbox does not provide `bwrap`, so that privileged integration fixture is intentionally not claimed as executed here. Do not replace the missing primitive with a host-process fallback.
