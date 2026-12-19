export const GITHUB_REPO_URL = 'https://github.com/veriforgeai/veriforge'
export const GITHUB_APP_INSTALL_URL = 'https://github.com/apps/veriforge-code-review'
export const SIERA_LABS_URL = 'https://sieralabs.com'

export const NPM_PACKAGE_URLS = {
  cli: 'https://www.npmjs.com/package/@sieralabsveriforge/cli',
  sdk: 'https://www.npmjs.com/package/@sieralabsveriforge/sdk',
  mcp: 'https://www.npmjs.com/package/@sieralabsveriforge/mcp',
} as const

export const INSTALL_COMMANDS = {
  cliNpx: 'npx -y @sieralabsveriforge/cli review',
  cliGlobal: 'npm install -g @sieralabsveriforge/cli',
  cliBinary: 'veriforge',
  sdk: 'npm install @sieralabsveriforge/sdk',
  mcpNpx: 'npx -y @sieralabsveriforge/mcp',
  mcpBinary: 'veriforge-mcp',
  apiEndpoint: 'https://veriforge.sieralabs.com/v1/open/reviews',
  apiSubmitCurl: [
    'curl -sS -X POST https://veriforge.sieralabs.com/v1/open/reviews \\',
    '  -H "Content-Type: application/json" \\',
    '  -d \'{"diff":"diff --git a/app.go b/app.go\\n--- a/app.go\\n+++ b/app.go\\n@@ -1,1 +1,1 @@\\n-old\\n+new\\n","wait":false}\'',
  ].join('\n'),
  apiPollCurl: 'curl -sS https://veriforge.sieralabs.com/v1/open/reviews/{job_id}',
} as const

export const PRICING_FACTS = {
  priceLabel: '$0',
  accessModel: 'Free open access — no account, no API key',
  reviewsPerHourPerIp: 30,
  githubAppReviewsPerHour: 20,
  maxFiles: 50,
  maxCharacters: 2_000_000,
  maxFileCharacters: 200_000,
  maxChunkCharacters: 400_000,
  maxChunks: 20,
  maxRequestBodyMiB: 8,
  sandboxTimeoutSeconds: 10,
  paidPlanStatus: 'There is no paid plan today, and open-access limits may change.',
} as const
