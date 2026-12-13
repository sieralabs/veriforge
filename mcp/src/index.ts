#!/usr/bin/env node

import { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import { StdioServerTransport } from "@modelcontextprotocol/sdk/server/stdio.js";
import { z } from "zod";

import { VeriforgeClient } from "@sieralabsveriforge/sdk";

const client = new VeriforgeClient({
  baseUrl: process.env.VERIFORGE_BASE_URL,
});

const server = new McpServer({
  name: "veriforge",
  version: "0.1.0",
});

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

const modeSchema = z.enum(["review", "security", "qa"]).describe("Review mode; use review for general defects, security for exploit-oriented review, or qa for test and behavior risks");
const waitSchema = z.boolean().optional().describe("Wait for a terminal result; false returns a queued job for polling");
const waitSecondsSchema = z.number().int().min(1).max(900).optional().describe("Maximum seconds the service should wait before returning a queued result");

server.registerTool(
  "veriforge_review_pull_request",
  {
    title: "Review public GitHub pull request",
    description: "Submit a public GitHub pull request URL to Veriforge and return findings as JSON. No API key, account, or token is required.",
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
    description: "Submit a unified diff to Veriforge and return findings as JSON. No API key, account, or token is required.",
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
    description: "Poll a Veriforge open review job returned by veriforge_review_pull_request or veriforge_review_diff.",
    inputSchema: {
      job_id: z.string().regex(/^open-[0-9a-f]{24}$/).describe("Open review job id such as open-0123456789abcdef01234567"),
    },
  },
  async ({ job_id }) => jsonResult(await client.getOpenReview(job_id)),
);

await server.connect(new StdioServerTransport());
