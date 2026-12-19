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
  parseComposerJsonManifest,
  parseCsprojManifest,
  parseGemfileLockManifest,
  parseGradleManifest,
  parsePackagesLockManifest,
  parsePipfileLockManifest,
  parsePnpmLockManifest,
  parsePoetryLockManifest,
  parsePomXmlManifest,
  parseYarnLockManifest,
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

  it('skips pure comment lines across JS, Python, and block comments while scanning # lines in non-hash languages', () => {
    const tsCode = [
      '// eval(userInput)',
      '/* el.innerHTML = raw */',
      ' * rejectUnauthorized: false',
    ].join('\n')
    expect(scanRuntimeRisks({ mode: 'code', filename: 'src/comments.ts', text: tsCode }).findings).toEqual([])

    const pyCode = '# os.system(cmd)'
    expect(scanRuntimeRisks({ mode: 'code', filename: 'src/comments.py', text: pyCode }).findings).toEqual([])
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

describe('self-review fix round 1 regressions', () => {
  it('1. strips leading UTF-8 BOM across manifest parsers and diff mode', async () => {
    const pkgBom = `\uFEFF${JSON.stringify({ dependencies: { lodash: '4.17.20' } }, null, 2)}`
    const parsedPkg = parsePackageJsonManifest(pkgBom)
    expect(parsedPkg.parseError).toBeUndefined()
    expect(parsedPkg.dependencies).toHaveLength(1)
    expect(parsedPkg.dependencies[0]).toMatchObject({ name: 'lodash', exactVersion: '4.17.20', line: 3 })

    const goBom = '\uFEFFmodule example.com/app\nrequire github.com/pkg/errors v0.9.1\n'
    expect(parseGoModDependencies(goBom)).toHaveLength(1)

    const cargoBom = '\uFEFF[dependencies]\nserde = "1.0.190"\n'
    expect(parseCargoTomlDependencies(cargoBom)).toHaveLength(1)

    const reqBom = '\uFEFFrequests==2.31.0\n'
    expect(parseRequirementsTxtDependencies(reqBom)).toHaveLength(1)

    const diffBom = [
      '\uFEFFdiff --git a/src/a.ts b/src/a.ts',
      '--- a/src/a.ts',
      '+++ b/src/a.ts',
      '@@ -1,1 +1,2 @@',
      ' const ok = 1',
      '+const bad = eval(userInput)',
    ].join('\n')
    const diffRes = scanRuntimeRisks({ mode: 'diff', text: diffBom })
    expect(diffRes.findings).toHaveLength(1)
    expect(diffRes.findings[0]).toMatchObject({ file: 'src/a.ts', line: 2, ruleId: 'code-injection' })
  })

  it('2. marks shorter or malformed OSV batch responses as failed instead of silently clean', async () => {
    const deps = [
      { name: 'pkg-a', versionSpec: '1.0.0', exactVersion: '1.0.0', line: 1 },
      { name: 'pkg-b', versionSpec: '1.0.0', exactVersion: '1.0.0', line: 2 },
    ]

    const shortRes = await queryOsvDependencies(deps, 'npm', 'package.json', {
      fetchImpl: async () => jsonResponse({ results: [{}] }),
    })
    expect(shortRes.lookup).toBe('failed')
    expect(shortRes.queried).toBe(1)
    expect(shortRes.notes.some((n) => n.includes('fewer batch results'))).toBe(true)

    const malformedRes = await queryOsvDependencies(deps, 'npm', 'package.json', {
      fetchImpl: async () => jsonResponse({ results: [null, { vulns: 'not-an-array' }] }),
    })
    expect(malformedRes.lookup).toBe('failed')
    expect(malformedRes.queried).toBe(0)
    expect(malformedRes.notes.some((n) => n.includes('malformed batch result'))).toBe(true)
  })

  it('3. preserves earlier batch findings and accurate queried count on partial OSV batch/detail failure', async () => {
    const deps = Array.from({ length: 60 }, (_, i) => ({
      name: `pkg-${i}`,
      versionSpec: '1.0.0',
      exactVersion: '1.0.0',
      line: i + 1,
    }))

    let batchCall = 0
    const res = await queryOsvDependencies(deps, 'npm', 'package.json', {
      fetchImpl: async (input) => {
        const url = String(input)
        if (url === OSV_QUERYBATCH_URL) {
          batchCall += 1
          if (batchCall === 1) {
            return jsonResponse({
              results: Array.from({ length: 50 }, (_, idx) =>
                idx === 0 ? { vulns: [{ id: 'GHSA-chunk1-vuln' }] } : {},
              ),
            })
          }
          return new Response('Upstream Error', { status: 500 })
        }
        if (url === `${OSV_VULN_API_PREFIX}GHSA-chunk1-vuln`) {
          return jsonResponse({
            id: 'GHSA-chunk1-vuln',
            summary: 'Chunk 1 vuln preserved',
            database_specific: { severity: 'HIGH' },
          })
        }
        throw new Error(`Unexpected URL ${url}`)
      },
    })

    expect(res.lookup).toBe('failed')
    expect(res.queried).toBe(50)
    expect(res.vulnerablePackages).toBe(1)
    expect(res.findings).toHaveLength(1)
    expect(res.findings[0]?.vulnerabilityId).toBe('GHSA-chunk1-vuln')
    expect(res.notes.some((n) => n.includes('HTTP 500'))).toBe(true)
    expect(res.notes.some((n) => n.includes('50 of 60 dependencies were answered'))).toBe(true)
  })

  it('4. never suggests GIT commit SHAs or non-comparable fixed versions as upgrades', async () => {
    const res = await queryOsvDependencies(
      [{ name: 'pkg-git', versionSpec: '2.0.0', exactVersion: '2.0.0', line: 1 }],
      'npm',
      'package.json',
      {
        fetchImpl: async (input) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            return jsonResponse({ results: [{ vulns: [{ id: 'GHSA-git-fix' }] }] })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-git-fix`) {
            return jsonResponse({
              id: 'GHSA-git-fix',
              summary: 'Git fixed commit only',
              database_specific: { severity: 'HIGH' },
              affected: [
                {
                  package: { name: 'pkg-git', ecosystem: 'npm' },
                  ranges: [
                    {
                      type: 'GIT',
                      events: [{ introduced: '0' }, { fixed: 'deadbeef1234567890abcdef1234567890abcdef' }],
                    },
                    {
                      type: 'ECOSYSTEM',
                      events: [{ introduced: '0' }, { fixed: 'not-a-semver' }],
                    },
                  ],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL ${url}`)
        },
      },
    )

    expect(res.findings).toHaveLength(1)
    expect(res.findings[0]?.remediation).not.toContain('deadbeef')
    expect(res.findings[0]?.remediation).not.toContain('not-a-semver')
    expect(res.findings[0]?.remediation).toContain('version not affected per the OSV advisory')
  })

  it('5. selects matching affected entry by package and ecosystem before reading database_specific severity', async () => {
    const detail = {
      id: 'GHSA-multi-pkg',
      summary: 'Multi-package advisory',
      affected: [
        {
          package: { name: 'other-pkg', ecosystem: 'npm' },
          database_specific: { severity: 'LOW' },
        },
        {
          package: { name: 'target-pkg', ecosystem: 'npm' },
          database_specific: { severity: 'CRITICAL' },
        },
      ],
    }

    expect(mapOsvSeverity(detail, { packageName: 'target-pkg', ecosystem: 'npm' })).toEqual({
      severity: 'critical',
      severityDefaulted: false,
    })

    // Non-matching package should not inherit other-pkg's LOW severity.
    expect(mapOsvSeverity(detail, { packageName: 'unrelated-pkg', ecosystem: 'PyPI' })).toEqual({
      severity: 'high',
      severityDefaulted: true,
    })

    const res = await queryOsvDependencies(
      [{ name: 'target-pkg', versionSpec: '1.0.0', exactVersion: '1.0.0', line: 1 }],
      'npm',
      'package.json',
      {
        fetchImpl: async (input) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            return jsonResponse({ results: [{ vulns: [{ id: 'GHSA-multi-pkg' }] }] })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-multi-pkg`) {
            return jsonResponse(detail)
          }
          throw new Error(`Unexpected URL ${url}`)
        },
      },
    )
    expect(res.findings[0]?.severity).toBe('critical')
  })

  it('6. flags literal secrets alongside env lookups and env fallback literals with redaction', () => {
    const secretA = 'sUp3r_s3cr3t_l1t3r4l_98765'
    const secretB = 'f4llb4ck_Pr0d_S3cr3t_54321'
    const code = [
      `const cfg = { env: process.env.NODE_ENV, api_key: "${secretA}" }`,
      `const api_key = process.env.API_KEY || "${secretB}"`,
      `py_secret = os.environ.get("API_SECRET", "${secretB}")`,
      'const safe1 = process.env.API_KEY',
      'const safe2 = process.env.API_KEY || "changeme_placeholder"',
      'const safe3 = os.Getenv("MY_LONG_API_KEY_NAME")',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/env.ts', text: code })
    const secretFindings = res.findings.filter((f) => f.ruleId === 'hardcoded-secret')
    expect(secretFindings.map((f) => f.line)).toEqual([1, 2, 3])
    const serialized = JSON.stringify(secretFindings)
    expect(serialized).not.toContain(secretA)
    expect(serialized).not.toContain(secretB)
  })

  it('7. placeholder first known-token does not hide a later real token on the same line', () => {
    const fakeToken = 'sk-example_placeholder_key_123456'
    const realToken = 'sk-' + 'live_99887766554433221100aabbcc'
    const line = `const keys = ["${fakeToken}", "${realToken}"]`

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/tokens.ts', text: line })
    const findings = res.findings.filter((f) => f.ruleId === 'hardcoded-secret')
    expect(findings).toHaveLength(1)
    expect(JSON.stringify(findings)).not.toContain(realToken)
    expect(findings[0]?.evidence).toContain('[REDACTED]')
  })

  it('8. redacts URL userinfo and credential query params in dependency evidence, titles, and reports', async () => {
    const pkgRes = await runWorkspaceSecurityChecks({
      mode: 'code',
      filename: 'package.json',
      text: JSON.stringify({
        dependencies: {
          tarball: 'https://deployuser:s3cr3tPass!@artifacts.example.com/pkg.tgz?token=tok_secret_999',
        },
      }),
    })
    const pkgFinding = pkgRes.findings.find((f) => f.ruleId === 'dep-non-registry-source')
    expect(pkgFinding).toBeDefined()
    const pkgSerialized = JSON.stringify(pkgFinding)
    expect(pkgSerialized).not.toContain('deployuser')
    expect(pkgSerialized).not.toContain('s3cr3tPass!')
    expect(pkgSerialized).not.toContain('tok_secret_999')
    expect(pkgFinding?.evidence).toContain('https://[REDACTED]@artifacts.example.com/pkg.tgz?token=[REDACTED]')
    expect(buildFixPrompt(pkgFinding!)).not.toContain('s3cr3tPass!')

    const fakeGhToken = 'ghp_' + '1234567890abcdefghijklmnop'
    const reqRes = await runWorkspaceSecurityChecks({
      mode: 'code',
      filename: 'requirements.txt',
      text: `git+https://oauth2:${fakeGhToken}@github.com/org/private.git@main\n`,
    })
    const reqFinding = reqRes.findings.find((f) => f.ruleId === 'dep-non-registry-source')
    expect(reqFinding).toBeDefined()
    const reqSerialized = JSON.stringify(reqFinding)
    expect(reqSerialized).not.toContain('oauth2')
    expect(reqSerialized).not.toContain(fakeGhToken)
  })

  it('9. parses Cargo.toml build-dependencies and target.*.dependencies sections', () => {
    const cargo = [
      '[build-dependencies]',
      'cc = "1.0.90"',
      '',
      "[target.'cfg(unix)'.dependencies]",
      'libc = "=0.2.150"',
      '',
      '[target.x86_64-unknown-linux-gnu.build-dependencies]',
      'pkg-config = "0.3.30"',
      '',
      "[target.'cfg(windows)'.dependencies.winapi]",
      'version = "0.3.9"',
    ].join('\n')

    const parsed = parseCargoTomlManifest(cargo)
    expect(parsed.skippedComplexCount).toBe(1)
    expect(parsed.dependencies.map((d) => ({ name: d.name, exactVersion: d.exactVersion, section: d.section }))).toEqual([
      { name: 'cc', exactVersion: '1.0.90', section: 'build-dependencies' },
      { name: 'libc', exactVersion: '0.2.150', section: "target.'cfg(unix)'.dependencies" },
      { name: 'pkg-config', exactVersion: '0.3.30', section: 'target.x86_64-unknown-linux-gnu.build-dependencies' },
    ])
  })

  it('10. detects Windows backslash manifest paths in detectManifestKind', () => {
    expect(detectManifestKind('src\\package.json')).toEqual({ manifestKind: 'package.json', ecosystem: 'npm' })
    expect(detectManifestKind('C:\\repo\\crates\\Cargo.toml')).toEqual({
      manifestKind: 'Cargo.toml',
      ecosystem: 'crates.io',
    })
    expect(detectManifestKind('apps\\api\\requirements.txt')).toEqual({
      manifestKind: 'requirements.txt',
      ecosystem: 'PyPI',
    })
    expect(detectManifestKind('services\\api\\go.mod')).toEqual({ manifestKind: 'go.mod', ecosystem: 'Go' })
  })

  it('11. detects uppercase and raw Python f-strings as dynamic interpolation', () => {
    const py = [
      'cursor.execute(F"SELECT * FROM users WHERE id = {uid}")',
      'cursor.execute(rf"SELECT * FROM users WHERE id = {uid}\\b")',
      'cursor.execute(fr"SELECT * FROM users WHERE id = {uid}")',
      'subprocess.run(rf"echo {name}", shell=True)',
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'app/query.py', text: py })
    expect(res.findings.filter((f) => f.ruleId === 'sql-injection').map((f) => f.line)).toEqual([1, 2, 3])
    expect(res.findings.filter((f) => f.ruleId === 'command-injection')).toMatchObject([
      { line: 4, severity: 'critical' },
    ])
  })

  it('12. scans #-prefixed code lines in JS/TS/C/Go/Rust while keeping # comments in Python/Ruby/shell/YAML/TOML', () => {
    const secretVal = 'Pr0d_S3cr3t_V4lu3_998877'
    const tsClass = [
      '#!/usr/bin/env node',
      'class Client {',
      `  #api_key = "${secretVal}"`,
      '}',
    ].join('\n')
    const tsRes = scanRuntimeRisks({ mode: 'code', filename: 'src/client.ts', text: tsClass })
    expect(tsRes.findings.filter((f) => f.ruleId === 'hardcoded-secret').map((f) => f.line)).toEqual([3])

    const cToken = 'ghp_' + '1234567890abcdefghijklmnop'
    const cCode = `#define API_KEY "${cToken}"`
    const cRes = scanRuntimeRisks({ mode: 'code', filename: 'src/config.c', text: cCode })
    expect(cRes.findings.filter((f) => f.ruleId === 'hardcoded-secret').map((f) => f.line)).toEqual([1])
    expect(JSON.stringify(cRes.findings)).not.toContain(cToken)

    for (const file of ['script.py', 'tasks.rb', 'deploy.sh', 'config.yml', 'Cargo.toml']) {
      const commentOnly = `# api_key = "${secretVal}"`
      expect(scanRuntimeRisks({ mode: 'code', filename: file, text: commentOnly }).findings).toEqual([])
    }
  })

  it('13. collapses newlines in remediation, source, advisory, and title fields in Markdown reports and fix prompts', () => {
    const injected: SecurityFinding = {
      severity: 'high',
      file: 'package.json',
      line: 2,
      title: 'Vuln title\n## Forged Heading',
      evidence: 'pkg: 1.0.0',
      source: 'dependency',
      ruleId: 'osv-vulnerability\n- Forged: rule',
      packageName: 'pkg\n## ForgedPkg',
      packageVersion: '1.0.0\n- ForgedVer',
      vulnerabilityId: 'GHSA-1234\n## ForgedAdv',
      remediation: 'Upgrade pkg.\n## Fake Section\n- Injected bullet',
    }
    const secResult = {
      findings: [injected],
      dependencyStatus: {
        manifestKind: 'package.json' as const,
        ecosystem: 'npm' as const,
        dependenciesFound: 1,
        queried: 1,
        vulnerablePackages: 1,
        lookup: 'ok' as const,
        notes: ['Note line 1\n## Forged Note'],
      },
      runtimeStatus: { linesScanned: 1, findingsCount: 0, truncated: false, notes: [] },
      ran: true,
    }

    const report = buildMarkdownReport(undefined, 'package.json\n## Forged Source', secResult)
    expect(report).not.toContain('\n## Forged')
    expect(report).not.toContain('\n## Fake Section')
    expect(report).not.toContain('\n- Injected bullet')
    expect(report).not.toContain('\n- Forged:')
    expect(report).toContain('- Remediation: Upgrade pkg. ## Fake Section - Injected bullet')

    const prompt = buildFixPrompt(injected)
    expect(prompt).not.toContain('\n## Forged')
    expect(prompt).not.toContain('\n## Fake Section')
    expect(prompt).not.toContain('\n- Injected bullet')
    expect(prompt).toContain('- Remediation: Upgrade pkg. ## Fake Section - Injected bullet')
  })

  it('14. flags npm wildcard and >=0 specs like 1.x.x as unpinned while keeping normal ranges distinct', () => {
    const pkg = JSON.stringify({
      dependencies: {
        a: '1.x',
        b: '1.x.x',
        c: '1.2.x',
        d: 'x.x.x',
        e: '1.*.*',
        f: '^1.x.x',
        g: '~1.2.x',
        h: '>=0',
        i: '>=0.0.0',
        pinned: '1.2.3',
        caret: '^1.2.3',
        bounded: '>=1.2.3',
      },
    })
    const deps = parsePackageJsonDependencies(pkg)
    const unpinnedNames = deps.filter((d) => d.isUnpinned).map((d) => d.name)
    expect(unpinnedNames).toEqual(['a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i'])
    expect(deps.find((d) => d.name === 'pinned')?.isUnpinned).toBeUndefined()
    expect(deps.find((d) => d.name === 'caret')?.isUnpinned).toBeUndefined()
    expect(deps.find((d) => d.name === 'bounded')?.isUnpinned).toBeUndefined()
  })

  it('15. normalizes crates.io package names (- vs _ and case) in OSV dedupe and fixed-version matching', async () => {
    const res = await runWorkspaceSecurityChecks(
      {
        mode: 'code',
        filename: 'Cargo.toml',
        text: ['[dependencies]', 'serde_json = "=1.0.100"', '', '[dev-dependencies]', 'Serde-JSON = "=1.0.100"'].join(
          '\n',
        ),
      },
      {
        fetchImpl: async (input, init) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            const body = JSON.parse(String(init?.body)) as { queries: unknown[] }
            // Both crate entries refer to the same crate+version, so only 1 OSV query should be made.
            expect(body.queries).toHaveLength(1)
            return jsonResponse({ results: [{ vulns: [{ id: 'RUSTSEC-2024-0001' }] }] })
          }
          if (url === `${OSV_VULN_API_PREFIX}RUSTSEC-2024-0001`) {
            return jsonResponse({
              id: 'RUSTSEC-2024-0001',
              summary: 'Crate norm match',
              affected: [
                {
                  package: { name: 'serde-json', ecosystem: 'crates.io' },
                  database_specific: { severity: 'HIGH' },
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '1.0.105' }] }],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL ${url}`)
        },
      },
    )

    expect(res.dependencyStatus.queried).toBe(1)
    expect(res.dependencyStatus.vulnerablePackages).toBe(1)
    const osv = res.findings.find((f) => f.vulnerabilityId === 'RUSTSEC-2024-0001')
    expect(osv?.severity).toBe('high')
    expect(osv?.remediation).toContain('Upgrade serde_json to 1.0.105 or later')
  })

  it('16. truncates evidence on Unicode code-point boundaries without splitting surrogate pairs', () => {
    // 158 ASCII chars + a 2-unit astral emoji (😀) + extra text => cut at 159 would split 😀 if using UTF-16 slice.
    const line = `eval("${'a'.repeat(152)}😀_tail_after_emoji")`
    const redacted = redactSecretEvidence(line)
    expect(redacted.endsWith('…')).toBe(true)
    // Verify zero lone high or low surrogates exist in the truncated evidence string.
    for (let i = 0; i < redacted.length; i += 1) {
      const code = redacted.charCodeAt(i)
      if (code >= 0xd800 && code <= 0xdbff) {
        const next = redacted.charCodeAt(i + 1)
        expect(next).toBeGreaterThanOrEqual(0xdc00)
        expect(next).toBeLessThanOrEqual(0xdfff)
        i += 1
      } else {
        expect(code < 0xdc00 || code > 0xdfff).toBe(true)
      }
    }
  })
})

describe('comprehensive secret redaction evidence', () => {
  it('masks plain secret-shaped literals and preserves traps', () => {
    const highEntropy = 'aB3dF6hJ9kL2mN5pQ8rS1tV4wX7yZ0'
    expect(redactSecretEvidence(`cfg = "${highEntropy}"`)).not.toContain(highEntropy)
    expect(redactSecretEvidence('const x = "s3cr3tvalue";')).toContain('[REDACTED]')
    expect(redactSecretEvidence('login("FakePass123")')).not.toContain('FakePass123')
    expect(redactSecretEvidence('password = os.environ["DB_PASSWORD"]')).toContain(
      'os.environ["DB_PASSWORD"]',
    )
    expect(redactSecretEvidence('api_key = "your-api-key-here"')).toContain('your-api-key-here')
    expect(redactSecretEvidence('label = "Dashboard2026"')).toContain('Dashboard2026')
    expect(redactSecretEvidence('region = "us-east-1"')).toContain('us-east-1')
    expect(redactSecretEvidence('cfg = process.env.API_TOKEN || "correct horse battery"')).not.toContain(
      'correct horse battery',
    )
    expect(redactSecretEvidence(`x = ${highEntropy}`)).not.toContain(highEntropy)
    expect(redactSecretEvidence('const path = "task-processing-background-worker"')).toContain(
      'task-processing-background-worker',
    )
    expect(redactSecretEvidence('cfg = os.environ.get("DATABASE_PASSWORD_2026")')).toContain(
      'DATABASE_PASSWORD_2026',
    )
    expect(redactSecretEvidence('password = "test-RealSecret123"')).not.toContain('RealSecret123')
  })
})

describe('Devin review round 2 regressions', () => {
  it('1. scans 66KB inline base64 + document.write bundled JS without URL regex freeze and produces bounded evidence', () => {
    const base64Body = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJ'.repeat(1500)
    const longBundledLine = `document.write('<img src="data:image/png;base64,' + imgPayload + '">'); const bundled = "data:image/png;base64,${base64Body}";`
    expect(longBundledLine.length).toBeGreaterThan(65_000)

    const started = performance.now()
    const res = scanRuntimeRisks({ mode: 'code', filename: 'dist/bundle.js', text: longBundledLine })
    const elapsedMs = performance.now() - started

    expect(res.linesScanned).toBe(1)
    expect(res.findings).toHaveLength(1)
    expect(res.findings[0]?.ruleId).toBe('xss-sink')
    expect(res.findings[0]?.evidence?.startsWith('document.write(')).toBe(true)
    expect(res.findings[0]?.evidence?.endsWith('…')).toBe(true)
    expect((res.findings[0]?.evidence ?? '').length).toBeLessThanOrEqual(160)
    expect(elapsedMs).toBeLessThan(1500)

    // Still redacts adjacent URL userinfo credentials cleanly without quadratic backtracking.
    const urlCredLine = `const u = "https://user:s3cr3t@https://user2:s3cr3t2@example.com";`
    const redacted = redactSecretEvidence(urlCredLine)
    expect(redacted).not.toContain('s3cr3t')
    expect(redacted).toContain('https://[REDACTED]@https://[REDACTED]@example.com')
  })

  it('2. resolves go.mod replace directives: skips local replacements and queries module@version replacements instead of upstream', async () => {
    const goMod = [
      'module example.com/service',
      '',
      'go 1.22',
      '',
      'require (',
      '  github.com/local/lib v1.0.0',
      '  github.com/upstream/pkg v0.4.0',
      '  github.com/versioned/pkg v1.0.0',
      '  github.com/versioned/pkg v2.0.0',
      '  github.com/clean/dep v1.5.0',
      ')',
      '',
      'replace github.com/local/lib => ../local-lib',
      'replace (',
      '  github.com/upstream/pkg => github.com/fork/pkg v0.4.1',
      '  github.com/versioned/pkg v1.0.0 => github.com/fork/versioned v1.0.1',
      ')',
    ].join('\n')

    const queriedModules: string[] = []
    const res = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'go.mod', text: goMod },
      {
        fetchImpl: async (input, init) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            const body = JSON.parse(String(init?.body)) as {
              queries: Array<{ package: { name: string }; version: string }>
            }
            queriedModules.push(...body.queries.map((q) => `${q.package.name}@${q.version}`))
            return jsonResponse({
              results: body.queries.map((q) =>
                q.package.name === 'github.com/fork/pkg' ? { vulns: [{ id: 'GO-2024-9999' }] } : {},
              ),
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GO-2024-9999`) {
            return jsonResponse({
              id: 'GO-2024-9999',
              summary: 'Forked Go package vulnerability',
              affected: [
                {
                  package: { name: 'github.com/fork/pkg', ecosystem: 'Go' },
                  database_specific: { severity: 'HIGH' },
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '0.4.2' }] }],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL: ${url}`)
        },
      },
    )

    // Local replacement must NOT be queried; replaced upstream versions must NOT be queried; only replacements + unaffected modules are queried.
    expect(queriedModules).toEqual([
      'github.com/fork/pkg@0.4.1',
      'github.com/fork/versioned@1.0.1',
      'github.com/versioned/pkg@2.0.0',
      'github.com/clean/dep@1.5.0',
    ])
    expect(queriedModules).not.toContain('github.com/local/lib@1.0.0')
    expect(queriedModules).not.toContain('github.com/upstream/pkg@0.4.0')
    expect(queriedModules).not.toContain('github.com/versioned/pkg@1.0.0')

    expect(res.dependencyStatus).toMatchObject({
      manifestKind: 'go.mod',
      ecosystem: 'Go',
      dependenciesFound: 5,
      queried: 4,
      vulnerablePackages: 1,
      lookup: 'ok',
    })
    expect(res.dependencyStatus.notes.some((n) => n.includes('replaced locally (not checked)'))).toBe(true)
    expect(res.dependencyStatus.notes.some((n) => n.includes('replacement module@version'))).toBe(true)

    const localFinding = res.findings.find((f) => f.packageName === 'github.com/local/lib')
    expect(localFinding).toBeDefined()
    expect(localFinding?.title).toContain('replaced locally, not checked')
    expect(localFinding?.evidence).toContain('../local-lib')

    const osvFinding = res.findings.find((f) => f.vulnerabilityId === 'GO-2024-9999')
    expect(osvFinding).toMatchObject({
      packageName: 'github.com/fork/pkg',
      packageVersion: '0.4.1',
      line: 7,
    })
    expect(osvFinding?.title).toContain('replaces github.com/upstream/pkg v0.4.0')
    expect(osvFinding?.evidence).toContain('replaces github.com/upstream/pkg v0.4.0')
    expect(osvFinding?.remediation).toContain('Upgrade github.com/fork/pkg to 0.4.2 or later')
  })

  it('3. queries Cargo renamed crates by package = "actual-crate", preserves local alias, and dedupes on actual name', async () => {
    const cargo = [
      '[dependencies]',
      'my_serde_json = { package = "serde_json", version = "=1.0.100" }',
      '',
      '[dev-dependencies]',
      'serde-json = "=1.0.100"',
    ].join('\n')

    const parsed = parseCargoTomlManifest(cargo)
    expect(parsed.dependencies[0]).toMatchObject({
      name: 'serde_json',
      alias: 'my_serde_json',
      exactVersion: '1.0.100',
      line: 2,
    })

    const queried: string[] = []
    const res = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'Cargo.toml', text: cargo },
      {
        fetchImpl: async (input, init) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            const body = JSON.parse(String(init?.body)) as {
              queries: Array<{ package: { name: string }; version: string }>
            }
            queried.push(...body.queries.map((q) => `${q.package.name}@${q.version}`))
            return jsonResponse({ results: [{ vulns: [{ id: 'RUSTSEC-2024-0099' }] }] })
          }
          if (url === `${OSV_VULN_API_PREFIX}RUSTSEC-2024-0099`) {
            return jsonResponse({
              id: 'RUSTSEC-2024-0099',
              summary: 'Renamed crate vulnerability',
              affected: [
                {
                  package: { name: 'serde-json', ecosystem: 'crates.io' },
                  database_specific: { severity: 'HIGH' },
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '1.0.110' }] }],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL: ${url}`)
        },
      },
    )

    // Deduped on normalized actual crate name ("serde-json") instead of querying "my_serde_json".
    expect(queried).toEqual(['serde_json@1.0.100'])
    expect(res.dependencyStatus.queried).toBe(1)
    expect(res.dependencyStatus.vulnerablePackages).toBe(1)

    const finding = res.findings.find((f) => f.vulnerabilityId === 'RUSTSEC-2024-0099')
    expect(finding).toMatchObject({
      packageName: 'serde_json',
      packageVersion: '1.0.100',
      line: 2,
      severity: 'high',
    })
    expect(finding?.title).toContain('alias my_serde_json')
    expect(finding?.evidence).toContain('alias my_serde_json')
    expect(finding?.remediation).toContain('Upgrade serde_json (Cargo alias "my_serde_json") to 1.0.110 or later')
  })

  it('4. shadows dependencies entries overridden by optionalDependencies in package.json', async () => {
    const pkgJson = [
      '{',
      '  "dependencies": {',
      '    "fsevents": "1.2.9",',
      '    "unpinned-shadowed": "*",',
      '    "kept-dep": "1.0.0"',
      '  },',
      '  "optionalDependencies": {',
      '    "fsevents": "2.3.3",',
      '    "unpinned-shadowed": "3.0.0"',
      '  }',
      '}',
    ].join('\n')

    const queried: string[] = []
    const res = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'package.json', text: pkgJson },
      {
        fetchImpl: async (input, init) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            const body = JSON.parse(String(init?.body)) as {
              queries: Array<{ package: { name: string }; version: string }>
            }
            queried.push(...body.queries.map((q) => `${q.package.name}@${q.version}`))
            return jsonResponse({
              results: body.queries.map((q) =>
                q.package.name === 'fsevents' ? { vulns: [{ id: 'GHSA-opt-only' }] } : {},
              ),
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-opt-only`) {
            return jsonResponse({
              id: 'GHSA-opt-only',
              summary: 'Optional dependency advisory',
              database_specific: { severity: 'MEDIUM' },
            })
          }
          throw new Error(`Unexpected URL: ${url}`)
        },
      },
    )

    expect(queried).toEqual(['kept-dep@1.0.0', 'fsevents@2.3.3', 'unpinned-shadowed@3.0.0'])
    expect(queried).not.toContain('fsevents@1.2.9')
    expect(res.dependencyStatus.dependenciesFound).toBe(3)
    expect(res.findings.filter((f) => f.ruleId === 'dep-unpinned-version')).toEqual([])

    const finding = res.findings.find((f) => f.vulnerabilityId === 'GHSA-opt-only')
    expect(finding).toMatchObject({
      packageName: 'fsevents',
      packageVersion: '2.3.3',
      line: 8,
    })
  })

  it('5. includes exactVersion in OSV dedupe key so two vulnerable versions of one package both emit findings', async () => {
    const pkgJson = JSON.stringify(
      {
        dependencies: { lodash: '4.17.19' },
        devDependencies: { lodash: '4.17.20' },
      },
      null,
      2,
    )

    const res = await runWorkspaceSecurityChecks(
      { mode: 'code', filename: 'package.json', text: pkgJson },
      {
        fetchImpl: async (input) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            return jsonResponse({
              results: [
                { vulns: [{ id: 'GHSA-35jh-r3h4-6jhm' }, { id: 'GHSA-35jh-r3h4-6jhm' }] },
                { vulns: [{ id: 'GHSA-35jh-r3h4-6jhm' }] },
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
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '4.17.21' }] }],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL: ${url}`)
        },
      },
    )

    const osvFindings = res.findings.filter((f) => f.ruleId === 'osv-vulnerability')
    expect(osvFindings).toHaveLength(2)
    expect(osvFindings.map((f) => f.packageVersion)).toEqual(['4.17.19', '4.17.20'])
    expect(osvFindings.map((f) => f.line)).toEqual([3, 6])
    expect(res.dependencyStatus.queried).toBe(2)
    expect(res.dependencyStatus.vulnerablePackages).toBe(1)
  })

  it('6. compares semver prereleases accurately when selecting fixed versions without breaking non-comparable checks', async () => {
    const res = await queryOsvDependencies(
      [
        { name: 'pkg-pre-to-stable', versionSpec: '1.2.3-beta.1', exactVersion: '1.2.3-beta.1', line: 1 },
        { name: 'pkg-pre-num', versionSpec: '1.2.3-alpha.2', exactVersion: '1.2.3-alpha.2', line: 2 },
        { name: 'pkg-stable-skip-pre', versionSpec: '1.2.2', exactVersion: '1.2.2', line: 3 },
        { name: 'pkg-no-downgrade', versionSpec: '1.2.3', exactVersion: '1.2.3', line: 4 },
      ],
      'npm',
      'package.json',
      {
        fetchImpl: async (input) => {
          const url = String(input)
          if (url === OSV_QUERYBATCH_URL) {
            return jsonResponse({
              results: [
                { vulns: [{ id: 'GHSA-pre-1' }] },
                { vulns: [{ id: 'GHSA-pre-2' }] },
                { vulns: [{ id: 'GHSA-pre-3' }] },
                { vulns: [{ id: 'GHSA-pre-4' }] },
              ],
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-pre-1`) {
            return jsonResponse({
              id: 'GHSA-pre-1',
              database_specific: { severity: 'HIGH' },
              affected: [
                {
                  package: { name: 'pkg-pre-to-stable', ecosystem: 'npm' },
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '1.2.3' }] }],
                },
              ],
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-pre-2`) {
            return jsonResponse({
              id: 'GHSA-pre-2',
              database_specific: { severity: 'HIGH' },
              affected: [
                {
                  package: { name: 'pkg-pre-num', ecosystem: 'npm' },
                  ranges: [
                    {
                      type: 'SEMVER',
                      events: [{ introduced: '0' }, { fixed: '1.2.3-alpha.10' }, { fixed: '1.2.3-alpha.1' }],
                    },
                  ],
                },
              ],
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-pre-3`) {
            return jsonResponse({
              id: 'GHSA-pre-3',
              database_specific: { severity: 'HIGH' },
              affected: [
                {
                  package: { name: 'pkg-stable-skip-pre', ecosystem: 'npm' },
                  ranges: [
                    {
                      type: 'SEMVER',
                      events: [{ introduced: '0' }, { fixed: '1.2.3-rc.1' }, { fixed: '1.2.3' }],
                    },
                  ],
                },
              ],
            })
          }
          if (url === `${OSV_VULN_API_PREFIX}GHSA-pre-4`) {
            return jsonResponse({
              id: 'GHSA-pre-4',
              database_specific: { severity: 'HIGH' },
              affected: [
                {
                  package: { name: 'pkg-no-downgrade', ecosystem: 'npm' },
                  ranges: [{ type: 'SEMVER', events: [{ introduced: '0' }, { fixed: '1.2.3-beta.1' }] }],
                },
              ],
            })
          }
          throw new Error(`Unexpected URL: ${url}`)
        },
      },
    )

    expect(res.findings[0]?.remediation).toContain('Upgrade pkg-pre-to-stable to 1.2.3 or later')
    expect(res.findings[1]?.remediation).toContain('Upgrade pkg-pre-num to 1.2.3-alpha.10 or later')
    expect(res.findings[2]?.remediation).toContain('Upgrade pkg-stable-skip-pre to 1.2.3 or later')
    expect(res.findings[3]?.remediation).toContain('version not affected per the OSV advisory')
  })

  it('7. redacts quoted secrets containing apostrophes or nested alternate quotes across rules', () => {
    const doubleQuotedWithApostrophe = "it's-a-real-secret-value"
    const singleQuotedWithDoubleQuote = 'say-"hello"-secret-value'
    const backtickWithBoth = 'both-\'and-"-secret-value'
    const code = [
      `const password = "${doubleQuotedWithApostrophe}"; eval(userInput)`,
      `const api_key = '${singleQuotedWithDoubleQuote}'; eval(userInput)`,
      `const secret = \`${backtickWithBoth}\`; eval(userInput)`,
      `const db_password = process.env.PASS || "${doubleQuotedWithApostrophe}"; eval(userInput)`,
    ].join('\n')

    const res = scanRuntimeRisks({ mode: 'code', filename: 'src/auth.ts', text: code })
    const codeFindings = res.findings.filter((f) => f.ruleId === 'code-injection')
    const secretFindings = res.findings.filter((f) => f.ruleId === 'hardcoded-secret')
    expect(codeFindings).toHaveLength(4)
    expect(secretFindings).toHaveLength(4)

    const serialized = JSON.stringify(res.findings)
    expect(serialized).not.toContain(doubleQuotedWithApostrophe)
    expect(serialized).not.toContain(singleQuotedWithDoubleQuote)
    expect(serialized).not.toContain(backtickWithBoth)
    for (const f of codeFindings) {
      expect(f.evidence).toContain('[REDACTED]')
    }

    expect(redactSecretEvidence(`password = "${doubleQuotedWithApostrophe}"`)).toBe('password = "[REDACTED]"')
  })

  it('8. never quotes submitted text or credential fragments from malformed package.json parser errors', async () => {
    const fakeCredFragment = 'sk_test_leak_fragment_99887766'
    const malformedJson = `{ "dependencies": { "pkg": "1.0.0" }, "token": "${fakeCredFragment}", bad_unquoted_key }`

    const parsed = parsePackageJsonManifest(malformedJson)
    expect(parsed.parseError).toContain('Invalid package.json JSON')
    expect(parsed.parseError).not.toContain(fakeCredFragment)
    expect(parsed.parseError).not.toContain('bad_unquoted_key')

    const res = await runWorkspaceSecurityChecks({
      mode: 'code',
      filename: 'package.json',
      text: malformedJson,
    })
    const serialized = JSON.stringify(res)
    expect(serialized).not.toContain(fakeCredFragment)
    expect(serialized).not.toContain('bad_unquoted_key')

    const report = buildMarkdownReport(undefined, 'package.json', res)
    expect(report).not.toContain(fakeCredFragment)
    const jsonFinding = res.findings.find((f) => f.ruleId === 'invalid-manifest-json')
    expect(jsonFinding).toBeDefined()
    expect(buildFixPrompt(jsonFinding!)).not.toContain(fakeCredFragment)
  })

  it('9. handles SQL SELECT whitespace pathological input and minified package.json in linear time', async () => {
    const startSql = performance.now()
    const pathologicalLine = `const sql = "SELECT${' '.repeat(40_000)}"; db.query(sql + userInput)`
    const sqlRes = await runWorkspaceSecurityChecks({
      mode: 'code',
      filename: 'query.ts',
      text: pathologicalLine,
    })
    expect(performance.now() - startSql).toBeLessThan(1000)
    expect(sqlRes.findings).toBeDefined()

    const deps: Record<string, string> = {}
    for (let i = 0; i < 300; i += 1) {
      deps[`pkg-${i}`] = '1.0.0'
    }
    const minified = JSON.stringify({ dependencies: deps })
    const startJson = performance.now()
    const parsed = parsePackageJsonManifest(minified)
    expect(performance.now() - startJson).toBeLessThan(500)
    expect(parsed.dependencies.length).toBe(300)
    expect(parsed.dependencies[0]?.line).toBe(1)
  })
})

describe('additional OSV ecosystems', () => {
  it('detects new manifests and ecosystems by basename', () => {
    expect(detectManifestKind('pom.xml')).toEqual({ manifestKind: 'pom.xml', ecosystem: 'Maven' })
    expect(detectManifestKind('app/build.gradle.kts')).toEqual({
      manifestKind: 'build.gradle.kts',
      ecosystem: 'Maven',
    })
    expect(detectManifestKind('composer.json')).toEqual({ manifestKind: 'composer.json', ecosystem: 'Packagist' })
    expect(detectManifestKind('src/Api/Api.csproj')).toEqual({ manifestKind: 'csproj', ecosystem: 'NuGet' })
    expect(detectManifestKind('packages.lock.json')).toEqual({
      manifestKind: 'packages.lock.json',
      ecosystem: 'NuGet',
    })
    expect(detectManifestKind('Gemfile.lock')).toEqual({ manifestKind: 'Gemfile.lock', ecosystem: 'RubyGems' })
    expect(detectManifestKind('Pipfile.lock')).toEqual({ manifestKind: 'Pipfile.lock', ecosystem: 'PyPI' })
    expect(detectManifestKind('poetry.lock')).toEqual({ manifestKind: 'poetry.lock', ecosystem: 'PyPI' })
    expect(detectManifestKind('pnpm-lock.yaml')).toEqual({ manifestKind: 'pnpm-lock.yaml', ecosystem: 'npm' })
    expect(detectManifestKind('yarn.lock')).toEqual({ manifestKind: 'yarn.lock', ecosystem: 'npm' })
  })

  it('parses pom.xml properties, ranges, and skips managed/plugin dependencies', () => {
    const parsed = parsePomXmlManifest(
      [
        '<project>',
        '  <properties><log4j.version>2.14.1</log4j.version></properties>',
        '  <dependencyManagement><dependencies>',
        '    <dependency><groupId>org.example</groupId><artifactId>managed</artifactId><version>1.0</version></dependency>',
        '  </dependencies></dependencyManagement>',
        '  <dependencies>',
        '    <dependency>',
        '      <groupId>org.apache.logging.log4j</groupId>',
        '      <artifactId>log4j-core</artifactId>',
        '      <version>${log4j.version}</version>',
        '    </dependency>',
        '    <dependency><groupId>com.example</groupId><artifactId>ranged</artifactId><version>[1.2,2.0)</version></dependency>',
        '    <dependency><groupId>com.example</groupId><artifactId>bom-managed</artifactId></dependency>',
        '    <dependency><groupId>com.example</groupId><artifactId>unresolved</artifactId><version>${missing.version}</version></dependency>',
        '  </dependencies>',
        '  <build><plugins><plugin><dependencies>',
        '    <dependency><groupId>com.example</groupId><artifactId>plugin-dep</artifactId><version>9.9</version></dependency>',
        '  </dependencies></plugin></plugins></build>',
        '</project>',
      ].join('\n'),
    )
    expect(parsed.dependencies).toEqual([
      expect.objectContaining({
        name: 'org.apache.logging.log4j:log4j-core',
        exactVersion: '2.14.1',
      }),
      expect.objectContaining({ name: 'com.example:ranged', exactVersion: '1.2', isRangeMinimum: true }),
    ])
    expect(parsed.skippedCount).toBe(2)
  })

  it('parses Gradle string/map notation and skips catalog or variable versions', () => {
    const parsed = parseGradleManifest(
      [
        'dependencies {',
        "    implementation 'org.apache.logging.log4j:log4j-core:2.14.1'",
        '    testImplementation("junit:junit:4.13.2")',
        "    api group: 'com.example', name: 'lib', version: '1.0.0'",
        '    runtimeOnly(group = "com.example", name = "kts-lib", version = "2.0.0")',
        "    implementation 'com.example:dynamic:1.+'",
        '    implementation libs.spring.boot',
        '    implementation "com.example:variable:$libVersion"',
        '    implementation "$group:lib:1.0.0"',
        '    /*',
        "    implementation 'com.example:commented:9.9.9'",
        '    */',
        '}',
      ].join('\n'),
    )
    expect(parsed.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.isUnpinned])).toEqual([
      ['org.apache.logging.log4j:log4j-core', '2.14.1', undefined],
      ['junit:junit', '4.13.2', undefined],
      ['com.example:lib', '1.0.0', undefined],
      ['com.example:kts-lib', '2.0.0', undefined],
      ['com.example:dynamic', undefined, true],
    ])
    expect(parsed.skippedCount).toBe(3)
  })

  it('parses composer.json ranges and skips platform packages', () => {
    const parsed = parseComposerJsonManifest(
      JSON.stringify({
        require: { php: '^8.1', 'ext-json': '*', 'guzzlehttp/guzzle': '^7.2', 'vendor/exact': 'v1.2.3' },
        'require-dev': { 'phpunit/phpunit': '^10.0', 'vendor/branch': 'dev-main' },
      }),
    )
    expect(parsed.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.isRangeMinimum, dep.isUnpinned])).toEqual([
      ['guzzlehttp/guzzle', '7.2.0', true, undefined],
      ['vendor/exact', '1.2.3', undefined, undefined],
      ['phpunit/phpunit', '10.0.0', true, undefined],
      ['vendor/branch', undefined, undefined, true],
    ])
  })

  it('parses csproj references and packages.lock.json resolved versions', () => {
    const csproj = parseCsprojManifest(
      [
        '<Project>',
        '  <PropertyGroup><NewtonsoftVersion>13.0.1</NewtonsoftVersion><PackageName>Named.Package</PackageName></PropertyGroup>',
        '  <ItemGroup>',
        '    <PackageReference Include="Newtonsoft.Json" Version="$(NewtonsoftVersion)" />',
        '    <PackageReference Include="Floating.Package" Version="1.*" />',
        '    <PackageReference Include="Centrally.Managed" />',
        '    <PackageReference Include="Child.Version"><Version>2.0.0</Version></PackageReference>',
        '    <PackageReference Include="$(PackageName)" Version="3.0.0" />',
        '  </ItemGroup>',
        '</Project>',
      ].join('\n'),
    )
    expect(csproj.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.isUnpinned])).toEqual([
      ['Newtonsoft.Json', '13.0.1', undefined],
      ['Floating.Package', undefined, true],
      ['Child.Version', '2.0.0', undefined],
      ['Named.Package', '3.0.0', undefined],
    ])
    expect(csproj.skippedCount).toBe(1)

    const lock = parsePackagesLockManifest(
      JSON.stringify({
        version: 1,
        dependencies: {
          'net8.0': {
            'Newtonsoft.Json': { type: 'Direct', requested: '[13.0.1, )', resolved: '13.0.1' },
            'Transitive.Package': { type: 'Transitive', resolved: '1.0.0' },
            'Local.Project': { type: 'Project' },
          },
        },
      }),
    )
    expect(lock.dependencies.map((dep) => [dep.name, dep.exactVersion])).toEqual([
      ['Newtonsoft.Json', '13.0.1'],
      ['Transitive.Package', '1.0.0'],
    ])
  })

  it('parses Gemfile.lock specs, platform suffixes, and git sources without URLs', () => {
    const parsed = parseGemfileLockManifest(
      [
        'GIT',
        '  remote: https://user:secret-token@example.com/repo.git',
        '  revision: abc123',
        '  specs:',
        '    internal-gem (0.1.0)',
        '',
        'GEM',
        '  remote: https://rubygems.org/',
        '  specs:',
        '    actionpack (7.1.0)',
        '      activesupport (= 7.1.0)',
        '    nokogiri (1.16.0-x64-mingw-ucrt)',
        '    nokogiri (1.16.0-arm64-darwin)',
        '',
        'PLATFORMS',
        '  ruby',
        '',
        'DEPENDENCIES',
        '  actionpack',
      ].join('\n'),
    )
    expect(parsed.dependencies).toEqual([
      expect.objectContaining({ name: 'internal-gem', nonRegistrySource: 'git' }),
      expect.objectContaining({ name: 'actionpack', exactVersion: '7.1.0' }),
      expect.objectContaining({ name: 'nokogiri', exactVersion: '1.16.0' }),
    ])
    expect(JSON.stringify(parsed.dependencies)).not.toContain('secret-token')
  })

  it('parses Pipfile.lock and poetry.lock, labelling non-registry sources', () => {
    const pipfile = parsePipfileLockManifest(
      JSON.stringify({
        default: {
          requests: { version: '==2.31.0' },
          'internal-pkg': { git: 'https://user:secret-token@example.com/repo.git', ref: 'abc' },
        },
        develop: { pytest: { version: '==8.0.0' } },
      }),
    )
    expect(pipfile.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.nonRegistrySource])).toEqual([
      ['requests', '2.31.0', undefined],
      ['internal-pkg', undefined, 'git'],
      ['pytest', '8.0.0', undefined],
    ])
    expect(JSON.stringify(pipfile.dependencies)).not.toContain('secret-token')

    const poetry = parsePoetryLockManifest(
      [
        '[[package]]',
        'name = "requests"',
        'version = "2.31.0"',
        '',
        '[[package]]',
        'name = "internal-pkg"',
        'version = "0.1.0"',
        '',
        '[package.source]',
        'type = "git"',
        'url = "https://user:secret-token@example.com/repo.git"',
      ].join('\n'),
    )
    expect(poetry.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.nonRegistrySource])).toEqual([
      ['requests', '2.31.0', undefined],
      ['internal-pkg', undefined, 'git'],
    ])
    expect(JSON.stringify(poetry.dependencies)).not.toContain('secret-token')
  })

  it('parses pnpm-lock.yaml and yarn.lock resolved versions', () => {
    const pnpm = parsePnpmLockManifest(
      [
        'lockfileVersion: "9.0"',
        '',
        'importers:',
        '  .:',
        '    dependencies:',
        '      lodash:',
        '        specifier: ^4.17.21',
        '        version: 4.17.21',
        '',
        'packages:',
        '  lodash@4.17.21:',
        '    resolution: {integrity: sha512-example}',
        "  '@scope/pkg@1.2.3':",
        '    resolution: {integrity: sha512-example}',
        '',
        'snapshots:',
        '  lodash@4.17.21: {}',
        '  react-dom@18.2.0(react@18.2.0):',
        '    dependencies:',
        '      react: 18.2.0',
      ].join('\n'),
    )
    expect(pnpm.dependencies.map((dep) => [dep.name, dep.exactVersion])).toEqual([
      ['lodash', '4.17.21'],
      ['@scope/pkg', '1.2.3'],
      ['react-dom', '18.2.0'],
    ])

    const yarnClassic = parseYarnLockManifest(
      [
        '# yarn lockfile v1',
        '',
        'lodash@^4.17.21:',
        '  version "4.17.21"',
        '  resolved "https://registry.yarnpkg.com/lodash/-/lodash-4.17.21.tgz#abc"',
        '',
        '"@scope/pkg@^1.0.0", "@scope/pkg@^1.2.0":',
        '  version "1.2.3"',
      ].join('\n'),
    )
    expect(yarnClassic.dependencies.map((dep) => [dep.name, dep.exactVersion])).toEqual([
      ['lodash', '4.17.21'],
      ['@scope/pkg', '1.2.3'],
    ])

    const yarnBerry = parseYarnLockManifest(
      [
        '"lodash@npm:^4.17.21":',
        '  version: 4.17.21',
        '  resolution: "lodash@npm:4.17.21"',
        '',
        '"internal@workspace:*":',
        '  version: 0.0.0-use.local',
        '  resolution: "internal@workspace:packages/internal"',
      ].join('\n'),
    )
    expect(yarnBerry.dependencies.map((dep) => [dep.name, dep.exactVersion, dep.nonRegistrySource])).toEqual([
      ['lodash', '4.17.21', undefined],
      ['internal', undefined, 'workspace'],
    ])
  })

  it('queries OSV with the Maven ecosystem for pom.xml end to end', async () => {
    const calls: Array<{ url: string; body?: string }> = []
    const fetchImpl = (async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), body: typeof init?.body === 'string' ? init.body : undefined })
      if (String(url).includes('querybatch')) {
        return jsonResponse({ results: [{ vulns: [{ id: 'GHSA-test-0001' }] }] })
      }
      return jsonResponse({
        id: 'GHSA-test-0001',
        summary: 'Example advisory',
        affected: [
          {
            package: { name: 'org.apache.logging.log4j:log4j-core', ecosystem: 'Maven' },
            ranges: [{ type: 'ECOSYSTEM', events: [{ introduced: '0' }, { fixed: '2.17.0' }] }],
          },
        ],
      })
    }) as typeof fetch
    const result = await runWorkspaceSecurityChecks(
      {
        mode: 'code',
        filename: 'pom.xml',
        text: '<project><dependencies><dependency><groupId>org.apache.logging.log4j</groupId><artifactId>log4j-core</artifactId><version>2.14.1</version></dependency></dependencies></project>',
      },
      { fetchImpl },
    )
    expect(result.dependencyStatus).toMatchObject({
      manifestKind: 'pom.xml',
      ecosystem: 'Maven',
      dependenciesFound: 1,
      queried: 1,
      vulnerablePackages: 1,
      lookup: 'ok',
    })
    expect(calls[0]?.body).toContain('"ecosystem":"Maven"')
    expect(calls[0]?.body).toContain('org.apache.logging.log4j:log4j-core')
    expect(result.findings.some((finding) => finding.vulnerabilityId === 'GHSA-test-0001')).toBe(true)
  })
})
