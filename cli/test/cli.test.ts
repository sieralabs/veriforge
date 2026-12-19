import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { copyFile, mkdtemp, mkdir, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { promisify } from "node:util";

import { runCli, VERSION } from "../src/index.js";
import { sanitizeLine } from "../src/format.js";
import { isInsideRealWorkTree } from "../src/git.js";
import type { CliIo, OpenReviewResult, ReviewFinding } from "../src/types.js";

const execFileP = promisify(execFile);

async function git(cwd: string, ...args: string[]): Promise<string> {
  const { stdout } = await execFileP("git", args, { cwd });
  return stdout;
}

async function makeRepo(t: test.TestContext, initialFiles: Record<string, string> = { "src/app.py": "print('hello')\n" }): Promise<string> {
  const dir = await mkdtemp(path.join(tmpdir(), "veriforge-cli-test-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await git(dir, "init", "-q");
  await git(dir, "config", "user.email", "test@example.com");
  await git(dir, "config", "user.name", "Test");
  for (const [name, content] of Object.entries(initialFiles)) {
    await mkdir(path.dirname(path.join(dir, name)), { recursive: true });
    await writeFile(path.join(dir, name), content);
  }
  await git(dir, "add", "-A");
  await git(dir, "commit", "-qm", "initial");
  return dir;
}

type RecordedRequest = { method: string; path: string; body: unknown; raw: string };

type FakeServer = {
  url: string;
  requests: RecordedRequest[];
  close: () => Promise<void>;
  server: Server;
};

async function startServer(
  handler: (req: IncomingMessage, res: ServerResponse, body: unknown) => void,
): Promise<FakeServer> {
  const requests: RecordedRequest[] = [];
  const server = createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", (chunk: Buffer) => chunks.push(chunk));
    req.on("end", () => {
      const raw = Buffer.concat(chunks).toString("utf8");
      let body: unknown;
      try {
        body = raw ? JSON.parse(raw) : undefined;
      } catch {
        body = raw;
      }
      requests.push({ method: req.method ?? "", path: req.url ?? "", body, raw });
      handler(req, res, body);
    });
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  assert.ok(address && typeof address === "object");
  const url = `http://127.0.0.1:${address.port}`;
  let closePromise: Promise<void> | undefined;
  return {
    url,
    requests,
    close: () => {
      closePromise ??= new Promise<void>((resolve) => server.close(() => resolve()));
      return closePromise;
    },
    server,
  };
}

function completedResult(findings: ReviewFinding[], overrides: Partial<OpenReviewResult> = {}): OpenReviewResult {
  return {
    job_id: "open-0123456789abcdef01234567",
    status: "completed",
    findings,
    model_status: "reviewed",
    model: "muse-ember-1.1",
    repository: "octo/repo",
    commit_sha: "0123456789abcdef0123456789abcdef01234567",
    mode: "review",
    files_reviewed: 2,
    truncated: false,
    coverage: {
      chunks_total: 1,
      chunks_reviewed: 1,
      chunks_failed: 0,
      files_total: 2,
      files_reviewed: 2,
      complete: true,
      failed_chunks: [],
    },
    rate_limit: { limit: 30, remaining: 29, reset_at: "2026-01-01T00:00:00Z" },
    ...overrides,
  };
}

function respond(res: ServerResponse, status: number, payload: unknown): void {
  res.writeHead(status, { "content-type": "application/json" });
  res.end(JSON.stringify(payload));
}

async function runCliCaptured(args: string[], io: Partial<CliIo> = {}): Promise<{ code: number; stdout: string; stderr: string }> {
  const out: string[] = [];
  const err: string[] = [];
  const code = await runCli(args, {
    stdout: (text) => out.push(text),
    stderr: (text) => err.push(text),
    // Isolate from the developer's environment (e.g. an exported
    // VERIFORGE_BASE_URL) unless a test explicitly passes its own env.
    env: {},
    pollIntervalMs: 1,
    overallTimeoutMs: 5_000,
    ...io,
  });
  return { code, stdout: out.join(""), stderr: err.join("") };
}

test("--version prints the package version", async (t) => {
  const dir = await makeRepo(t);
  const { code, stdout } = await runCliCaptured(["--version"], { cwd: dir });
  const pkg = JSON.parse(await readFile(new URL("../../package.json", import.meta.url), "utf8")) as { version: string };
  assert.equal(VERSION, pkg.version);
  assert.equal(code, 0);
  assert.equal(stdout.trim(), pkg.version);
});

test("--help prints usage on stdout", async (t) => {
  const dir = await makeRepo(t);
  const { code, stdout } = await runCliCaptured(["--help"], { cwd: dir });
  assert.equal(code, 0);
  assert.match(stdout, /Usage:/);
  assert.match(stdout, /--fail-on/);
});

test("no command prints usage with exit 0", async (t) => {
  const { code, stdout } = await runCliCaptured([]);
  assert.equal(code, 0);
  assert.match(stdout, /Usage:/);
});

test("unknown command exits 2 with usage hint", async (t) => {
  const { code, stderr } = await runCliCaptured(["frobnicate"]);
  assert.equal(code, 2);
  assert.match(stderr, /unknown command "frobnicate"/);
  assert.match(stderr, /--help/);
});

test("unknown flag exits 2 with usage hint", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--frobnicate"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /unknown option "--frobnicate"/);
  assert.match(stderr, /--help/);
});

test("not a git repository exits 2", async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), "veriforge-cli-nogit-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const { code, stderr } = await runCliCaptured(["review"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /not a git repository/);
});

test("mutually exclusive diff sources exit 2", async (t) => {
  const dir = await makeRepo(t);
  const exclusive = await runCliCaptured(["review", "--staged", "--committed"], { cwd: dir });
  assert.equal(exclusive.code, 2, `stderr: ${exclusive.stderr}`);
  assert.match(exclusive.stderr, /mutually exclusive/);
  const exclusiveBase = await runCliCaptured(["review", "--staged", "--base", "main"], { cwd: dir });
  assert.equal(exclusiveBase.code, 2, `stderr: ${exclusiveBase.stderr}`);
});

test("invalid --fail-on value exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--fail-on", "extreme"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /invalid --fail-on value "extreme"/);
});

test("invalid --base-url (remote http) exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--base-url", "http://example.com"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /remote base URLs must use https/);
});

test("invalid --base-url (credentials) exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--base-url", "https://user:pass@example.com"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /must not include credentials/);
});

test("default mode sends tracked (staged + unstaged) and untracked changes", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('modified')\n");
  await writeFile(path.join(dir, "src/staged.py"), "staged = True\n");
  await git(dir, "add", "src/staged.py");
  await mkdir(path.join(dir, "docs"), { recursive: true });
  await writeFile(path.join(dir, "docs/new file.md"), "# new\n");

  let sentDiff = "";
  const { code, stdout, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  const parsed = JSON.parse(stdout) as OpenReviewResult & { cli_summary: { severity_counts: Record<string, number> } };
  assert.equal(parsed.status, "completed");
  assert.ok(parsed.cli_summary);
  assert.match(sentDiff, /print\('modified'\)/);
  assert.match(sentDiff, /staged = True/);
  assert.match(sentDiff, /diff --git a\/docs\/new file\.md b\/docs\/new file\.md/);
  assert.match(sentDiff, /new file mode/);
  assert.doesNotMatch(stderr, /skipped/);
});

test("default mode skips binary and oversized untracked files with a note", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "blob.bin"), Buffer.from([0x00, 0x01, 0x02, 0x03]));
  await writeFile(path.join(dir, "huge.txt"), "x".repeat(1024 * 1024 + 1));
  await writeFile(path.join(dir, "small.txt"), "kept\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
    env: { VERIFORGE_BASE_URL: "http://127.0.0.1:1" },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.doesNotMatch(sentDiff, /blob\.bin/);
  assert.doesNotMatch(sentDiff, /huge\.txt/);
  assert.match(sentDiff, /small\.txt/);
  assert.match(stderr, /skipped 1 binary untracked file/);
  assert.match(stderr, /larger than 1048576 bytes/);
});

test("--staged sends only the staged diff", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('unstaged')\n");
  await writeFile(path.join(dir, "src/other.py"), "staged = 1\n");
  await git(dir, "add", "src/other.py");
  await writeFile(path.join(dir, "untracked.txt"), "untracked\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--staged", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /staged = 1/);
  assert.doesNotMatch(sentDiff, /unstaged/);
  assert.doesNotMatch(sentDiff, /untracked/);
});

test("--committed with no ref sends HEAD~1..HEAD", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('committed')\n");
  await git(dir, "commit", "-aqm", "second");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--committed", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /print\('committed'\)/);
});

test("--committed with a ref sends ref..HEAD", async (t) => {
  const dir = await makeRepo(t);
  await git(dir, "tag", "v1");
  await writeFile(path.join(dir, "src/app.py"), "print('after tag')\n");
  await git(dir, "commit", "-aqm", "after tag");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--committed", "v1", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /print\('after tag'\)/);
});

test("--committed on a root commit exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--committed"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /HEAD has no parent commit/);
});

test("--committed with an unknown ref exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--committed", "nosuchref"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /unknown revision "nosuchref"/);
});

test("--base ref sends working tree vs ref including untracked", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('working tree')\n");
  await writeFile(path.join(dir, "fresh.txt"), "untracked\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--base", "HEAD", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /print\('working tree'\)/);
  assert.match(sentDiff, /fresh\.txt/);
});

test("--base with an unknown ref exits 2", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--base", "nosuchref"], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /unknown revision "nosuchref"/);
});

test("empty diff exits 0 without calling the server", async (t) => {
  const dir = await makeRepo(t);
  let serverCalled = false;
  const { code, stdout, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => {
      serverCalled = true;
      throw new Error("server must not be called");
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.equal(serverCalled, false);
  const parsed = JSON.parse(stdout) as { status: string; message: string };
  assert.equal(parsed.status, "no_changes");
  assert.match(parsed.message, /no changes to review/);
  assert.doesNotMatch(stderr, /Sending/);
});

test("human empty diff prints the plain message", async (t) => {
  const dir = await makeRepo(t);
  const { code, stdout } = await runCliCaptured(["review"], { cwd: dir });
  assert.equal(code, 0);
  assert.match(stdout, /no changes to review/);
});

test("findings are printed with location, severity, title, and indented evidence; exit 1 at default threshold", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [
    { severity: "high", file: "src/app.py", line: 42, title: "Hardcoded credential", evidence: "password = 'hunter2'", validated: true, citation_verified: true },
    { severity: "low", file: "src/app.py", line: 7, title: "Style nit", validated: false },
  ];
  const { code, stdout, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });

  assert.equal(code, 1);
  assert.match(stdout, /src\/app\.py:42  \[Major\]  Hardcoded credential/);
  assert.match(stdout, /^ {6}password = 'hunter2'$/m);
  assert.match(stdout, /src\/app\.py:7  \[Trivial\]  Style nit/);
  assert.match(stdout, /Summary: 2 finding\(s\) \(1 Major, 1 Trivial\)/);
  assert.match(stdout, /Files reviewed: 2/);
  assert.match(stdout, /Model: muse-ember-1\.1 \(reviewed\)/);
  assert.match(stdout, /Job: open-0123456789abcdef01234567/);
  assert.doesNotMatch(stderr, /incomplete/);
});

test("only below-threshold findings exit 0; --fail-on low flips to 1; --fail-on never forces 0", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [{ severity: "low", file: "src/app.py", line: 7, title: "Style nit", validated: false }];
  const fetchImpl = async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } });

  const defaultRun = await runCliCaptured(["review"], { cwd: dir, fetchImpl });
  assert.equal(defaultRun.code, 0);

  const lowRun = await runCliCaptured(["review", "--fail-on", "low"], { cwd: dir, fetchImpl });
  assert.equal(lowRun.code, 1);

  const neverRun = await runCliCaptured(["review", "--fail-on", "never"], { cwd: dir, fetchImpl });
  assert.equal(neverRun.code, 0);
});

test("--json stdout is parseable, keeps server fields, and adds the cli summary", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [{ severity: "critical", file: "src/app.py", title: "SQL injection", validated: true }];
  const { code, stdout } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });

  assert.equal(code, 1);
  const parsed = JSON.parse(stdout) as OpenReviewResult & {
    cli_summary: { severity_counts: Record<string, number>; fail_on: string; findings_at_or_above_fail_on: number; exit_code: number };
  };
  assert.equal(parsed.job_id, "open-0123456789abcdef01234567");
  assert.equal(parsed.model, "muse-ember-1.1");
  assert.deepEqual(parsed.cli_summary.severity_counts, { critical: 1, high: 0, medium: 0, low: 0, info: 0 });
  assert.equal(parsed.cli_summary.fail_on, "high");
  assert.equal(parsed.cli_summary.findings_at_or_above_fail_on, 1);
  assert.equal(parsed.cli_summary.exit_code, 1);
});

test("privacy notice goes to stderr before sending", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.match(stderr, /Sending the selected diff to https:\/\/veriforge\.sieralabs\.com for review/);
  assert.match(stderr, /do not review secrets/);
});

test("polls a 202 queued submission until completed", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  let polls = 0;
  const server = await startServer((req, res) => {
    if (req.method === "POST") {
      respond(res, 202, { job_id: "open-0123456789abcdef01234567", status: "queued", rate_limit: { limit: 30, remaining: 29, reset_at: "2026-01-01T00:00:00Z" } });
    } else {
      polls += 1;
      respond(res, 200, completedResult([]));
    }
  });
  const { code, stderr } = await runCliCaptured(["review", "--json", "--base-url", server.url], { cwd: dir });
  await server.close();

  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.ok(polls >= 1);
  assert.match(server.requests[0]?.path ?? "", /\/v1\/open\/reviews$/);
  assert.match(server.requests[1]?.path ?? "", /\/v1\/open\/reviews\/open-0123456789abcdef01234567$/);

});

test("--mode is passed through to the server", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  let body: { mode?: string } = {};
  const { code, stderr } = await runCliCaptured(["review", "--json", "--mode", "security"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      body = JSON.parse(String(init?.body ?? "{}")) as { mode?: string };
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.equal(body.mode, "security");
});

test("HTTP error with an error body exits 2 with status and message", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify({ error: { code: "rate_limited", message: "slow down" } }), { status: 429, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 2);
  assert.match(stderr, /Veriforge API error 429: slow down/);
});

test("failed and cancelled job statuses exit 2", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const fetchImpl = async () => new Response(JSON.stringify({ job_id: "open-0123456789abcdef01234567", status: "failed", error: { message: "model unavailable" } }), { status: 200, headers: { "content-type": "application/json" } });
  const failedRun = await runCliCaptured(["review", "--json"], { cwd: dir, fetchImpl });
  assert.equal(failedRun.code, 2, `stderr: ${failedRun.stderr}`);
  assert.match(failedRun.stderr, /the review job failed: model unavailable/);

  const cancelledRun = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify({ job_id: "open-0123456789abcdef01234567", status: "cancelled" }), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(cancelledRun.code, 2);
  assert.match(cancelledRun.stderr, /the review job cancelled/);
});

test("malformed completed response (no findings array) exits 2", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify({ job_id: "open-0123456789abcdef01234567", status: "completed" }), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 2);
  assert.match(stderr, /malformed response: completed review has no findings array/);
});

test("incomplete coverage prints a warning but exit code still follows findings", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const result = completedResult(
    [{ severity: "low", file: "src/app.py", title: "Nit", validated: false }],
    {
      truncated: true,
      coverage: { chunks_total: 3, chunks_reviewed: 2, chunks_failed: 1, files_total: 4, files_reviewed: 3, complete: false, failed_chunks: [1] },
    },
  );
  const { code, stdout, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(result), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(stderr, /warning: review coverage is incomplete \(failed chunks: 1\)/);
  assert.match(stderr, /warning: PARTIAL REVIEW/);
  assert.match(stdout, /Coverage: chunks 2\/3 reviewed, 1 failed; files 3\/4; failed chunks 1 \(incomplete\)/);
});

test("partial truncation metadata prints a hard warning with dropped files", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const result = completedResult([], {
    truncated: true,
    truncation: {
      truncated: true,
      partial: true,
      reasons: ["file_limit"],
      limits: { max_files: 50, max_characters: 2000000, max_chunks: 20 },
      files_received: 60,
      files_reviewed: 50,
      files_dropped: 10,
      dropped_files: ["src/dropped.py"],
      dropped_files_omitted: 9,
      partial_files: [],
      partial_files_omitted: 0,
      characters_received: 100,
      characters_reviewed: 90,
      characters_dropped: 10,
      chunks_received: 2,
      chunks_reviewed: 1,
      chunks_dropped: 1,
      received_counts_are_lower_bounds: true,
      summary: "Partial review: the input was truncated to the review limits: 50 files, 2,000,000 characters, 20 chunks. Reviewed 50 of 60 files.",
    },
  });
  const { code, stdout, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(result), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(stderr, /PARTIAL REVIEW/);
  assert.match(stderr, /Reviewed 50 of 60 files/);
  assert.match(stderr, /dropped files: src\/dropped\.py and 9 more/);
  assert.match(stdout, /PARTIAL REVIEW/);
  assert.match(stdout, /not a clean verdict/);
  assert.match(stdout, /Summary: no findings in the partially reviewed portion \(partial review\)/);
});

test("server warnings are surfaced on stderr", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const result = completedResult([], { warnings: ["chunk 2 was retried"] });
  const { stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(result), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.match(stderr, /warning: chunk 2 was retried/);
});

test("network failure exits 2 with a named error", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    env: { VERIFORGE_BASE_URL: "http://127.0.0.1:9" },
  });
  assert.equal(code, 2);
  assert.match(stderr, /network error while calling http:\/\/127\.0\.0\.1:9\/v1\/open\/reviews/);
});

test("poll deadline exhaustion exits 2 naming the job and status", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify({ job_id: "open-0123456789abcdef01234567", status: "running" }), { status: 200, headers: { "content-type": "application/json" } }),
    overallTimeoutMs: 40,
  });
  assert.equal(code, 2);
  assert.match(stderr, /did not reach a terminal status within the 0s budget \(job open-0123456789abcdef01234567 is still running\)/);
});

test("--base-url flag wins over VERIFORGE_BASE_URL", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const server = await startServer((req, res) => {
    assert.equal(req.method, "POST");
    respond(res, 200, completedResult([]));
  });
  const { code, stderr } = await runCliCaptured(["review", "--json", "--base-url", server.url], {
    cwd: dir,
    env: { VERIFORGE_BASE_URL: "http://127.0.0.1:9" },
  });
  await server.close();
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
});

test("VERIFORGE_BASE_URL env is honored when no flag is given", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const server = await startServer((req, res) => {
    assert.equal(req.method, "POST");
    respond(res, 200, completedResult([]));
  });
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    env: { VERIFORGE_BASE_URL: server.url },
  });
  await server.close();
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
});

test("paths with spaces survive diff collection", async (t) => {
  const dir = await makeRepo(t);
  await mkdir(path.join(dir, "docs"), { recursive: true });
  await writeFile(path.join(dir, "docs/with spaces.txt"), "changed\n");
  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /docs\/with spaces\.txt/);
});

test("unknown severity fails every threshold and is counted under its raw name", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [{ severity: "blocker", file: "src/app.py", title: "Unrecognized severity", validated: true }];
  const fetchImpl = async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } });

  const defaultRun = await runCliCaptured(["review", "--json"], { cwd: dir, fetchImpl });
  assert.equal(defaultRun.code, 1);
  const parsed = JSON.parse(defaultRun.stdout) as { cli_summary: { severity_counts: Record<string, number> } };
  assert.equal(parsed.cli_summary.severity_counts.blocker, 1);

  const neverRun = await runCliCaptured(["review", "--fail-on", "never"], { cwd: dir, fetchImpl });
  assert.equal(neverRun.code, 0);
});

test("null evidence does not crash the human report", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings = [{ severity: "low", file: "src/app.py", title: "Nit", evidence: null, validated: false }] as unknown as ReviewFinding[];
  const { code, stdout } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 0);
  assert.match(stdout, /src\/app\.py  \[Trivial\]  Nit/);
});

test("ANSI escapes in server-derived text are stripped from human output", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [
    { severity: "high", file: "src/app.py", title: "\x1b[31mInjected title\x1b[0m", evidence: "\x1b]0;pwned\x07password = 'x'", validated: true },
  ];
  const { stdout } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.doesNotMatch(stdout, /\x1b/);
  assert.match(stdout, /Injected title/);
  assert.match(stdout, /password = 'x'/);
});

test("running from a subdirectory collects untracked files from the whole repo", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  await mkdir(path.join(dir, "elsewhere"), { recursive: true });
  await writeFile(path.join(dir, "elsewhere/far.txt"), "untracked far away\n");

  let sentDiff = "";
  const { code } = await runCliCaptured(["review", "--json"], {
    cwd: path.join(dir, "src"),
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0);
  assert.match(sentDiff, /print\('changed'\)/);
  assert.match(sentDiff, /elsewhere\/far\.txt/);
});

test("symlinked untracked files are skipped with a note", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "small.txt"), "kept\n");
  await execFileP("ln", ["-s", "/dev/null", path.join(dir, "link.txt")]);

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0);
  assert.doesNotMatch(sentDiff, /link\.txt/);
  assert.match(sentDiff, /small\.txt/);
  assert.match(stderr, /skipped 1 untracked symlink\/special file/);
});

test("--staged works in a repository without commits", async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), "veriforge-cli-test-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  await git(dir, "init", "-q");
  await git(dir, "config", "user.email", "test@example.com");
  await git(dir, "config", "user.name", "Test");
  await writeFile(path.join(dir, "a.txt"), "staged\n");
  await git(dir, "add", "a.txt");

  let sentDiff = "";
  const { code } = await runCliCaptured(["review", "--staged", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });

  assert.equal(code, 0);
  assert.match(sentDiff, /staged/);
});

test("empty --base-url flag exits 2 instead of falling back to the default", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(["review", "--base-url", ""], { cwd: dir });
  assert.equal(code, 2);
  assert.match(stderr, /--base-url requires a URL/);
});

test("null finding elements do not crash and are counted as malformed", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings = [null, { severity: "high", file: "src/app.py", title: "Real finding", validated: true }] as unknown as ReviewFinding[];
  const { code, stdout } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 1);
  const parsed = JSON.parse(stdout) as { cli_summary: { severity_counts: Record<string, number> } };
  assert.equal(parsed.cli_summary.severity_counts.unknown, 1);
  assert.equal(parsed.cli_summary.severity_counts.high, 1);
});

test("carriage returns in server-derived text are stripped from human output", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const findings: ReviewFinding[] = [{ severity: "low", file: "src/app.py", title: "bad\r\ntitle", validated: false }];
  const { stdout } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(completedResult(findings)), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.doesNotMatch(stdout, /\r/);
  assert.match(stdout, /badtitle/);
});

test("non-array warnings are tolerated", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const result = completedResult([], { warnings: "not-an-array" as unknown as string[] });
  const { code } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(result), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 0);
});

// ---------------------------------------------------------------------------
// Review round 1 (PR #77) regressions
// ---------------------------------------------------------------------------

test("completed review with model_status skipped exits 2 after printing the result", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stdout, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(JSON.stringify(completedResult([], { model_status: "skipped", model: undefined })), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
  });
  assert.equal(code, 2);
  assert.match(stdout, /No findings/);
  assert.match(stderr, /without a model review/);
  assert.match(stderr, /model_status: skipped/);
});

test("model_status failed with zero findings exits 2 instead of a clean 0", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(JSON.stringify(completedResult([], { model_status: "failed", model: undefined })), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
  });
  assert.equal(code, 2);
  assert.match(stderr, /model_status: failed/);
});

test("--json output for model_status=failed stays parseable and errors on stderr", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { code, stdout, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(JSON.stringify(completedResult([], { model_status: "failed", model: undefined })), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
  });
  assert.equal(code, 2);
  const parsed = JSON.parse(stdout) as OpenReviewResult & { cli_summary: { exit_code: number } };
  assert.equal(parsed.status, "completed");
  assert.equal(parsed.model_status, "failed");
  assert.equal(parsed.cli_summary.exit_code, 2);
  assert.match(stderr, /model_status: failed/);
});

test("absent model_status keeps the finding-based exit code", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const { job_id: _jobId, model_status: _modelStatus, model: _model, ...withoutModel } = completedResult([]);
  const { code } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(withoutModel), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.equal(code, 0);
});

test("diff sent to the server has no ANSI escapes even with color.ui=always", async (t) => {
  const dir = await makeRepo(t);
  await git(dir, "config", "color.ui", "always");
  await git(dir, "config", "color.diff", "always");
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  await writeFile(path.join(dir, "untracked.txt"), "untracked line\n");
  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.ok(!sentDiff.includes("\x1b"), "diff must not contain ANSI escape bytes");
  assert.ok(!sentDiff.includes("[1m"), "diff must not contain color attributions");
  assert.match(sentDiff, /print\('changed'\)/);
  assert.match(sentDiff, /untracked line/);
});

test("isInsideRealWorkTree rejects a file reached through a symlinked parent outside the repo", async (t) => {
  const dir = await makeRepo(t);
  const outside = await mkdtemp(path.join(tmpdir(), "veriforge-outside-"));
  t.after(() => rm(outside, { recursive: true, force: true }));
  await writeFile(path.join(outside, "secret.txt"), "outside content\n");
  await symlink(outside, path.join(dir, "leakdir"));
  await writeFile(path.join(dir, "inside.txt"), "inside\n");

  assert.equal(await isInsideRealWorkTree(dir, path.join(dir, "inside.txt")), true);
  assert.equal(await isInsideRealWorkTree(dir, path.join(dir, "leakdir", "secret.txt")), false);
  assert.equal(await isInsideRealWorkTree(dir, path.join(outside, "secret.txt")), false);
});

test("isInsideRealWorkTree accepts a repository reached through a symlinked path", async (t) => {
  const real = await makeRepo(t);
  const linkRoot = path.join(await mkdtemp(path.join(tmpdir(), "veriforge-link-")), "repo-link");
  t.after(() => rm(path.dirname(linkRoot), { recursive: true, force: true }));
  await symlink(real, linkRoot);

  assert.equal(await isInsideRealWorkTree(linkRoot, path.join(linkRoot, "src/app.py")), true);
});

test("untracked files under a symlinked directory are not sent and counted", async (t) => {
  const dir = await makeRepo(t);
  const outside = await mkdtemp(path.join(tmpdir(), "veriforge-outside-"));
  t.after(() => rm(outside, { recursive: true, force: true }));
  await writeFile(path.join(outside, "secret.txt"), "outside secret\n");
  await symlink(outside, path.join(dir, "leakdir"));
  await writeFile(path.join(dir, "plain.txt"), "kept\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }) .diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0);
  assert.doesNotMatch(sentDiff, /secret/);
  assert.match(sentDiff, /plain\.txt/);
  // git ls-files lists the symlink itself, so it lands in the special-file skip
  // count; the parent-symlink containment guard itself is covered by the
  // isInsideRealWorkTree unit tests above.
  assert.match(stderr, /skipped.*symlink|skipped.*symlinked directory/);
});

test("base-url errors never echo credentials or query secrets", async (t) => {
  const dir = await makeRepo(t);
  const { code, stderr } = await runCliCaptured(
    ["review", "--base-url", "https://user:secretpass@example.com/?token=abc123"],
    { cwd: dir },
  );
  assert.equal(code, 2);
  assert.doesNotMatch(stderr, /secretpass/);
  assert.doesNotMatch(stderr, /abc123/);
  assert.match(stderr, /must not include a query or fragment/);
  assert.match(stderr, /example\.com/);

  const parsed = await runCliCaptured(["review", "--base-url", "https://user:secretpass@bad host"], { cwd: dir });
  assert.equal(parsed.code, 2);
  assert.doesNotMatch(parsed.stderr, /secretpass/);

  const protocol = await runCliCaptured(["review", "--base-url", "ftp://example.com"], { cwd: dir });
  assert.equal(protocol.code, 2);
  assert.match(protocol.stderr, /must use http or https/);
});

test("git diff does not execute external diff drivers or textconv filters", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  await writeFile(path.join(dir, ".gitattributes"), "*.py diff=hexconv\n");
  await git(dir, "config", "diff.external", "echo EXT-DRIVER-RAN");
  await git(dir, "config", "diff.hexconv.textconv", "echo TEXTCONV-RAN");
  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.doesNotMatch(sentDiff, /EXT-DRIVER-RAN/, "external diff driver must not run");
  assert.doesNotMatch(sentDiff, /TEXTCONV-RAN/, "textconv filter must not run");
  assert.match(sentDiff, /print\('changed'\)/);
});

test("a git failure resolving HEAD~1 is reported with detail, not as a missing parent", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('second')\n");
  await git(dir, "commit", "-aqm", "second");
  const parentSha = (await git(dir, "rev-parse", "HEAD~1")).trim();
  await rm(path.join(dir, ".git", "objects", parentSha.slice(0, 2), parentSha.slice(2)));
  const { code, stderr } = await runCliCaptured(["review", "--committed"], { cwd: dir });
  assert.equal(code, 2);
  assert.doesNotMatch(stderr, /no parent commit/);
  assert.match(stderr, /git rev-list failed|git rev-list timed out/i);
});

// ---------------------------------------------------------------------------
// Review round 2 (PR #77) regressions
// ---------------------------------------------------------------------------

test("sanitizeLine removes whole escape sequences before stripping control bytes", () => {
  assert.equal(sanitizeLine("\x1b[31mred\x1b[0m"), "red");
  assert.equal(sanitizeLine("\x1b]0;pwned\x07title\n"), "title");
  assert.equal(sanitizeLine("plain"), "plain");
});

test("ANSI sequences in server warnings are fully stripped on stderr", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");
  const result = completedResult([], { warnings: ["\x1b[31mcareful\x1b[0m"] });
  const { stderr } = await runCliCaptured(["review"], {
    cwd: dir,
    fetchImpl: async () => new Response(JSON.stringify(result), { status: 200, headers: { "content-type": "application/json" } }),
  });
  assert.doesNotMatch(stderr, /\x1b/);
  assert.doesNotMatch(stderr, /\[31m/);
  assert.match(stderr, /careful/);
});

test("repository toplevel path with a trailing space is preserved", async (t) => {
  const parent = await mkdtemp(path.join(tmpdir(), "veriforge-cli-space-"));
  t.after(() => rm(parent, { recursive: true, force: true }));
  const dir = path.join(parent, "project ");
  await mkdir(dir);
  await git(dir, "init", "-q");
  await git(dir, "config", "user.email", "test@example.com");
  await git(dir, "config", "user.name", "Test");
  await writeFile(path.join(dir, "a.txt"), "one\n");
  await git(dir, "add", "-A");
  await git(dir, "commit", "-qm", "initial");
  await writeFile(path.join(dir, "a.txt"), "two\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /-one/);
  assert.match(sentDiff, /\+two/);
});

test("--base with a ref that also names a checkout path still diffs the ref", async (t) => {
  const dir = await makeRepo(t);
  await git(dir, "tag", "v1");
  await writeFile(path.join(dir, "v1"), "i am a file named v1\n");
  await git(dir, "add", "v1");
  await git(dir, "commit", "-qm", "add path named v1");
  await writeFile(path.join(dir, "src/app.py"), "print('changed after tag')\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--base", "v1", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /print\('changed after tag'\)/);
});

test("default mode works when a checkout path is named HEAD", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "HEAD"), "path named HEAD\n");
  await git(dir, "add", "HEAD");
  await git(dir, "commit", "-qm", "add HEAD path");
  await writeFile(path.join(dir, "src/app.py"), "print('changed')\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /print\('changed'\)/);
});

test("untracked file named `-` is diffed as a file, not read from stdin", async (t) => {
  const dir = await makeRepo(t);
  await writeFile(path.join(dir, "-"), "dash content\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /diff --git a\/- b\/-/);
  assert.match(sentDiff, /\+dash content/);
  assert.doesNotMatch(stderr, /skipped/);
});

test("untracked FIFO does not block or leak into the submitted diff", async (t) => {
  const dir = await makeRepo(t);
  await execFileP("mkfifo", [path.join(dir, "pipe.fifo")]);
  await writeFile(path.join(dir, "plain.txt"), "kept\n");

  let sentDiff = "";
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentDiff = (JSON.parse(String(init?.body ?? "{}")) as { diff: string }).diff;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  // git ls-files --others does not list the FIFO, and even if a regular file is
  // swapped for a FIFO after listing, the non-blocking open + handle fstat skip it.
  assert.equal(code, 0, `exit code; stderr: ${stderr}`);
  assert.match(sentDiff, /plain\.txt/);
  assert.doesNotMatch(sentDiff, /pipe\.fifo/);
});

test("bin wrapper exits 2 when dist/index.js is missing", async (t) => {
  const tmp = await mkdtemp(path.join(tmpdir(), "veriforge-cli-bin-"));
  t.after(() => rm(tmp, { recursive: true, force: true }));
  await mkdir(path.join(tmp, "bin"), { recursive: true });
  await copyFile(new URL("../../bin/veriforge.js", import.meta.url), path.join(tmp, "bin", "veriforge.js"));
  // No dist/ next to the copied bin: the not-built branch must exit 2 (errors),
  // never 1 (reserved for review findings).
  const outcome = await execFileP(process.execPath, [path.join(tmp, "bin", "veriforge.js")]).then(
    () => ({ code: 0 as number | undefined, stderr: "" }),
    (err: NodeJS.ErrnoException & { code?: number | string; stderr?: string }) => ({ code: err.code, stderr: err.stderr ?? "" }),
  );
  assert.equal(outcome.code, 2);
  assert.match(outcome.stderr, /not built yet/);
});

test("default review attaches full modified files and unchanged CSS token consumers while excluding secrets", async (t) => {
  const dir = await makeRepo(t, {
    "src/styles/tokens.css": ":root {\n  --legacy-primary: #111827;\n}\n",
    "src/consumer.ts": "export const css = '.mode-btn { background: var(--legacy-primary); color: #ffffff; }';\n",
    "src/helper.ts": "export function helper() { return 1; }\n",
    "src/app.ts": "import { helper } from './helper.js';\nexport const x = helper();\n",
    ".env.local": "SECRET_KEY=do-not-send\n",
  });
  await writeFile(path.join(dir, "src/styles/tokens.css"), ":root {\n  --legacy-primary: #f4f4f5;\n}\n");
  await writeFile(path.join(dir, "src/app.ts"), "import { helper } from './helper.js';\nexport const x = helper() + 1;\n");

  let sentBody: {
    diff?: string;
    full_files?: { path: string; content: string }[];
    context_files?: { path: string; content: string }[];
  } = {};
  const { code, stderr } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentBody = JSON.parse(String(init?.body ?? "{}")) as typeof sentBody;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `stderr: ${stderr}`);
  const fullPaths = (sentBody.full_files ?? []).map((f) => f.path);
  const ctxPaths = (sentBody.context_files ?? []).map((f) => f.path);
  assert.ok(fullPaths.includes("src/styles/tokens.css"), `expected tokens.css in full_files: ${JSON.stringify(fullPaths)}`);
  assert.ok(fullPaths.includes("src/app.ts"), `expected app.ts in full_files: ${JSON.stringify(fullPaths)}`);
  assert.ok(ctxPaths.includes("src/consumer.ts"), `expected consumer.ts in context_files: ${JSON.stringify(ctxPaths)}`);
  assert.ok(ctxPaths.includes("src/helper.ts"), `expected helper.ts in context_files: ${JSON.stringify(ctxPaths)}`);
  assert.ok(!fullPaths.includes(".env.local") && !ctxPaths.includes(".env.local"), "sensitive .env.local must never be attached");
});

test("--no-context sends only the unified diff without full_files or context_files", async (t) => {
  const dir = await makeRepo(t, {
    "src/styles/tokens.css": ":root {\n  --legacy-primary: #111827;\n}\n",
    "src/consumer.ts": "export const css = '.mode-btn { background: var(--legacy-primary); color: #ffffff; }';\n",
  });
  await writeFile(path.join(dir, "src/styles/tokens.css"), ":root {\n  --legacy-primary: #f4f4f5;\n}\n");

  let sentBody: Record<string, unknown> = {};
  const { code, stderr } = await runCliCaptured(["review", "--no-context", "--json"], {
    cwd: dir,
    fetchImpl: async (_input, init) => {
      sentBody = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
      return new Response(JSON.stringify(completedResult([])), { status: 200, headers: { "content-type": "application/json" } });
    },
  });
  assert.equal(code, 0, `stderr: ${stderr}`);
  assert.equal(sentBody.full_files, undefined);
  assert.equal(sentBody.context_files, undefined);
  assert.match(stderr, /Only that diff leaves this machine/);
});

test("sanitizeLine handles many unterminated OSC prefixes in linear time", () => {
  const payload = "\x1b]".repeat(25_000) + "clean";
  const started = Date.now();
  const out = sanitizeLine(payload);
  assert.ok(Date.now() - started < 500, "sanitizeLine took too long on unterminated OSC sequences");
  assert.ok(out.endsWith("clean"));
  assert.ok(!out.includes("\x1b"));
});

test("--json emits compact JSON without indentation amplification", async (t) => {
  const dir = await makeRepo(t, { "a.txt": "before\n" });
  await writeFile(path.join(dir, "a.txt"), "after\n");
  let nested: unknown = "leaf";
  for (let i = 0; i < 40; i += 1) {
    nested = { next: nested };
  }
  const { code, stdout } = await runCliCaptured(["review", "--json"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(JSON.stringify({ ...completedResult([]), extra: nested }), {
        status: 200,
        headers: { "content-type": "application/json" },
      }),
  });
  assert.equal(code, 0);
  assert.ok(!stdout.trimEnd().includes("\n"), "JSON output should be compact single-line");
  const parsed = JSON.parse(stdout) as { extra: unknown; cli_summary: { exit_code: number } };
  assert.equal(parsed.cli_summary.exit_code, 0);
  assert.ok(parsed.extra !== undefined);
});

test("report-bug --help prints subcommand usage and exits 0", async () => {
  const { code, stdout } = await runCliCaptured(["report-bug", "--help"]);
  assert.equal(code, 0);
  assert.match(stdout, /veriforge report-bug/);
  assert.match(stdout, /--title/);
  assert.match(stdout, /--description/);
  assert.match(stdout, /--category/);
  assert.match(stdout, /--review-id/);
});

test("report-bug submits to POST /v1/open/bug-reports without git repo and prints human summary", async (t) => {
  const dir = await mkdtemp(path.join(tmpdir(), "veriforge-cli-bug-nogit-"));
  t.after(() => rm(dir, { recursive: true, force: true }));

  const fake = await startServer((req, res) => {
    assert.equal(req.method, "POST");
    assert.equal(req.url, "/v1/open/bug-reports");
    assert.equal(req.headers.authorization, undefined);
    respond(res, 201, {
      id: "bug-0123456789abcdef01234567",
      status: "received",
      title: "Missed race condition",
      description: "Shared map accessed without lock",
      category: "missed-bug",
      review_id: "open-0123456789abcdef01234567",
      created_at: "2026-12-17T08:00:00Z",
      rate_limit: { limit: 30, remaining: 29, reset_at: "2026-12-17T09:00:00Z" },
    });
  });
  t.after(() => fake.close());

  const { code, stdout, stderr } = await runCliCaptured(
    [
      "report-bug",
      "--title",
      "Missed race condition",
      "--description",
      "Shared map accessed without lock",
      "--category",
      "missed-bug",
      "--review-id",
      "open-0123456789abcdef01234567",
      "--base-url",
      fake.url,
    ],
    { cwd: dir },
  );

  assert.equal(code, 0, `stderr: ${stderr}`);
  assert.equal(fake.requests.length, 1);
  assert.deepEqual(fake.requests[0]?.body, {
    title: "Missed race condition",
    description: "Shared map accessed without lock",
    category: "missed-bug",
    review_id: "open-0123456789abcdef01234567",
  });
  assert.match(stdout, /Bug report submitted\./);
  assert.match(stdout, /ID: bug-0123456789abcdef01234567/);
  assert.match(stdout, /Status: received/);
  assert.match(stdout, /Category: missed-bug/);
});

test("report-bug --json prints server JSON and supports optional fields and leading-dash descriptions", async (t) => {
  const payload = {
    id: "bug-fedcba9876543210fedcba98",
    status: "received",
    title: "False positive on lock",
    description: "- step 1\n- step 2",
    category: "false-positive",
    review_id: "open-fedcba9876543210fedcba98",
    repo: "octo/repo",
    url: "https://github.com/octo/repo/pull/9",
    created_at: "2026-12-17T08:00:00Z",
    rate_limit: { limit: 30, remaining: 28, reset_at: "2026-12-17T09:00:00Z" },
  };
  const fake = await startServer((_req, res) => {
    respond(res, 201, payload);
  });
  t.after(() => fake.close());

  const { code, stdout, stderr } = await runCliCaptured([
    "report-bug",
    "--title=False positive on lock",
    "--description",
    "- step 1\n- step 2",
    "--category",
    "false-positive",
    "--review-id",
    "open-fedcba9876543210fedcba98",
    "--repo",
    "octo/repo",
    "--url",
    "https://github.com/octo/repo/pull/9",
    "--contact",
    "dev@example.com",
    "--json",
    "--base-url",
    fake.url,
  ]);

  assert.equal(code, 0, `stderr: ${stderr}`);
  assert.deepEqual(JSON.parse(stdout), payload);
  assert.deepEqual(fake.requests[0]?.body, {
    title: "False positive on lock",
    description: "- step 1\n- step 2",
    category: "false-positive",
    review_id: "open-fedcba9876543210fedcba98",
    repo: "octo/repo",
    url: "https://github.com/octo/repo/pull/9",
    contact: "dev@example.com",
  });
});

test("report-bug validates required options and category before calling the server", async () => {
  let called = false;
  const fetchImpl = (async () => {
    called = true;
    return new Response("{}");
  }) as typeof fetch;

  const missingTitle = await runCliCaptured(["report-bug", "--description", "desc"], { fetchImpl });
  assert.equal(missingTitle.code, 2);
  assert.match(missingTitle.stderr, /--title is required/);
  assert.match(missingTitle.stderr, /veriforge report-bug --help/);

  const missingDesc = await runCliCaptured(["report-bug", "--title", "bug"], { fetchImpl });
  assert.equal(missingDesc.code, 2);
  assert.match(missingDesc.stderr, /--description is required/);

  const badCategory = await runCliCaptured(
    ["report-bug", "--title", "bug", "--description", "desc", "--category", "nope"],
    { fetchImpl },
  );
  assert.equal(badCategory.code, 2);
  assert.match(badCategory.stderr, /invalid --category value/);

  const missingFlagValue = await runCliCaptured(["report-bug", "--title", "--description", "desc"], { fetchImpl });
  assert.equal(missingFlagValue.code, 2);
  assert.match(missingFlagValue.stderr, /option --title requires a value/);

  const longTitle = await runCliCaptured(
    ["report-bug", "--title", "a".repeat(201), "--description", "desc"],
    { fetchImpl },
  );
  assert.equal(longTitle.code, 2);
  assert.match(longTitle.stderr, /--title must be at most 200 characters/);
  assert.match(longTitle.stderr, /veriforge report-bug --help/);

  const longDesc = await runCliCaptured(
    ["report-bug", "--title", "bug", "--description", "a".repeat(10_001)],
    { fetchImpl },
  );
  assert.equal(longDesc.code, 2);
  assert.match(longDesc.stderr, /--description must be at most 10000 characters/);
  assert.match(longDesc.stderr, /veriforge report-bug --help/);

  assert.equal(called, false);
});

test("report-bug accepts trimmed title and description at maximum length", async (t) => {
  const maxTitle = "a".repeat(200);
  const maxDescription = "b".repeat(10_000);
  const fake = await startServer((_req, res) => {
    respond(res, 201, {
      id: "bug-0123456789abcdef01234567",
      status: "received",
      title: maxTitle,
      description: maxDescription,
      category: "other",
      created_at: "2026-12-17T08:00:00Z",
      rate_limit: { limit: 30, remaining: 29, reset_at: "2026-12-17T09:00:00Z" },
    });
  });
  t.after(() => fake.close());

  const { code, stderr } = await runCliCaptured([
    "report-bug",
    "--title",
    ` ${maxTitle} `,
    "--description",
    ` ${maxDescription} `,
    "--base-url",
    fake.url,
  ]);

  assert.equal(code, 0, `stderr: ${stderr}`);
  assert.equal(fake.requests.length, 1);
  assert.deepEqual(fake.requests[0]?.body, {
    title: maxTitle,
    description: maxDescription,
  });
});

test("report-bug returns exit 2 on HTTP errors and malformed responses", async () => {
  const rateLimited = await runCliCaptured(
    ["report-bug", "--title", "bug", "--description", "desc"],
    {
      fetchImpl: async () =>
        new Response(JSON.stringify({ error: { code: "rate_limited", message: "rate limit exceeded" } }), {
          status: 429,
          headers: { "content-type": "application/json" },
        }),
    },
  );
  assert.equal(rateLimited.code, 2);
  assert.match(rateLimited.stderr, /Veriforge API error 429: rate limit exceeded/);

  const malformed = await runCliCaptured(
    ["report-bug", "--title", "bug", "--description", "desc"],
    {
      fetchImpl: async () =>
        new Response(JSON.stringify({ ok: true }), {
          status: 201,
          headers: { "content-type": "application/json" },
        }),
    },
  );
  assert.equal(malformed.code, 2);
  assert.match(malformed.stderr, /missing id or status/);
});

test("human review output renders findings strictly ordered critical -> high -> medium -> low -> info", async (t) => {
  const dir = await makeRepo(t, { "app.ts": "export const x = 1;\n" });
  await writeFile(path.join(dir, "app.ts"), "export const x = 2;\n");

  const { code, stdout, stderr } = await runCliCaptured(["review", "--no-context", "--fail-on", "never"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(
        JSON.stringify(
          completedResult([
            { severity: "low", file: "a.css", line: 1, title: "CSS hidden override" },
            { severity: "medium", file: "b.go", line: 2, title: "Medium warning" },
            { severity: "critical", file: "z.go", line: 3, title: "Proof digest defaults true" },
            { severity: "high", file: "y.go", line: 4, title: "Blocking mutex on /healthz" },
            { severity: "info", file: "c.md", line: 5, title: "Info note" },
          ]),
        ),
        { status: 200, headers: { "content-type": "application/json" } },
      ),
  });
  assert.equal(code, 0, `stderr: ${stderr}`);
  const critIdx = stdout.indexOf("[Critical]");
  const majorIdx = stdout.indexOf("[Major]");
  const minorIdx = stdout.indexOf("[Minor]");
  const trivialIdx = stdout.indexOf("[Trivial]");
  const nitpickIdx = stdout.indexOf("[Nitpick]");
  assert.ok(
    critIdx !== -1 && critIdx < majorIdx && majorIdx < minorIdx && minorIdx < trivialIdx && trivialIdx < nitpickIdx,
    `expected severity-first order, got:\n${stdout}`,
  );
  assert.match(stdout, /Summary: 5 finding\(s\) \(1 Critical, 1 Major, 1 Minor, 1 Trivial, 1 Nitpick\)/);

  // --fail-on accepts head-to-head aliases (major -> high)
  const majorFail = await runCliCaptured(["review", "--no-context", "--fail-on", "major"], {
    cwd: dir,
    fetchImpl: async () =>
      new Response(
        JSON.stringify(completedResult([{ severity: "high", file: "y.go", line: 4, title: "Blocking mutex on /healthz" }])),
        { status: 200, headers: { "content-type": "application/json" } },
      ),
  });
  assert.equal(majorFail.code, 1);
});

test("veriforge feedback submits metadata-only outcome with API key and validates inputs", async () => {
  const fp = "c".repeat(64);
  let capturedAuth: string | null = null;
  let capturedBody: Record<string, unknown> | undefined;

  const ok = await runCliCaptured(
    [
      "feedback",
      "--outcome",
      "fixed",
      "--fingerprint",
      fp,
      "--category",
      "security",
      "--language",
      "Go",
      "--pattern-ids",
      "pb-go-auth-check",
      "--json",
    ],
    {
      env: { VERIFORGE_API_KEY: "vf_live_clitest" },
      fetchImpl: async (_input, init) => {
        capturedAuth = new Headers(init?.headers).get("authorization");
        capturedBody = JSON.parse(String(init?.body)) as Record<string, unknown>;
        return new Response(
          JSON.stringify({
            id: "out-0123456789abcdef01234567",
            updated: false,
            finding_fingerprint: fp,
            outcome: "fixed",
            category: "security",
            language: "Go",
            source: "cli",
          }),
          { status: 201, headers: { "content-type": "application/json" } },
        );
      },
    },
  );
  assert.equal(ok.code, 0, `stderr: ${ok.stderr}`);
  assert.equal(capturedAuth, "Bearer vf_live_clitest");
  assert.deepEqual(capturedBody, {
    outcome: "fixed",
    source: "cli",
    finding_fingerprint: fp,
    category: "security",
    language: "Go",
    pattern_ids: ["pb-go-auth-check"],
  });

  const missingKey = await runCliCaptured(["feedback", "--outcome", "accepted", "--fingerprint", fp], {
    env: {},
  });
  assert.equal(missingKey.code, 2);
  assert.match(missingKey.stderr, /VERIFORGE_API_KEY/);

  const badOutcome = await runCliCaptured(["feedback", "--outcome", "bogus", "--fingerprint", fp], {
    env: { VERIFORGE_API_KEY: "vf_live_clitest" },
  });
  assert.equal(badOutcome.code, 2);
  assert.match(badOutcome.stderr, /--outcome/);

  const overflowIndex = await runCliCaptured(
    ["feedback", "--outcome", "fixed", "--job-id", "open-0123456789abcdef01234567", "--finding-index", "99999999999999999999"],
    { env: { VERIFORGE_API_KEY: "vf_live_clitest" } },
  );
  assert.equal(overflowIndex.code, 2);
  assert.match(overflowIndex.stderr, /between 0 and 1000/);
});
