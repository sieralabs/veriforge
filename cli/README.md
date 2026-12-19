# @sieralabsveriforge/cli

Terminal CLI for [Veriforge](https://github.com/veriforgeai/veriforge) local
reviews: review your uncommitted (or staged, committed, or branch-relative)
changes from the command line, at parity with CodeRabbit CLI's local review
workflow.

The CLI collects a unified diff in your repository, sends it to the Veriforge
open review endpoint (no API key), waits for the result, prints the findings,
and exits with a code your scripts and agents can act on.

## Install

Published on npm as `@sieralabsveriforge/cli` (verified installable):

```bash
npx @sieralabsveriforge/cli review
# or install globally:
npm install -g @sieralabsveriforge/cli
```

Or install from a clone of this repository:

```bash
git clone https://github.com/veriforgeai/veriforge.git
cd veriforge
npm ci
npm run build
node cli/bin/veriforge.js --help
```

Optionally expose the `veriforge` binary globally without npm:

```bash
npm link --workspace cli   # or: ln -s "$PWD/cli/bin/veriforge.js" ~/.local/bin/veriforge
veriforge --version
```


## Usage

```bash
# Review uncommitted changes: git diff HEAD (staged + unstaged tracked)
# plus untracked files rendered as new-file diffs.
veriforge review

# Review staged changes only.
veriforge review --staged

# Review the last commit (HEAD~1..HEAD).
veriforge review --committed

# Review everything committed since a ref.
veriforge review --committed main

# Review the working tree against a ref (staged + unstaged tracked, plus untracked files).
veriforge review --base main

# Machine-readable output; findings at or above medium fail the run.
veriforge review --json --fail-on medium

# Report a missed bug, false positive, or product issue (no API key required).
veriforge report-bug \
  --title "Missed null dereference in parser" \
  --description "Empty input causes nil dereference in parseHeader." \
  --category missed-bug \
  --review-id open-0123456789abcdef01234567
```

## Flags

| Flag | Meaning |
| --- | --- |
| (default) | Uncommitted changes: `git diff HEAD` plus untracked files |
| `--staged` | Staged changes only (`git diff --cached`) |
| `--committed [ref]` | Committed changes; no ref: `git diff HEAD~1 HEAD` (error if HEAD has no parent); with ref: `git diff <ref>..HEAD` |
| `--base <ref>` | Working tree vs ref: `git diff <ref>`; untracked files are included, same as the default mode |
| `--json` | Print the full review result (server fields intact) plus a CLI-defined `cli_summary` object to stdout; all progress and warnings go to stderr so stdout stays parseable |
| `--base-url <url>` | Veriforge base URL. Default `https://veriforge.sieralabs.com`; `VERIFORGE_BASE_URL` env is honored, the flag wins. Remote URLs must use HTTPS; plaintext HTTP is loopback-only; no credentials, query, or fragment |
| `--fail-on <severity>` | Exit 1 when any finding is at or above this severity: `critical`, `high`, `medium`, `low`, `info`, `never`. Default `high`. A severity the CLI does not recognize fails every threshold (fail-safe) |
| `--mode <mode>` | Review mode passed through to the server: `review` (default), `security`, or `qa` |

`cli_summary` in `--json` output contains `severity_counts` (findings per
severity), `fail_on` (the threshold used), `findings_at_or_above_fail_on`, and
`exit_code`. Server fields are never modified or removed.

## Reporting bugs (`veriforge report-bug`)

Submit a bug report directly to `POST /v1/open/bug-reports` without an API key
or git repository:

| Flag | Meaning |
| --- | --- |
| `--title <text>` | Short summary of the bug (required, max 200 characters) |
| `--description <text>` | Detailed description or reproduction steps (required, max 10,000 characters) |
| `--category <category>` | `missed-bug`, `false-positive`, `product-bug`, or `other` (default `other`) |
| `--review-id <id>` | Optional related Veriforge review job ID |
| `--repo <owner/repo>` | Optional related repository name |
| `--url <url>` | Optional related pull request, issue, or page URL |
| `--contact <contact>` | Optional contact email or handle for follow-up |
| `--json` | Print the server JSON response (`id`, `status`, `category`, `created_at`, `rate_limit`) to stdout |
| `--base-url <url>` | Veriforge base URL (same rules as `veriforge review`) |

`veriforge report-bug` exits `0` when the report is received and `2` on usage,
network, or API errors.

## Diff source details

- **Untracked files** (default and `--base` modes only) are rendered as
  new-file unified diffs via `git diff --no-index`, so `.gitignore` is
  respected (`--exclude-standard`) and paths with spaces are preserved. All
  git commands run at the repository toplevel, so running the CLI from a
  subdirectory still collects tracked and untracked changes across the whole
  repository.
- **Binary untracked files** are skipped (detected by a NUL byte in the first
  8,000 bytes) and reported as a note on stderr; binary content is never sent.
- **Untracked symlinks and special files** are skipped with a note; the CLI
  never reads through a symlink. Untracked paths are additionally resolved to
  their real location (symlinked parent directories included) and must stay
  inside the real repository root; anything else is skipped with a counted
  note, while a repository reached through a symlinked path itself still works.
  All git diff invocations run with color off (`-c color.ui=never` plus
  `--no-color`) and with external diff drivers and textconv filters disabled
  (`--no-ext-diff --no-textconv`), so a user's git config can neither inject
  ANSI escapes into the diff sent to the server nor execute external diff
  commands.
- **Untracked files larger than 1 MiB** (1,048,576 bytes) are skipped with a
  note on stderr; accumulated untracked diffs also stop at a 4 MiB total
  budget, and further files are reported as skipped.
- Tracked file changes (including renames and deletions) are handled by
  `git diff` itself.
- An empty diff prints `no changes to review` (JSON: `{"status":"no_changes",
  "message":"no changes to review"}`) and exits 0 without calling the server.

## Privacy

Before any network call the CLI prints a notice on stderr: only the diff you
selected leaves your machine, and you should not review secrets. The open
review endpoint uses no API key; abuse protection is per-IP rate limiting
(default 30 submissions/hour, reported in the result's `rate_limit` metadata).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Review completed with no finding at or above `--fail-on` (including empty diff) |
| 1 | Review completed with at least one finding at or above `--fail-on` |
| 2 | Any error: usage, git, network, HTTP, failed/cancelled job, completed review without a model run (`model_status` skipped/failed), timeout, malformed response |

A `failed` or `cancelled` job is always exit 2, never 0 or 1. A completed job
whose model did not run (`model_status` `skipped` or `failed` — a fallback
result, possibly with zero findings) also exits 2 with a clear stderr message
naming `model_status`; its result is still printed first (parseable JSON in
`--json` mode), but it is never treated as a successful review. A result with
no `model_status` field is treated as unknown and keeps the finding-based exit
code. Incomplete coverage
coverage (`coverage.complete: false`) does not change the exit code; the CLI
prints a clear incomplete-coverage warning on stderr and reports coverage
(chunks/files reviewed, failed chunks, citations verified/dropped) in both
output modes.

## Output

Human mode prints each finding as `file:line  [severity]  title` with the
evidence indented beneath it, then a summary: finding counts by severity,
files reviewed, coverage, model and model status, and the job id. Warnings
(truncation, incomplete coverage, server warnings) and the privacy notice go
to stderr.

## Limitations

- The server review limits are 50 files, 2,000,000 characters, and 20
  chunks. Input over the limits is truncated and the review is partial: the
  CLI prints a hard `PARTIAL REVIEW` warning with the server `truncation`
  summary (reasons, received-versus-reviewed counts, dropped file names) on
  stderr and in the report. No findings in the reviewed portion is not proof
  the dropped portion is clean.
- Untracked binary and >1 MiB files are skipped, not reviewed; untracked reads
  use `O_NOFOLLOW` and a 1 MiB per-file / 4 MiB total budget. Each untracked
  file is read once (symlink-safe, capped) and diffed from a temporary
  snapshot, so `git diff` never re-reads the working-tree path and a
  concurrent local writer cannot swap in different content after the checks.
- The default overall timeout for submit + poll is 15 minutes; a job still
  non-terminal after that is reported as a timeout (exit 2) with its job id so
  you can check the dashboard.
- The CLI runs `git` with argument arrays (no shell), so paths with spaces are
  safe; it requires a git repository and at least one commit for most modes.
