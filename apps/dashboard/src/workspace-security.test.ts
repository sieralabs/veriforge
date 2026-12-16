import { describe, expect, it } from 'vitest'
import {
  buildFixPrompt,
  buildMarkdownReport,
  countFindingsBySeverity,
  filterFindingsBySeverity,
  findDiffLineRange,
  sortFindingsBySeverity,
  type WorkspaceFinding,
  type WorkspaceReviewResult,
} from './workspace'
import {
  buildOsvAdvisoryUrl,
  computeCvssV3BaseScore,
  detectManifestKind,
  isSecurityFinding,
  mapOsvSeverity,
  MAX_OSV_DETAIL_FETCHES,
  MAX_OSV_QUERIED_DEPS,
  MAX_RUNTIME_FINDINGS,
  OSV_ADVISORY_URL_PREFIX,
  OSV_QUERYBATCH_URL,
  OSV_VULN_API_PREFIX,
  parseCargoTomlDependencies,
  parseCargoTomlManifest,
  parseGoModDependencies,
  parseGoModManifest,
  parsePackageJsonDependencies,
  parsePackageJsonManifest,
  parseRequirementsTxtDependencies,
  parseRequirementsTxtManifest,
  queryOsvDependencies,
  redactSecretEvidence,
  runWorkspaceSecurityChecks,
  scanRuntimeRisks,
  type SecurityFinding,
} from './workspace-security'

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  })
}

describe('detectManifestKind', () => {
  it('detects supported manifests by basename including nested paths', () => {
    expect(detectManifestKind('package.json')).toEqual({ manifestKind: 'package.json', ecosystem: 'npm' })
    expect(detectManifestKind('apps/dashboard/package.json')).toEqual({
      manifestKind: 'package.json',
      ecosystem: 'npm',
    })
    expect(detectManifestKind('services/platform-go/go.mod')).toEqual({
      manifestKind: 'go.mod',
      ecosystem: 'Go',
    })
    expect(detectManifestKind('crates/core/Cargo.toml')).toEqual({
      manifestKind: 'Cargo.toml',
      ecosystem: 'crates.io',
    })
    expect(detectManifestKind('requirements.txt')).toEqual({
      manifestKind: 'requirements.txt',
      ecosystem: 'PyPI',
    })
    expect(detectManifestKind('src/index.ts')).toBeUndefined()
    expect(detectManifestKind(undefined)).toBeUndefined()
  })
})

describe('manifest parsers', () => {
  it('parses package.json sections, exact/range/wildcard/non-registry specs, line numbers, and install scripts', () => {
    const raw = [
      '{',
      '  "name": "demo-app",',
      '  "scripts": {',
      '    "test": "vitest",',
      '    "postinstall": "node scripts/setup.js --bootstrap"',
      '  },',
      '  "dependencies": {',
      '    "lodash": "4.17.20",',
      '    "express": "^4.18.2",',
      '    "wildcard-pkg": "*",',
      '    "latest-pkg": "latest",',
      '    "git-pkg": "git+https://github.com/org/repo.git#main",',
      '    "tarball-pkg": "https://example.com/pkg.tgz",',
      '    "local-pkg": "file:../local-pkg",',
      '    "ws-pkg": "workspace:*"',
      '  },',
      '  "devDependencies": {',
      '    "lodash": "~4.17.21",',
      '    "linked-pkg": "link:../linked"',
      '  }',
      '}',
    ].join('\n')

    const parsed = parsePackageJsonManifest(raw)
    expect(parsed.parseError).toBeUndefined()
    expect(parsed.installScripts).toEqual([
      { key: 'postinstall', command: 'node scripts/setup.js --bootstrap', line: 5 },
    ])

    const deps = parsePackageJsonDependencies(raw)
    expect(deps).toHaveLength(10)

    const lodashDep = deps.find((d) => d.name === 'lodash' && d.section === 'dependencies')
    expect(lodashDep).toMatchObject({
      name: 'lodash',
      versionSpec: '4.17.20',
      exactVersion: '4.17.20',
      line: 8,
      section: 'dependencies',
    })
    expect(lodashDep?.isRangeMinimum).toBeUndefined()

    const lodashDev = deps.find((d) => d.name === 'lodash' && d.section === 'devDependencies')
    expect(lodashDev).toMatchObject({
      name: 'lodash',
      versionSpec: '~4.17.21',
      exactVersion: '4.17.21',
      isRangeMinimum: true,
      line: 18,
      section: 'devDependencies',
    })

    const express = deps.find((d) => d.name === 'express')
    expect(express).toMatchObject({
      exactVersion: '4.18.2',
      isRangeMinimum: true,
      line: 9,
    })

    const wildcard = deps.find((d) => d.name === 'wildcard-pkg')
    expect(wildcard?.exactVersion).toBeUndefined()
    expect(wildcard?.isUnpinned).toBe(true)

    const latest = deps.find((d) => d.name === 'latest-pkg')
    expect(latest?.exactVersion).toBeUndefined()
    expect(latest?.isUnpinned).toBe(true)

    expect(deps.find((d) => d.name === 'git-pkg')).toMatchObject({ nonRegistrySource: 'git' })
    expect(deps.find((d) => d.name === 'git-pkg')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'tarball-pkg')).toMatchObject({ nonRegistrySource: 'http' })
    expect(deps.find((d) => d.name === 'tarball-pkg')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'local-pkg')).toMatchObject({ nonRegistrySource: 'file' })
    expect(deps.find((d) => d.name === 'local-pkg')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'linked-pkg')).toMatchObject({ nonRegistrySource: 'link' })
    expect(deps.find((d) => d.name === 'linked-pkg')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'ws-pkg')).toMatchObject({ nonRegistrySource: 'workspace' })
    expect(deps.find((d) => d.name === 'ws-pkg')?.exactVersion).toBeUndefined()
  })

  it('handles invalid package.json honestly without crashing', async () => {
    const manifest = parsePackageJsonManifest('{ "dependencies": { bad json }')
    expect(manifest.parseError).toContain('Invalid package.json JSON')
    expect(manifest.dependencies).toEqual([])

    const res = await runWorkspaceSecurityChecks({
      mode: 'code',
      filename: 'package.json',
      text: '{ "dependencies": { bad json }',
    })
    expect(res.dependencyStatus.lookup).toBe('skipped')
    expect(res.dependencyStatus.notes[0]).toContain('Invalid package.json JSON')
    expect(res.findings.some((f) => f.ruleId === 'invalid-manifest-json')).toBe(true)
  })

  it('parses go.mod single require, require blocks, strips leading v, and skips replace directives', () => {
    const goMod = [
      'module example.com/app',
      '',
      'go 1.22',
      '',
      'require github.com/pkg/errors v0.9.1',
      '',
      'require (',
      '  golang.org/x/net v0.17.0 // indirect',
      '  github.com/gin-gonic/gin v1.9.1',
      '  github.com/unpinned/mod latest',
      ')',
      '',
      'replace github.com/foo/bar => ../local-bar',
      '',
      'replace (',
      '  github.com/a/b => github.com/fork/b v1.0.0',
      ')',
    ].join('\n')

    const parsed = parseGoModManifest(goMod)
    expect(parsed.skippedReplaceCount).toBe(2)

    const deps = parseGoModDependencies(goMod)
    expect(deps).toEqual([
      { name: 'github.com/pkg/errors', versionSpec: 'v0.9.1', exactVersion: '0.9.1', line: 5, section: 'require' },
      { name: 'golang.org/x/net', versionSpec: 'v0.17.0', exactVersion: '0.17.0', line: 8, section: 'require' },
      { name: 'github.com/gin-gonic/gin', versionSpec: 'v1.9.1', exactVersion: '1.9.1', line: 9, section: 'require' },
      { name: 'github.com/unpinned/mod', versionSpec: 'latest', isUnpinned: true, line: 10, section: 'require' },
    ])
  })

  it('parses Cargo.toml simple and inline-table dependencies and skips fancier forms honestly', () => {
    const cargo = [
      '[package]',
      'name = "demo"',
      'version = "0.1.0"',
      '',
      '[dependencies]',
      'serde = "1.0.190" # inline comment',
      'regex = "=1.5.4"',
      'tokio = { version = "1.35.0", features = ["full"] }',
      'wild = "*"',
      'forked = { git = "https://github.com/org/forked.git" }',
      'local-crate = { path = "../local" }',
      'shared = { workspace = true }',
      'partial = "1.0"',
      '',
      '[dependencies.subtable_crate]',
      'version = "0.2.0"',
      '',
      '[dev-dependencies]',
      'proptest = "1.4.0"',
    ].join('\n')

    const parsed = parseCargoTomlManifest(cargo)
    expect(parsed.skippedComplexCount).toBe(1)

    const deps = parseCargoTomlDependencies(cargo)
    expect(deps.find((d) => d.name === 'serde')).toMatchObject({
      exactVersion: '1.0.190',
      isRangeMinimum: true,
      line: 6,
      section: 'dependencies',
    })
    expect(deps.find((d) => d.name === 'regex')).toMatchObject({
      exactVersion: '1.5.4',
      line: 7,
    })
    expect(deps.find((d) => d.name === 'regex')?.isRangeMinimum).toBeUndefined()
    expect(deps.find((d) => d.name === 'tokio')).toMatchObject({
      exactVersion: '1.35.0',
      isRangeMinimum: true,
      line: 8,
    })
    expect(deps.find((d) => d.name === 'wild')).toMatchObject({ isUnpinned: true })
    expect(deps.find((d) => d.name === 'wild')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'forked')).toMatchObject({ nonRegistrySource: 'git' })
    expect(deps.find((d) => d.name === 'forked')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'local-crate')).toMatchObject({ nonRegistrySource: 'file' })
    expect(deps.find((d) => d.name === 'local-crate')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'shared')).toMatchObject({ nonRegistrySource: 'workspace' })
    expect(deps.find((d) => d.name === 'shared')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'partial')?.exactVersion).toBeUndefined()
    expect(deps.find((d) => d.name === 'proptest')).toMatchObject({
      exactVersion: '1.4.0',
      section: 'dev-dependencies',
      line: 19,
    })
  })

  it('parses requirements.txt exact pins, extras, ranges, comments, options, and non-registry URLs', () => {
    const reqs = [
      '# Base requirements',
      '-r base.txt',
      '--index-url https://pypi.org/simple',
      'requests[security]==2.31.0 ; python_version >= "3.8" # pinned with extras',
      'urllib3>=1.26.0,<2.0.0',
      'flask',
      'django==4.*',
      'custom @ git+https://github.com/org/custom.git@main',
      'https://example.com/pkg-1.0.whl',
    ].join('\n')

    const parsed = parseRequirementsTxtManifest(reqs)
    expect(parsed.skippedOptionLines).toBe(2)

    const deps = parseRequirementsTxtDependencies(reqs)
    expect(deps).toHaveLength(6)
    expect(deps[0]).toMatchObject({
      name: 'requests',
      versionSpec: '==2.31.0',
      exactVersion: '2.31.0',
      line: 4,
    })
    expect(deps[1]).toMatchObject({
      name: 'urllib3',
      versionSpec: '>=1.26.0,<2.0.0',
      line: 5,
    })
    expect(deps[1]?.exactVersion).toBeUndefined()
    expect(deps[1]?.isUnpinned).toBeUndefined()

    expect(deps[2]).toMatchObject({ name: 'flask', versionSpec: '', isUnpinned: true, line: 6 })
    expect(deps[3]).toMatchObject({ name: 'django', versionSpec: '==4.*', isUnpinned: true, line: 7 })
    expect(deps[4]).toMatchObject({ name: 'custom', nonRegistrySource: 'git', line: 8 })
    expect(deps[5]).toMatchObject({ nonRegistrySource: 'http', line: 9 })
  })
})

describe('CVSS v3.1 and OSV severity mapping', () => {
  it('computes official FIRST CVSS v3.1 base scores accurately', () => {
    expect(computeCvssV3BaseScore('CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H')).toBe(9.8)
    expect(computeCvssV3BaseScore('CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:N/A:N')).toBe(7.5)
    expect(computeCvssV3BaseScore('CVSS:3.1/AV:N/AC:L/PR:N/UI:R/S:C/C:L/I:L/A:N')).toBe(6.1)
    expect(computeCvssV3BaseScore('CVSS:3.1/AV:N/AC:H/PR:N/UI:R/S:U/C:L/I:N/A:N')).toBe(3.1)
    expect(computeCvssV3BaseScore('not-a-vector')).toBeUndefined()
  })

  it('maps database_specific, CVSS_V3, and defaults honestly to high when omitted', () => {
    expect(mapOsvSeverity({ id: 'GHSA-1', database_specific: { severity: 'CRITICAL' } })).toEqual({
      severity: 'critical',
      severityDefaulted: false,
    })
    expect(mapOsvSeverity({ id: 'GHSA-2', database_specific: { severity: 'MODERATE' } })).toEqual({
      severity: 'medium',
      severityDefaulted: false,
    })
    expect(
      mapOsvSeverity({
        id: 'GHSA-3',
        severity: [{ type: 'CVSS_V3', score: 'CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H' }],
      }),
    ).toEqual({
      severity: 'critical',
      severityDefaulted: false,
    })
    expect(mapOsvSeverity({ id: 'GHSA-4' })).toEqual({
      severity: 'high',
      severityDefaulted: true,
    })
  })
})

describe('OSV dependency lookup and manifest hygiene (injected fetch, no network)', () => {
  it('maps OSV vulnerabilities with fixed-version remediation, range caveat, dedupe, and hygiene rules', async () => {
    const pkgJson = JSON.stringify(
      {
        scripts: { postinstall: 'curl -fsSL https://example.com/install.sh | sh' },
        dependencies: {
          lodash: '^4.17.20',
          cleanpkg: '1.0.0',
          unpinned: '*',
          gitsrc: 'git+https://github.com/org/repo.git',
          localws: 'workspace:*',
        },
        devDependencies: {
          lodash: '^4.17.20',
        },
      },
      null,
      2,
    )

    const seenUrls: string[] = []
    const fakeFetch: typeof fetch = async (input, init) => {
      const url = String(input)
      seenUrls.push(url)
      if (url === OSV_QUERYBATCH_URL) {
        const body = JSON.parse(String(init?.body)) as { queries: Array<{ package: { name: string }; version: string }> }
        // Only lodash (deduped) and cleanpkg should be queried; wildcard/git/workspace must NOT be queried.
        expect(body.queries.map((q) => `${q.package.name}@${q.version}`)).toEqual([
          'lodash@4.17.20',
          'cleanpkg@1.0.0',
        ])
        return jsonResponse({
          results: [
            { vulns: [{ id: 'GHSA-35jh-r3h4-6jhm' }, { id: 'GHSA-35jh-r3h4-6jhm' }] },
            {},
          ],
        })
      }
      if (url === `${OSV_VULN_API_PREFIX}GHSA-35jh-r3h4-6jhm`) {
        return jsonResponse({
          id: 'GHSA-35jh-r3h4-6jhm',
          summary: 'Command Injection in lodash',
          database_specific: { severity: 'HIGH' },
          affected: [
            {
              package: { name: 'lodash', ecosystem: 'npm' },
              ranges: [
                {
                  type: 'SEMVER',
                  events: [{ introduced: '0' }, { fixed: '4.17.21' }, { fixed: '5.0.0' }],
                },
              ],
            },
          ],
        })
      }
      throw new Error(`Unexpected fetch URL: ${url}`)
    }

    const result = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'package.json', text: pkgJson },
      { fetchImpl: fakeFetch },
    )

    expect(result.ran).toBe(true)
    expect(result.dependencyStatus).toMatchObject({
      manifestKind: 'package.json',
      ecosystem: 'npm',
      dependenciesFound: 6,
      queried: 2,
      vulnerablePackages: 1,
      lookup: 'ok',
    })

    // Ordinary ^ range is NOT flagged as a hygiene finding.
    expect(result.findings.filter((f) => f.ruleId === 'dep-unpinned-version')).toHaveLength(1)
    expect(result.findings.filter((f) => f.ruleId === 'dep-non-registry-source')).toHaveLength(1)
    // workspace:* is skipped without creating a finding, and noted in status.
    expect(result.findings.some((f) => f.packageName === 'localws')).toBe(false)
    expect(result.dependencyStatus.notes.some((n) => n.includes('workspace'))).toBe(true)

    // postinstall script flagged as runtime medium finding.
    const installScript = result.findings.find((f) => f.ruleId === 'npm-install-script')
    expect(installScript).toMatchObject({
      severity: 'medium',
      source: 'runtime',
    })
    expect(installScript?.remediation).toContain('--ignore-scripts')

    // OSV finding deduped, smallest fixed > current selected, range caveat included, advisory URL built cleanly.
    const osvFindings = result.findings.filter((f) => f.ruleId === 'osv-vulnerability')
    expect(osvFindings).toHaveLength(1)
    expect(osvFindings[0]).toMatchObject({
      severity: 'high',
      source: 'dependency',
      packageName: 'lodash',
      packageVersion: '4.17.20',
      vulnerabilityId: 'GHSA-35jh-r3h4-6jhm',
      referenceUrl: `${OSV_ADVISORY_URL_PREFIX}GHSA-35jh-r3h4-6jhm`,
    })
    expect(osvFindings[0]?.title).toBe('lodash@4.17.20: Command Injection in lodash')
    expect(osvFindings[0]?.remediation).toContain('Upgrade lodash to 4.17.21 or later')
    expect(osvFindings[0]?.remediation).toContain('lockfile not provided, verify resolved version')
  })

  it('returns clean ok status when OSV reports no vulnerabilities', async () => {
    const fakeFetch: typeof fetch = async () => jsonResponse({ results: [{}] })
    const res = await runWorkspaceSecurityChecks(
      {
        mode: 'code',
        filename: 'package.json',
        text: JSON.stringify({ dependencies: { safe: '1.2.3' } }),
      },
      { fetchImpl: fakeFetch },
    )
    expect(res.dependencyStatus.lookup).toBe('ok')
    expect(res.dependencyStatus.vulnerablePackages).toBe(0)
    expect(res.findings).toEqual([])
  })

  it('keeps static findings and marks lookup failed when OSV fetch throws', async () => {
    const fakeFetch: typeof fetch = async () => {
      throw new TypeError('Failed to fetch')
    }
    const pkgJson = JSON.stringify(
      {
        scripts: { preinstall: 'echo running' },
        dependencies: {
          lodash: '4.17.20',
          anyver: '*',
        },
      },
      null,
      2,
    )
    const res = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'package.json', text: pkgJson },
      { fetchImpl: fakeFetch },
    )
    expect(res.dependencyStatus.lookup).toBe('failed')
    expect(res.dependencyStatus.notes.some((n) => n.toLowerCase().includes('failed'))).toBe(true)
    expect(res.findings.some((f) => f.ruleId === 'dep-unpinned-version')).toBe(true)
    expect(res.findings.some((f) => f.ruleId === 'npm-install-script')).toBe(true)
  })

  it('enforces 200-dependency query cap and 50-advisory detail fetch cap honestly', async () => {
    const manyDeps = Array.from({ length: MAX_OSV_QUERIED_DEPS + 15 }, (_, i) => ({
      name: `pkg-${i}`,
      versionSpec: '1.0.0',
      exactVersion: '1.0.0',
      line: i + 1,
    }))

    let batchCalls = 0
    let detailCalls = 0
    const fakeFetch: typeof fetch = async (input, init) => {
      const url = String(input)
      if (url === OSV_QUERYBATCH_URL) {
        batchCalls += 1
        const body = JSON.parse(String(init?.body)) as { queries: unknown[] }
        return jsonResponse({
          results: body.queries.map((_, idx) => {
            // Attach 1 unique vuln to the first 55 queried packages in batch 1 & 2
            const globalIndex = (batchCalls - 1) * 50 + idx
            if (globalIndex < MAX_OSV_DETAIL_FETCHES + 5) {
              return { vulns: [{ id: `GHSA-test-${globalIndex}` }] }
            }
            return {}
          }),
        })
      }
      if (url.startsWith(OSV_VULN_API_PREFIX)) {
        detailCalls += 1
        const id = decodeURIComponent(url.slice(OSV_VULN_API_PREFIX.length))
        return jsonResponse({
          id,
          summary: `Issue ${id}`,
          database_specific: { severity: 'LOW' },
        })
      }
      throw new Error(`Unexpected URL ${url}`)
    }

    const res = await queryOsvDependencies(manyDeps, 'npm', 'package.json', { fetchImpl: fakeFetch })
    expect(res.lookup).toBe('ok')
    expect(res.queried).toBe(MAX_OSV_QUERIED_DEPS)
    expect(batchCalls).toBe(4) // 200 / 50
    expect(detailCalls).toBe(MAX_OSV_DETAIL_FETCHES)
    expect(res.findings).toHaveLength(MAX_OSV_DETAIL_FETCHES + 5)
    expect(res.notes.some((n) => n.includes('15 additional dependencies were not checked'))).toBe(true)
    expect(res.notes.some((n) => n.includes('5 additional advisories are listed at info severity'))).toBe(true)

    const cappedFindings = res.findings.filter((f) => f.title.includes('details not fetched (cap)'))
    expect(cappedFindings).toHaveLength(5)
    expect(cappedFindings.every((f) => f.severity === 'info')).toBe(true)
    expect(cappedFindings[0]?.referenceUrl).toBe(buildOsvAdvisoryUrl(cappedFindings[0]!.vulnerabilityId!))
  })
})

describe('runtime protection rules', () => {
  it('hardcoded-secret: flags real-looking secrets with redacted evidence and ignores placeholders/env lookups', () => {
    const awsKey = 'AKIA' + '9X7B2M4K8P3Q6R5T'
    const ghToken = 'ghp_' + '1234567890abcdefghijklmnop'
    const customSecret = 'sUp3r_s3cr3t_pr0d_v4lu3_98765'
    const code = [
      `const aws = "${awsKey}"`,
      `const gh = "${ghToken}"`,
      `const api_key = "${customSecret}"`,
      'const safeEnv = process.env.API_KEY',
      'const goEnv = os.Getenv("API_KEY")',
      'const placeholder1 = "changeme_please_now"',
      'const password = "example-password-value"',
      'const secret = "xxxxxxxxxxxxxxxxxxxx"',
      'const templated = "${API_SECRET_VALUE}"',
      `// const api_key = "${customSecret}"`,
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/config.ts', text: code })
    const secretFindings = res.findings.filter((f) => f.ruleId === 'hardcoded-secret')
    expect(secretFindings).toHaveLength(3)
    expect(secretFindings.map((f) => f.line)).toEqual([1, 2, 3])
    expect(secretFindings.every((f) => f.severity === 'critical')).toBe(true)

    // Verify zero secret leakage in evidence, title, or remediation
    for (const f of secretFindings) {
      const serialized = JSON.stringify(f)
      expect(serialized).not.toContain(awsKey)
      expect(serialized).not.toContain(ghToken)
      expect(serialized).not.toContain(customSecret)
      expect(f.evidence).toContain('[REDACTED]')
    }
    expect(redactSecretEvidence(`const secret = "${customSecret}"`)).toContain('[REDACTED]')
  })

  it('command-injection: flags interpolated shell as critical, fixed shell as high, and skips safe calls/regex.exec', () => {
    const code = [
      'execSync(`tar -czf ${userInput}`)',
      'os.system("ls -la")',
      'subprocess.run(f"echo {name}", shell=True)',
      'exec.Command("sh", "-c", userCmd)',
      'const match = /foo/.exec(line)',
      'const m2 = pattern.exec(input)',
      'spawn("git", ["status"], { shell: false })',
      'subprocess.run(["ls", "-la"], shell=False)',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/runner.ts', text: code })
    const cmdFindings = res.findings.filter((f) => f.ruleId === 'command-injection')
    expect(cmdFindings.map((f) => ({ line: f.line, severity: f.severity }))).toEqual([
      { line: 1, severity: 'critical' },
      { line: 2, severity: 'high' },
      { line: 3, severity: 'critical' },
      { line: 4, severity: 'critical' },
    ])
  })

  it('code-injection: flags eval, new Function, vm, pickle, unsafe yaml, and Python dynamic exec while skipping safe forms', () => {
    const jsCode = [
      'const out = eval(userExpr)',
      'const fn = new Function("a", body)',
      'vm.runInNewContext(untrusted)',
      'const ok = JSON.parse(raw)',
    ].join('\n')
    const jsRes = scanRuntimeRisks({ mode: 'code', filename: 'src/eval.ts', text: jsCode })
    expect(jsRes.findings.filter((f) => f.ruleId === 'code-injection').map((f) => f.line)).toEqual([1, 2, 3])

    const pyCode = [
      'obj = pickle.loads(payload)',
      'cfg = yaml.load(stream)',
      'exec(user_code)',
      'safe_cfg = yaml.safe_load(stream)',
      'safe_loader = yaml.load(stream, Loader=yaml.SafeLoader)',
      'lit = eval("1 + 1")',
    ].join('\n')
    const pyRes = scanRuntimeRisks({ mode: 'code', filename: 'app/loader.py', text: pyCode })
    expect(pyRes.findings.filter((f) => f.ruleId === 'code-injection').map((f) => f.line)).toEqual([1, 2, 3])
  })

  it('xss-sink: flags dynamic innerHTML, dangerouslySetInnerHTML, document.write, v-html, and skips static literals', () => {
    const code = [
      'node.innerHTML = userComment',
      '<div dangerouslySetInnerHTML={{ __html: html }} />',
      'document.write(banner)',
      '<section v-html="rendered" />',
      'node.innerHTML = ""',
      "node.innerHTML = '<span>static</span>'",
      'node.textContent = userComment',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/view.tsx', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'xss-sink').map((f) => f.line)).toEqual([1, 2, 3, 4])
  })

  it('sql-injection: flags interpolated/concatenated queries and ignores parameterized queries', () => {
    const code = [
      'db.query(`SELECT * FROM users WHERE email = ${email}`)',
      'cursor.execute("DELETE FROM sessions WHERE id = " + sid)',
      'db.query("SELECT * FROM users WHERE email = $1", [email])',
      'cursor.execute("DELETE FROM sessions WHERE id = %s", (sid,))',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/db.ts', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'sql-injection').map((f) => f.line)).toEqual([1, 2])
  })

  it('tls-verification-disabled: flags disabled TLS checks and ignores enabled verification', () => {
    const code = [
      'const agent = new https.Agent({ rejectUnauthorized: false })',
      'tlsCfg := &tls.Config{InsecureSkipVerify: true}',
      'requests.get(url, verify=False)',
      'process.env.NODE_TLS_REJECT_UNAUTHORIZED = "0"',
      'const okAgent = new https.Agent({ rejectUnauthorized: true })',
      'requests.get(url, verify=True)',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/net.ts', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'tls-verification-disabled').map((f) => f.line)).toEqual([
      1, 2, 3, 4,
    ])
  })

  it('permissive-cors: flags wildcard origins and ignores explicit origin allowlists', () => {
    const code = [
      'res.setHeader("Access-Control-Allow-Origin", "*")',
      'app.use(cors({ origin: "*" }))',
      'res.setHeader("Access-Control-Allow-Origin", "https://veriforge.sieralabs.com")',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/server.ts', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'permissive-cors').map((f) => f.line)).toEqual([1, 2])
  })

  it('weak-randomness: flags Math.random in security contexts and never flags bare Math.random', () => {
    const code = [
      'const sessionToken = Math.random().toString(36).slice(2)',
      'function generatePasswordResetCode() {',
      '  return Math.random().toString(16)',
      '}',
      'const jitterMs = Math.floor(Math.random() * 250)',
      'const colorIndex = Math.random()',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/auth.ts', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'weak-randomness').map((f) => f.line)).toEqual([1, 3])
  })

  it('path-traversal-sink: flags request-derived fs/sendFile sinks and skips path.basename or static paths', () => {
    const code = [
      'fs.readFile(baseDir + req.query.file, cb)',
      'res.sendFile(path.join(uploadsDir, req.params.name))',
      'fs.readFile(path.join(uploadsDir, path.basename(req.params.name)), cb)',
      'fs.readFile("config.json", cb)',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/files.ts', text: code })
    expect(res.findings.filter((f) => f.ruleId === 'path-traversal-sink').map((f) => f.line)).toEqual([1, 2])
  })

  it('skips pure comment lines across JS, Python, and block comments', () => {
    const code = [
      '// eval(userInput)',
      '# os.system(cmd)',
      '/* el.innerHTML = raw */',
      ' * rejectUnauthorized: false',
    ].join('\n')
    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/comments.ts', text: code })
    expect(res.findings).toEqual([])
  })

  it('diff mode scans ONLY added lines, skips deleted/context lines, and tracks exact file:line for jumping', () => {
    const diff = [
      'diff --git a/src/old.ts b/src/old.ts',
      '--- a/src/old.ts',
      '+++ b/src/old.ts',
      '@@ -10,4 +10,4 @@',
      ' const keep = eval(contextExpr)',
      '-const removed = eval(deletedExpr)',
      '+const added = eval(addedExpr)',
      ' const after = 1',
      'diff --git a/src/net.py b/src/net.py',
      '--- a/src/net.py',
      '+++ b/src/net.py',
      '@@ -1,2 +1,3 @@',
      ' import requests',
      '+requests.get(url, verify=False)',
      ' return True',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'diff', text: diff })
    expect(res.linesScanned).toBe(2)
    expect(res.findings).toHaveLength(2)
    expect(res.findings[0]).toMatchObject({
      ruleId: 'code-injection',
      file: 'src/old.ts',
      line: 11,
    })
    expect(res.findings[1]).toMatchObject({
      ruleId: 'tls-verification-disabled',
      file: 'src/net.py',
      line: 2,
    })

    // Verify diff findings jump cleanly via workspace.ts findDiffLineRange
    const jump1 = findDiffLineRange(diff, res.findings[0]!.file, res.findings[0]!.line)
    expect(jump1).toBeDefined()
    expect(diff.slice(jump1!.start, jump1!.end)).toBe('+const added = eval(addedExpr)')

    const jump2 = findDiffLineRange(diff, res.findings[1]!.file, res.findings[1]!.line)
    expect(jump2).toBeDefined()
    expect(diff.slice(jump2!.start, jump2!.end)).toBe('+requests.get(url, verify=False)')
  })

  it('caps runtime findings at MAX_RUNTIME_FINDINGS with an honest truncation note', () => {
    const lines = Array.from({ length: MAX_RUNTIME_FINDINGS + 25 }, (_, i) => `const v${i} = eval(input_${i})`)
    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/many.ts', text: lines.join('\n') })
    expect(res.findings).toHaveLength(MAX_RUNTIME_FINDINGS)
    expect(res.truncated).toBe(true)
    expect(res.notes[0]).toContain(`capped at ${MAX_RUNTIME_FINDINGS}`)
  })
})

describe('workspace integration helpers with security findings', () => {
  const depFinding: SecurityFinding = {
    severity: 'critical',
    file: 'package.json',
    line: 4,
    title: 'lodash@4.17.20: Prototype Pollution',
    evidence: 'lodash: 4.17.20',
    source: 'dependency',
    ruleId: 'osv-vulnerability',
    packageName: 'lodash',
    packageVersion: '4.17.20',
    vulnerabilityId: 'GHSA-jf85-cpcp-j695',
    referenceUrl: buildOsvAdvisoryUrl('GHSA-jf85-cpcp-j695'),
    remediation: 'Upgrade lodash to 4.17.21 or later.',
  }

  const runtimeFinding: SecurityFinding = {
    severity: 'medium',
    file: 'src/server.ts',
    line: 12,
    title: 'Permissive wildcard CORS origin (*)',
    evidence: 'res.setHeader("Access-Control-Allow-Origin", "*")',
    source: 'runtime',
    ruleId: 'permissive-cors',
    remediation: 'Allowlist trusted origins.',
  }

  const reviewFinding: WorkspaceFinding = {
    severity: 'high',
    file: 'src/server.ts',
    line: 20,
    title: 'Missing authorization check',
    evidence: 'app.delete("/items/:id", deleteItem)',
    citation_verified: true,
  }

  it('counts, sorts, and filters combined review-core and security findings identically', () => {
    const combined: readonly WorkspaceFinding[] = [runtimeFinding, reviewFinding, depFinding]
    expect(isSecurityFinding(depFinding)).toBe(true)
    expect(isSecurityFinding(reviewFinding)).toBe(false)

    expect(countFindingsBySeverity(combined)).toEqual({
      critical: 1,
      high: 1,
      medium: 1,
      low: 0,
      info: 0,
    })
    expect(sortFindingsBySeverity(combined).map((f) => f.severity)).toEqual(['critical', 'high', 'medium'])
    expect(filterFindingsBySeverity(combined, 'critical')).toEqual([depFinding])
  })

  it('includes source, remediation, and advisory details in buildFixPrompt for security findings', () => {
    const prompt = buildFixPrompt(depFinding)
    expect(prompt).toContain('- Source: Dependency check (osv-vulnerability)')
    expect(prompt).toContain('- Package: lodash@4.17.20')
    expect(prompt).toContain(`- Advisory: GHSA-jf85-cpcp-j695 (${OSV_ADVISORY_URL_PREFIX}GHSA-jf85-cpcp-j695)`)
    expect(prompt).toContain('- Remediation: Upgrade lodash to 4.17.21 or later.')
  })

  it('includes merged findings and security status in buildMarkdownReport for both combined and security-only runs', () => {
    const reviewResult: WorkspaceReviewResult = {
      job_id: 'open-sec-test-1',
      status: 'completed',
      findings: [reviewFinding],
      model_status: 'reviewed',
      model: 'muse-ember-1.1',
      repository: 'inline/diff',
      commit_sha: '0000000',
      mode: 'review',
      files_reviewed: 1,
      truncated: false,
      rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T07:00:00Z' },
    }
    const securityResult = {
      findings: [depFinding, runtimeFinding],
      dependencyStatus: {
        manifestKind: 'package.json' as const,
        ecosystem: 'npm' as const,
        dependenciesFound: 1,
        queried: 1,
        vulnerablePackages: 1,
        lookup: 'ok' as const,
        notes: [],
      },
      runtimeStatus: { linesScanned: 25, findingsCount: 1, truncated: false, notes: [] },
      ran: true,
    }

    const merged = buildMarkdownReport(reviewResult, 'package.json', securityResult)
    expect(merged).toContain('- Total findings: 3')
    expect(merged).toContain('critical 1, high 1, medium 1, low 0, info 0')
    expect(merged).toContain('## Security checks status')
    expect(merged).toContain('- Source: Dependency check (osv-vulnerability)')
    expect(merged).toContain('- Source: Review core')
    expect(merged).toContain('- Source: Runtime check (permissive-cors)')
    expect(merged).toContain(`- Advisory: GHSA-jf85-cpcp-j695 (${OSV_ADVISORY_URL_PREFIX}GHSA-jf85-cpcp-j695)`)
    expect(merged).toContain('- Remediation: Upgrade lodash to 4.17.21 or later.')

    const securityOnly = buildMarkdownReport(undefined, 'src/server.ts', {
      findings: [],
      dependencyStatus: {
        dependenciesFound: 0,
        queried: 0,
        vulnerablePackages: 0,
        lookup: 'failed',
        notes: ['OSV.dev lookup failed (network error or unreachable); deterministic static findings are still shown.'],
      },
      runtimeStatus: { linesScanned: 10, findingsCount: 0, truncated: false, notes: [] },
      ran: true,
    })
    expect(securityOnly).toContain('- Mode: Security checks only')
    expect(securityOnly).toContain('OSV.dev dependency lookup failed')

    const partialReview = buildMarkdownReport(
      undefined,
      'src/server.ts',
      securityResult,
      'Stopped waiting (job open-1); only completed security findings are included.',
    )
    expect(partialReview).toContain('- Review core: Stopped waiting (job open-1)')
    expect(partialReview).not.toContain('- Mode: Security checks only')
  })
})

describe('review-hardening regressions', () => {
  it('avoids polynomial backtracking on long hyphenated lines without secret keywords', () => {
    const longLine = `const data = "${'a-'.repeat(20_000)}"`
    const started = performance.now()
    const res = scanRuntimeRisks({ mode: 'code', filename: 'bundle.min.js', text: longLine })
    const elapsedMs = performance.now() - started
    expect(res.findings).toEqual([])
    expect(elapsedMs).toBeLessThan(200)
  })

  it('redacts multiple secrets on one line, inline PEM key bodies, and secrets on non-secret rule lines', () => {
    const firstSecret = 'first_Pr0d_S3cr3t_998877'
    const secondSecret = 'second_Pr0d_S3cr3t_665544'
    const pemBody = 'MIIEpAIBAAKCAQEA7testKeyBodyMaterial99887766'
    const code = [
      `const cfg = { api_key: "${firstSecret}", client_secret: "${secondSecret}" }`,
      `const key = "-----BEGIN RSA PRIVATE KEY-----\\n${pemBody}"`,
      `requests.get(url, headers={"api_key": "${firstSecret}"}, verify=False)`,
      `const pair = { api_key: "changeme_placeholder", client_secret: "${secondSecret}" }`,
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'app/client.py', text: code })
    // All 4 lines trigger hardcoded-secret (including line 4 after placeholder) + line 3 triggers tls-verification-disabled
    expect(res.findings.filter((f) => f.ruleId === 'hardcoded-secret').map((f) => f.line)).toEqual([1, 2, 3, 4])
    expect(res.findings.filter((f) => f.ruleId === 'tls-verification-disabled').map((f) => f.line)).toEqual([3])

    const serialized = JSON.stringify(res.findings)
    expect(serialized).not.toContain(firstSecret)
    expect(serialized).not.toContain(secondSecret)
    expect(serialized).not.toContain(pemBody)
  })

  it('does not parse [[bin]] / [[test]] entries as Cargo.toml dependencies', () => {
    const cargo = [
      '[dependencies]',
      'serde = "1.0.190"',
      '',
      '[[bin]]',
      'name = "my-app"',
      'path = "src/main.rs"',
    ].join('\n')
    const deps = parseCargoTomlDependencies(cargo)
    expect(deps).toHaveLength(1)
    expect(deps[0]?.name).toBe('serde')
  })

  it('never recommends downgrading to an older fixed version and normalizes PyPI PEP 503 names', async () => {
    const fakeFetch: typeof fetch = async (input) => {
      const url = String(input)
      if (url === OSV_QUERYBATCH_URL) {
        return jsonResponse({
          results: [{ vulns: [{ id: 'GHSA-older-branch' }] }, { vulns: [{ id: 'GHSA-pypi-norm' }] }],
        })
      }
      if (url === `${OSV_VULN_API_PREFIX}GHSA-older-branch`) {
        return jsonResponse({
          id: 'GHSA-older-branch',
          summary: 'Old branch fix only',
          database_specific: { severity: 'HIGH' },
          affected: [
            {
              package: { name: 'pkg-a', ecosystem: 'PyPI' },
              ranges: [{ type: 'ECOSYSTEM', events: [{ introduced: '1.0.0' }, { fixed: '1.5.0' }] }],
            },
          ],
        })
      }
      if (url === `${OSV_VULN_API_PREFIX}GHSA-pypi-norm`) {
        return jsonResponse({
          id: 'GHSA-pypi-norm',
          summary: 'Normalized name match',
          database_specific: { severity: 'MODERATE' },
          affected: [
            {
              package: { name: 'scikit-learn', ecosystem: 'PyPI' },
              ranges: [{ type: 'ECOSYSTEM', events: [{ introduced: '0' }, { fixed: '1.4.2' }] }],
            },
          ],
        })
      }
      throw new Error(`Unexpected URL ${url}`)
    }

    const res = await runWorkspaceSecurityChecks(
      {
        mode: 'code',
        filename: 'requirements.txt',
        text: [
          'pkg-a==2.1.0 --hash=sha256:abcdef123456 \\',
          'scikit_learn==1.3.0',
        ].join('\n'),
      },
      { fetchImpl: fakeFetch },
    )
    expect(res.dependencyStatus.queried).toBe(2)
    const olderBranch = res.findings.find((f) => f.vulnerabilityId === 'GHSA-older-branch')
    expect(olderBranch?.remediation).not.toContain('1.5.0')
    expect(olderBranch?.remediation).toContain('version not affected per the OSV advisory')

    const pypiNorm = res.findings.find((f) => f.vulnerabilityId === 'GHSA-pypi-norm')
    expect(pypiNorm?.remediation).toContain('Upgrade scikit_learn to 1.4.2 or later')
  })

  it('ignores innerHTML comparisons, exec function declarations, relative package.json paths, and inline go.mod block close', () => {
    const code = [
      'if (el.innerHTML === "") return',
      'if (el.outerHTML == "ok") return',
      'export function exec(cmd: string) {',
      '  return cmd',
      '}',
      'class Runner {',
      '  async exec(input: string): Promise<void> {',
      '  }',
      '}',
    ].join('\n')
    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/safe.ts', text: code })
    expect(res.findings).toEqual([])

    const pkgDeps = parsePackageJsonDependencies(
      '{"name":"x","dependencies":{\n"rel":"./local-pkg"\n}}',
    )
    expect(pkgDeps).toHaveLength(1)
    expect(pkgDeps[0]).toMatchObject({ name: 'rel', nonRegistrySource: 'file', line: 2 })

    const goDeps = parseGoModDependencies('require (\n  github.com/a/b v1.0.0)\n')
    expect(goDeps).toEqual([
      { name: 'github.com/a/b', versionSpec: 'v1.0.0', exactVersion: '1.0.0', line: 2, section: 'require' },
    ])
  })
})
