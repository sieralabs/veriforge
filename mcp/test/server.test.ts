import assert from "node:assert/strict";
import test from "node:test";

import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import type {
  BugReportInput,
  BugReportResult,
  OpenReviewResult,
  OutcomeBankStats,
  RecordOutcomeInput,
  RecordOutcomeResult,
  SubmitReviewOptions,
} from "@sieralabsveriforge/sdk";

import { createVeriforgeMcpServer, type VeriforgeReviewClient } from "../src/index.js";

function resultPayload(): OpenReviewResult {
  return {
    job_id: "open-0123456789abcdef01234567",
    status: "queued",
    findings: [],
    model_status: "skipped",
    repository: "octo/repo",
    pull_request: 7,
    pull_request_url: "https://github.com/octo/repo/pull/7",
    commit_sha: "0123456789abcdef0123456789abcdef01234567",
    mode: "review",
    files_reviewed: 0,
    truncated: false,
    truncation: {
      truncated: false,
      partial: false,
      reasons: [],
      limits: { max_files: 50, max_characters: 2000000, max_chunks: 20 },
      files_received: 1,
      files_reviewed: 1,
      files_dropped: 0,
      dropped_files: [],
      dropped_files_omitted: 0,
      partial_files: [],
      partial_files_omitted: 0,
      characters_received: 10,
      characters_reviewed: 10,
      characters_dropped: 0,
      chunks_received: 1,
      chunks_reviewed: 1,
      chunks_dropped: 0,
      received_counts_are_lower_bounds: false,
      summary: "Complete review input: 1 of 1 files and 10 characters admitted within the review limits: 50 files, 2,000,000 characters, 20 chunks.",
    },
    rate_limit: { limit: 30, remaining: 29, reset_at: "2026-01-01T00:00:00Z" },
  };
}

function bugReportPayload(): BugReportResult {
  return {
    id: "bug-0123456789abcdef01234567",
    status: "received",
    title: "Missed race condition",
    description: "Map mutated without mutex in handler",
    category: "missed-bug",
    review_id: "open-0123456789abcdef01234567",
    repo: "octo/repo",
    url: "https://github.com/octo/repo/pull/7",
    created_at: "2026-12-17T08:00:00Z",
    rate_limit: { limit: 30, remaining: 29, reset_at: "2026-12-17T09:00:00Z" },
  };
}

async function connectedClient(reviewClient: VeriforgeReviewClient) {
  const server = createVeriforgeMcpServer({ client: reviewClient });
  const client = new Client({ name: "veriforge-test", version: "0.1.0" });
  const [clientTransport, serverTransport] = InMemoryTransport.createLinkedPair();
  await Promise.all([
    server.connect(serverTransport),
    client.connect(clientTransport),
  ]);
  return { server, client };
}

test("MCP server exposes the open review and bug report tools", async () => {
  const reviewClient: VeriforgeReviewClient = {
    submitPullRequestReview: async () => resultPayload(),
    submitDiffReview: async () => resultPayload(),
    getOpenReview: async () => resultPayload(),
    reportBug: async () => bugReportPayload(),
  };
  const { server, client } = await connectedClient(reviewClient);
  try {
    const { tools } = await client.listTools();
    assert.deepEqual(tools.map((tool) => tool.name).sort(), [
      "veriforge_get_review",
      "veriforge_outcome_stats",
      "veriforge_record_outcome",
      "veriforge_report_bug",
      "veriforge_review_diff",
      "veriforge_review_pull_request",
    ]);
  } finally {
    await Promise.all([client.close(), server.close()]);
  }
});

test("pull request tool defaults to asynchronous submission and returns JSON", async () => {
  const calls: Array<{ pullRequestUrl: string; options?: SubmitReviewOptions }> = [];
  const reviewClient: VeriforgeReviewClient = {
    submitPullRequestReview: async (pullRequestUrl, options) => {
      calls.push({ pullRequestUrl, options });
      return resultPayload();
    },
    submitDiffReview: async () => resultPayload(),
    getOpenReview: async () => resultPayload(),
    reportBug: async () => bugReportPayload(),
  };
  const { server, client } = await connectedClient(reviewClient);
  try {
    const result = await client.callTool({
      name: "veriforge_review_pull_request",
      arguments: { pull_request_url: "https://github.com/octo/repo/pull/7" },
    });

    assert.deepEqual(calls, [{
      pullRequestUrl: "https://github.com/octo/repo/pull/7",
      options: { mode: undefined, wait: false, waitSeconds: undefined },
    }]);
    const content = result.content as Array<{ type: string; text: string }>;
    assert.equal(content[0]?.type, "text");
    assert.deepEqual(JSON.parse(content[0]?.text ?? ""), resultPayload());
  } finally {
    await Promise.all([client.close(), server.close()]);
  }
});

test("get review tool forwards the open job id", async () => {
  const jobIds: string[] = [];
  const reviewClient: VeriforgeReviewClient = {
    submitPullRequestReview: async () => resultPayload(),
    submitDiffReview: async () => resultPayload(),
    getOpenReview: async (jobId) => {
      jobIds.push(jobId);
      return { ...resultPayload(), status: "completed", model_status: "reviewed" };
    },
    reportBug: async () => bugReportPayload(),
  };
  const { server, client } = await connectedClient(reviewClient);
  try {
    await client.callTool({
      name: "veriforge_get_review",
      arguments: { job_id: "open-0123456789abcdef01234567" },
    });

    assert.deepEqual(jobIds, ["open-0123456789abcdef01234567"]);
  } finally {
    await Promise.all([client.close(), server.close()]);
  }
});

test("report bug tool forwards fields and returns JSON", async () => {
  const reports: BugReportInput[] = [];
  const reviewClient: VeriforgeReviewClient = {
    submitPullRequestReview: async () => resultPayload(),
    submitDiffReview: async () => resultPayload(),
    getOpenReview: async () => resultPayload(),
    reportBug: async (input) => {
      reports.push(input);
      return bugReportPayload();
    },
  };
  const { server, client } = await connectedClient(reviewClient);
  try {
    const result = await client.callTool({
      name: "veriforge_report_bug",
      arguments: {
        title: "Missed race condition",
        description: "Map mutated without mutex in handler",
        category: "missed-bug",
        review_id: "open-0123456789abcdef01234567",
        repo: "octo/repo",
        url: "https://github.com/octo/repo/pull/7",
        contact: "dev@example.com",
      },
    });

    assert.deepEqual(reports, [{
      title: "Missed race condition",
      description: "Map mutated without mutex in handler",
      category: "missed-bug",
      reviewId: "open-0123456789abcdef01234567",
      repo: "octo/repo",
      url: "https://github.com/octo/repo/pull/7",
      contact: "dev@example.com",
    }]);
    const content = result.content as Array<{ type: string; text: string }>;
    assert.equal(content[0]?.type, "text");
    assert.deepEqual(JSON.parse(content[0]?.text ?? ""), bugReportPayload());
  } finally {
    await Promise.all([client.close(), server.close()]);
  }
});

test("record outcome and outcome stats tools delegate cleanly", async () => {
  const recorded: RecordOutcomeInput[] = [];
  const fp = "b".repeat(64);
  const outcomeRes: RecordOutcomeResult = {
    id: "out-0123456789abcdef01234567",
    updated: false,
    finding_fingerprint: fp,
    outcome: "fixed",
    category: "security",
    language: "Go",
    source: "mcp",
    timestamp: "2026-12-19T12:00:00Z",
    rate_limit: { limit: 120, remaining: 119, reset_at: "2026-12-19T13:00:00Z" },
  };
  const statsRes: OutcomeBankStats = {
    bank: "outcome",
    available: true,
    total: 46,
    decided_total: 46,
    acceptance_rate: 0.8478,
    by_outcome: { fixed: 39, false_positive: 7 },
    by_category: { security: 14 },
    by_language: { Go: 19 },
    by_source: { seed_dogfood: 45, mcp: 1 },
    weighted_patterns: 0,
    weights_enabled: false,
    generated_at: "2026-12-19T12:00:00Z",
  };
  const reviewClient: VeriforgeReviewClient = {
    submitPullRequestReview: async () => resultPayload(),
    submitDiffReview: async () => resultPayload(),
    getOpenReview: async () => resultPayload(),
    reportBug: async () => bugReportPayload(),
    recordOutcome: async (input) => {
      recorded.push(input);
      return outcomeRes;
    },
    getOutcomeStats: async () => statsRes,
  };
  const { server, client } = await connectedClient(reviewClient);
  try {
    const recResult = await client.callTool({
      name: "veriforge_record_outcome",
      arguments: {
        outcome: "fixed",
        finding_fingerprint: fp,
        category: "security",
        language: "Go",
      },
    });
    assert.deepEqual(recorded, [{
      outcome: "fixed",
      findingFingerprint: fp,
      jobId: undefined,
      findingIndex: undefined,
      patternIds: undefined,
      category: "security",
      language: "Go",
      repo: undefined,
      source: "mcp",
    }]);
    const recContent = recResult.content as Array<{ type: string; text: string }>;
    assert.deepEqual(JSON.parse(recContent[0]?.text ?? ""), outcomeRes);

    const statsResult = await client.callTool({ name: "veriforge_outcome_stats", arguments: {} });
    const statsContent = statsResult.content as Array<{ type: string; text: string }>;
    assert.deepEqual(JSON.parse(statsContent[0]?.text ?? ""), statsRes);
  } finally {
    await Promise.all([client.close(), server.close()]);
  }
});
