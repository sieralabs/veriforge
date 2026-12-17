import assert from "node:assert/strict";
import test from "node:test";

import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { InMemoryTransport } from "@modelcontextprotocol/sdk/inMemory.js";
import type { BugReportInput, BugReportResult, OpenReviewResult, SubmitReviewOptions } from "@sieralabsveriforge/sdk";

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
