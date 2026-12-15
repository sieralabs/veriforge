import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { mkdtemp, readFile, rm, writeFile, mkdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import test from "node:test";
import { promisify } from "node:util";

import { runCli, VERSION } from "../src/index.js";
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
  assert.match(stdout, /src\/app\.py:42  \[high\]  Hardcoded credential/);
  assert.match(stdout, /^ {6}password = 'hunter2'$/m);
  assert.match(stdout, /src\/app\.py:7  \[low\]  Style nit/);
  assert.match(stdout, /Summary: 2 finding\(s\) \(1 high, 1 low\)/);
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
  assert.match(stderr, /warning: the review was truncated/);
  assert.match(stdout, /Coverage: chunks 2\/3 reviewed, 1 failed; files 3\/4; failed chunks 1 \(incomplete\)/);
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
  assert.match(stdout, /src\/app\.py  \[low\]  Nit/);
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
