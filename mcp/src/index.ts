#!/usr/bin/env node

import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { z } from "zod";

import {
  VeriforgeClient,
  type BugReportInput,
  type BugReportResult,
  type OpenReviewResult,
  type OutcomeBankStats,
  type RecordOutcomeInput,
  type RecordOutcomeResult,
  type SubmitReviewOptions,
} from "@sieralabsveriforge/sdk";

export interface VeriforgeReviewClient {
  submitPullRequestReview(pullRequestUrl: string, options?: SubmitReviewOptions): Promise<OpenReviewResult>;
  submitDiffReview(diff: string, options?: SubmitReviewOptions): Promise<OpenReviewResult>;
  getOpenReview(jobId: string): Promise<OpenReviewResult>;
  reportBug(input: BugReportInput): Promise<BugReportResult>;
  recordOutcome?(input: RecordOutcomeInput): Promise<RecordOutcomeResult>;
  getOutcomeStats?(): Promise<OutcomeBankStats>;
}

export interface VeriforgeMcpServerOptions {
  client?: VeriforgeReviewClient;
}

function jsonResult(value: unknown) {
  return {
    content: [
      {
        type: "text" as const,
        text: JSON.stringify(value, null, 2),
      },
    ],
  };
}

export function createVeriforgeMcpServer(options: VeriforgeMcpServerOptions = {}): McpServer {
  const client = options.client ?? new VeriforgeClient({
    baseUrl: process.env.VERIFORGE_BASE_URL,
  });

  const server = new McpServer({
    name: "veriforge",
    version: "0.1.0",
  });

  const modeSchema = z.enum(["review", "security", "qa"]).describe("Review mode; use review for general defects, security for exploit-oriented review, or qa for test and behavior risks");
  const waitSchema = z.boolean().optional().describe("Wait for a terminal result; false returns a queued job for polling");
  const waitSecondsSchema = z.number().int().min(1).max(900).optional().describe("Maximum seconds the service should wait before returning a queued result");

  server.registerTool(
    "veriforge_review_pull_request",
    {
      title: "Review public GitHub pull request",
      description: "Submit a public GitHub pull request URL to Veriforge and return findings as JSON. No API key, account, or token is required. Check the truncation object: when truncation.partial is true the input exceeded the review limits (50 files, 2,000,000 characters, 20 chunks) and findings cover only the reviewed portion; never present a partial review as a full or clean review.",
      inputSchema: {
        pull_request_url: z.string().min(1).describe("Public GitHub pull request URL, for example https://github.com/owner/repo/pull/123"),
        mode: modeSchema.optional(),
        wait: waitSchema,
        wait_seconds: waitSecondsSchema,
      },
    },
    async ({ pull_request_url, mode, wait, wait_seconds }) => jsonResult(await client.submitPullRequestReview(pull_request_url, {
      mode,
      wait: wait ?? false,
      waitSeconds: wait_seconds,
    })),
  );

  server.registerTool(
    "veriforge_review_diff",
    {
      title: "Review unified diff",
      description: "Submit a unified diff to Veriforge and return findings as JSON. No API key, account, or token is required. Check the truncation object: when truncation.partial is true the input exceeded the review limits (50 files, 2,000,000 characters, 20 chunks) and findings cover only the reviewed portion; never present a partial review as a full or clean review.",
      inputSchema: {
        diff: z.string().min(1).describe("Unified diff text to review"),
        mode: modeSchema.optional(),
        wait: waitSchema,
        wait_seconds: waitSecondsSchema,
      },
    },
    async ({ diff, mode, wait, wait_seconds }) => jsonResult(await client.submitDiffReview(diff, {
      mode,
      wait: wait ?? false,
      waitSeconds: wait_seconds,
    })),
  );

  server.registerTool(
    "veriforge_get_review",
    {
      title: "Get open review result",
      description: "Poll a Veriforge open review job returned by veriforge_review_pull_request or veriforge_review_diff. When truncation.partial is true, report the review as partial with its received-versus-reviewed counts, never as a full or clean review.",
      inputSchema: {
        job_id: z.string().regex(/^open-[0-9a-f]{24}$/).describe("Open review job id such as open-0123456789abcdef01234567"),
      },
    },
    async ({ job_id }) => jsonResult(await client.getOpenReview(job_id)),
  );

  server.registerTool(
    "veriforge_report_bug",
    {
      title: "Report a Veriforge bug",
      description: "Submit a bug report (missed bug, false positive, product bug, or other feedback) to Veriforge. No API key, account, or token is required.",
      inputSchema: {
        title: z.string().trim().min(1).max(200).describe("Short summary of the bug"),
        description: z.string().trim().min(1).max(10000).describe("Detailed description, reproduction steps, or context"),
        category: z.enum(["missed-bug", "false-positive", "product-bug", "other"]).optional().describe("Bug category: missed-bug, false-positive, product-bug, or other (default other)"),
        review_id: z.string().max(128).optional().describe("Optional related Veriforge review job id, for example open-0123456789abcdef01234567"),
        repo: z.string().max(256).optional().describe("Optional related repository, for example owner/repo"),
        url: z.string().max(2048).optional().describe("Optional related pull request, issue, or page URL"),
        contact: z.string().max(256).optional().describe("Optional contact email or handle for follow-up"),
      },
    },
    async ({ title, description, category, review_id, repo, url, contact }) => jsonResult(await client.reportBug({
      title,
      description,
      category,
      reviewId: review_id,
      repo,
      url,
      contact,
    })),
  );

  server.registerTool(
    "veriforge_record_outcome",
    {
      title: "Record a finding outcome",
      description: "Record a metadata-only finding outcome (accepted, fixed, rejected, false_positive, ignored) in the Veriforge Outcome Bank. Requires VERIFORGE_API_KEY. Never accepts or stores source code.",
      inputSchema: {
        outcome: z.enum(["accepted", "fixed", "rejected", "false_positive", "ignored"]).describe("Finding disposition"),
        finding_fingerprint: z.string().regex(/^[0-9a-f]{64}$/).optional().describe("64-character lowercase SHA-256 finding fingerprint"),
        job_id: z.string().max(128).optional().describe("Veriforge review job id (pair with finding_index when finding_fingerprint is omitted)"),
        finding_index: z.number().int().min(0).max(1000).optional().describe("Zero-based finding index in job_id"),
        pattern_ids: z.array(z.string().regex(/^(?:pb|sb)-[a-z0-9][a-z0-9-]{1,124}$/)).max(10).optional().describe("Optional hint pattern IDs"),
        category: z.enum(["concurrency", "error-handling", "security", "resource-lifecycle", "api-contract", "ui-state", "data-integrity", "uncategorized"]).optional(),
        language: z.enum(["Go", "Rust", "TypeScript", "JavaScript", "Python", "Gno", "Markdown", "CSS", "TOML", "YAML", "Other"]).optional(),
        repo: z.string().max(200).optional().describe("Optional owner/repo (hashed server-side, never stored raw)"),
      },
    },
    async ({ outcome, finding_fingerprint, job_id, finding_index, pattern_ids, category, language, repo }) => {
      if (!client.recordOutcome) {
        throw new Error("configured Veriforge client does not support recordOutcome");
      }
      return jsonResult(await client.recordOutcome({
        outcome,
        findingFingerprint: finding_fingerprint,
        jobId: job_id,
        findingIndex: finding_index,
        patternIds: pattern_ids,
        category,
        language,
        repo,
        source: "mcp",
      }));
    },
  );

  server.registerTool(
    "veriforge_outcome_stats",
    {
      title: "Get public Outcome Bank aggregate stats",
      description: "Fetch live aggregate-only Outcome Bank metrics (totals, acceptance rate, outcome/category/language breakdowns). No API key required.",
      inputSchema: {},
    },
    async () => {
      if (!client.getOutcomeStats) {
        throw new Error("configured Veriforge client does not support getOutcomeStats");
      }
      return jsonResult(await client.getOutcomeStats());
    },
  );

  return server;
}

export async function runVeriforgeMcpServer(): Promise<void> {
  await createVeriforgeMcpServer().connect(new StdioServerTransport());
}
