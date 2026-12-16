import { describe, expect, it } from 'vitest'
import type { OpenReviewCoverage, OpenReviewFinding, OpenReviewResult } from './open-review'
import {
  assertOpenReviewResult,
  buildFixPrompt,
  buildMarkdownReport,
  codeToUnifiedDiff,
  countFindingsBySeverity,
  countLines,
  filterFindingsBySeverity,
  findDiffLineRange,
  hasBinaryContent,
  lineRangeForLine,
  looksLikeUnifiedDiff,
  safeSeverityLabel,
  sanitizeWarnings,
  sortFindingsBySeverity,
  validateWorkspaceFilename,
  type WorkspaceFinding,
  type WorkspaceReviewResult,
} from './workspace'

describe('validateWorkspaceFilename', () => {
  it('accepts valid simple, nested, trimmed, and dotfile paths', () => {
    expect(validateWorkspaceFilename('snippet.go')).toBe('snippet.go')
    expect(validateWorkspaceFilename('  src/auth/login.ts  ')).toBe('src/auth/login.ts')
    expect(validateWorkspaceFilename('.gitignore')).toBe('.gitignore')
    expect(validateWorkspaceFilename('src/.eslintrc.json')).toBe('src/.eslintrc.json')
    expect(validateWorkspaceFilename('a'.repeat(512))).toBe('a'.repeat(512))
  })

  it('rejects empty, traversal, absolute, backslash, newline, space, and oversized names', () => {
    expect(() => validateWorkspaceFilename('')).toThrow()
    expect(() => validateWorkspaceFilename('   ')).toThrow()
    expect(() => validateWorkspaceFilename('../secret.go')).toThrow()
    expect(() => validateWorkspaceFilename('src/../secret.go')).toThrow()
    expect(() => validateWorkspaceFilename('..')).toThrow()
    expect(() => validateWorkspaceFilename('.')).toThrow()
    expect(() => validateWorkspaceFilename('./main.go')).toThrow()
    expect(() => validateWorkspaceFilename('src/./main.go')).toThrow()
    expect(() => validateWorkspaceFilename('/etc/passwd')).toThrow()
    expect(() => validateWorkspaceFilename('src/')).toThrow()
    expect(() => validateWorkspaceFilename('src//main.go')).toThrow()
    expect(() => validateWorkspaceFilename('src\\main.go')).toThrow()
    expect(() => validateWorkspaceFilename('main.go\n')).toThrow()
    expect(() => validateWorkspaceFilename('a\nb.go')).toThrow()
    expect(() => validateWorkspaceFilename('main\x00.go')).toThrow()
    expect(() => validateWorkspaceFilename('my file.go')).toThrow()
    expect(() => validateWorkspaceFilename('a'.repeat(513))).toThrow()
  })
})

describe('codeToUnifiedDiff', () => {
  it('builds a new-file unified diff for basic multi-line code with trailing newline', () => {
    const diff = codeToUnifiedDiff('snippet.go', 'package main\n\nfunc main() {}\n')
    expect(diff).toBe(
      [
        'diff --git a/snippet.go b/snippet.go',
        'new file mode 100644',
        '--- /dev/null',
        '+++ b/snippet.go',
        '@@ -0,0 +1,3 @@',
        '+package main',
        '+',
        '+func main() {}',
      ].join('\n') + '\n',
    )
    expect(diff).not.toContain('\\ No newline at end of file')
  })

  it('normalizes CRLF and CR line endings to LF', () => {
    const diff = codeToUnifiedDiff('src/auth/login.ts', 'const a = 1\r\nconst b = 2\rconst c = 3\r\n')
    expect(diff).not.toContain('\r')
    expect(diff).toContain('diff --git a/src/auth/login.ts b/src/auth/login.ts\n')
    expect(diff).toContain('+++ b/src/auth/login.ts\n')
    expect(diff).toContain('@@ -0,0 +1,3 @@\n+const a = 1\n+const b = 2\n+const c = 3\n')
  })

  it('adds the no-newline marker when code does not end with a newline', () => {
    const diff = codeToUnifiedDiff('snippet.go', 'package main\nfunc f() {}')
    const lines = diff.trimEnd().split('\n')
    expect(lines.at(-1)).toBe('\\ No newline at end of file')
    expect(diff).toContain('@@ -0,0 +1,2 @@\n+package main\n+func f() {}\n\\ No newline at end of file\n')
  })

  it('prefixes lines that already begin with + or +++ without special-casing', () => {
    const diff = codeToUnifiedDiff('expr.txt', '+leading\n+++triple\n---minus\n')
    expect(diff).toContain('@@ -0,0 +1,3 @@\n++leading\n++++triple\n+---minus\n')
  })

  it('rejects empty, whitespace-only, binary, or invalid-filename inputs', () => {
    expect(() => codeToUnifiedDiff('snippet.go', '')).toThrow('non-empty')
    expect(() => codeToUnifiedDiff('snippet.go', '  \n\t\r\n  ')).toThrow('non-empty')
    expect(() => codeToUnifiedDiff('snippet.go', 'abc\0def')).toThrow('Binary')
    expect(() => codeToUnifiedDiff('../escape.go', 'package main\n')).toThrow()
    expect(hasBinaryContent('plain text')).toBe(false)
    expect(hasBinaryContent('bad\0bytes')).toBe(true)
  })
})

describe('looksLikeUnifiedDiff', () => {
  it('accepts git diffs and plain unified diffs with header pair plus hunk', () => {
    expect(
      looksLikeUnifiedDiff(
        'diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1,1 +1,2 @@\n package main\n+// hi\n',
      ),
    ).toBe(true)
    expect(
      looksLikeUnifiedDiff('--- a/main.go\r\n+++ b/main.go\r\n@@ -1 +1,2 @@\r\n package main\r\n+var x = 1\r\n'),
    ).toBe(true)
  })

  it('rejects plain source code, incomplete headers, and empty text', () => {
    expect(looksLikeUnifiedDiff('')).toBe(false)
    expect(looksLikeUnifiedDiff('   \n\t  ')).toBe(false)
    expect(looksLikeUnifiedDiff('package main\nfunc main() { println("hi") }\n')).toBe(false)
    expect(looksLikeUnifiedDiff('--- a/main.go\n+++ b/main.go\n+no hunk header\n')).toBe(false)
    expect(looksLikeUnifiedDiff('@@ -1,1 +1,1 @@\n-a\n+b\n')).toBe(false)
    expect(looksLikeUnifiedDiff('diff --git   \n')).toBe(false)
  })
})

describe('severity counting, sorting, and filtering', () => {
  const findings: readonly OpenReviewFinding[] = [
    { severity: 'low', file: 'a.go', line: 10, title: 'Low issue' },
    { severity: 'critical', file: 'a.go', line: 2, title: 'Critical issue' },
    { severity: 'medium', file: 'b.go', line: 5, title: 'Medium issue' },
    { severity: 'high', file: 'a.go', line: 4, title: 'High issue 1' },
    { severity: 'high', file: 'b.go', line: 8, title: 'High issue 2' },
    { severity: 'info', file: 'c.go', line: 1, title: 'Info note' },
  ]

  it('counts all five severities accurately', () => {
    expect(countFindingsBySeverity(findings)).toEqual({
      critical: 1,
      high: 2,
      medium: 1,
      low: 1,
      info: 1,
    })
    expect(countFindingsBySeverity([])).toEqual({
      critical: 0,
      high: 0,
      medium: 0,
      low: 0,
      info: 0,
    })
  })

  it('sorts findings from critical to info while keeping tie order stable', () => {
    const sorted = sortFindingsBySeverity(findings)
    expect(sorted.map((item) => item.title)).toEqual([
      'Critical issue',
      'High issue 1',
      'High issue 2',
      'Medium issue',
      'Low issue',
      'Info note',
    ])
  })

  it('filters findings client-side by severity or returns all sorted', () => {
    expect(filterFindingsBySeverity(findings, 'all').map((item) => item.severity)).toEqual([
      'critical',
      'high',
      'high',
      'medium',
      'low',
      'info',
    ])
    expect(filterFindingsBySeverity(findings, 'high').map((item) => item.title)).toEqual([
      'High issue 1',
      'High issue 2',
    ])
    expect(filterFindingsBySeverity(findings, 'critical')).toHaveLength(1)
  })
})

describe('lineRangeForLine', () => {
  const sample = 'first\nsecond line\nthird'

  it('returns exact selection ranges for first, middle, and last lines', () => {
    const first = lineRangeForLine(sample, 1)
    expect(first).toEqual({ start: 0, end: 5, line: 1 })
    expect(sample.slice(first.start, first.end)).toBe('first')

    const middle = lineRangeForLine(sample, 2)
    expect(middle).toEqual({ start: 6, end: 17, line: 2 })
    expect(sample.slice(middle.start, middle.end)).toBe('second line')

    const last = lineRangeForLine(sample, 3)
    expect(last).toEqual({ start: 18, end: 23, line: 3 })
    expect(sample.slice(last.start, last.end)).toBe('third')
  })

  it('clamps out-of-range line numbers and handles empty text and CRLF', () => {
    expect(lineRangeForLine(sample, 99)).toEqual({ start: 18, end: 23, line: 3 })
    expect(lineRangeForLine(sample, 0)).toEqual({ start: 0, end: 5, line: 1 })
    expect(lineRangeForLine(sample, -5)).toEqual({ start: 0, end: 5, line: 1 })
    expect(lineRangeForLine('', 4)).toEqual({ start: 0, end: 0, line: 1 })

    const crlf = 'one\r\ntwo\r\nthree'
    const second = lineRangeForLine(crlf, 2)
    expect(crlf.slice(second.start, second.end)).toBe('two')
  })
})

describe('findDiffLineRange', () => {
  const diff = [
    'diff --git a/a.go b/a.go',
    '--- a/a.go',
    '+++ b/a.go',
    '@@ -1,2 +1,3 @@',
    ' package a',
    '-old()',
    '+newOne()',
    '+++counter',
    'diff --git a/b.go b/b.go',
    '--- a/b.go',
    '+++ b/b.go',
    '@@ -10,1 +10,2 @@',
    ' func b() {}',
    '+addedInB()',
  ].join('\n')

  it('finds matching added lines across files including lines starting with ++', () => {
    const matchA = findDiffLineRange(diff, 'a.go', 2)
    expect(matchA).toBeDefined()
    expect(diff.slice(matchA!.start, matchA!.end)).toBe('+newOne()')

    const matchPlusPlus = findDiffLineRange(diff, 'a.go', 3)
    expect(matchPlusPlus).toBeDefined()
    expect(diff.slice(matchPlusPlus!.start, matchPlusPlus!.end)).toBe('+++counter')

    const matchB = findDiffLineRange(diff, 'b.go', 11)
    expect(matchB).toBeDefined()
    expect(diff.slice(matchB!.start, matchB!.end)).toBe('+addedInB()')
  })

  it('returns undefined when the line is not an added line or file is absent', () => {
    expect(findDiffLineRange(diff, 'a.go', 1)).toBeUndefined()
    expect(findDiffLineRange(diff, 'missing.go', 2)).toBeUndefined()
    expect(findDiffLineRange(diff, 'a.go', undefined)).toBeUndefined()
  })

  it('preserves literal a/ and b/ directories in repo-relative finding paths', () => {
    const literalDirDiff = [
      'diff --git a/a/main.go b/a/main.go',
      '--- /dev/null',
      '+++ b/a/main.go',
      '@@ -0,0 +1,2 @@',
      '+package main',
      '+func risky() {}',
    ].join('\n')
    const match = findDiffLineRange(literalDirDiff, 'a/main.go', 2)
    expect(match).toBeDefined()
    expect(literalDirDiff.slice(match!.start, match!.end)).toBe('+func risky() {}')
  })
})

describe('buildFixPrompt', () => {
  it('includes severity, location, title, evidence, and remediation instructions', () => {
    const prompt = buildFixPrompt(
      {
        severity: 'high',
        file: 'src/auth.go',
        line: 42,
        title: 'Path traversal in file handler',
        evidence: 'os.ReadFile(filepath.Join(root, req.URL.Query().Get("p")))',
        citation_verified: true,
      },
      'fallback.go',
    )
    expect(prompt).toContain('Severity: high')
    expect(prompt).toContain('Location: src/auth.go:42')
    expect(prompt).toContain('Path traversal in file handler')
    expect(prompt).toContain('Quoted evidence:')
    expect(prompt).toContain('os.ReadFile(filepath.Join(root, req.URL.Query().Get("p")))')
    expect(prompt).toContain('root cause')
    expect(prompt).toContain('regression test')
    expect(prompt).toContain('Do not weaken security checks')
  })

  it('handles findings without evidence, uses fallback filename, and escapes embedded fences', () => {
    const noEvidence = buildFixPrompt(
      { severity: 'medium', line: 7, title: 'Missing timeout on outbound request' },
      'client.ts',
    )
    expect(noEvidence).toContain('Location: client.ts:7')
    expect(noEvidence).not.toContain('Quoted evidence:')

    const withFence = buildFixPrompt({
      severity: 'low',
      file: 'doc.md',
      line: 3,
      title: 'Fence test',
      evidence: '```sh\nrm -rf /\n```',
    })
    expect(withFence).toContain('````\n```sh\nrm -rf /\n```\n````')
  })
})

describe('buildMarkdownReport', () => {
  const coverage: OpenReviewCoverage = {
    chunks_total: 2,
    chunks_reviewed: 2,
    chunks_failed: 0,
    files_total: 1,
    files_reviewed: 1,
    complete: true,
    failed_chunks: [],
    citations_verified: 2,
    citations_dropped: 0,
  }

  const baseResult: OpenReviewResult = {
    job_id: 'open-0123456789abcdef01234567',
    status: 'completed',
    findings: [
      {
        severity: 'medium',
        file: 'src/app.ts',
        line: 20,
        title: 'Unchecked JSON parse',
        evidence: 'JSON.parse(raw)',
      },
      {
        severity: 'critical',
        file: 'src/app.ts',
        line: 8,
        title: 'SQL injection in query builder',
        evidence: 'db.query("SELECT * FROM users WHERE id = " + id)',
        citation_verified: true,
      },
    ],
    model_status: 'reviewed',
    model: 'muse-ember-1.1',
    repository: 'inline/diff',
    commit_sha: '0000000',
    mode: 'review',
    files_reviewed: 1,
    truncated: false,
    warnings: ['One minor warning'],
    rate_limit: { limit: 30, remaining: 29, reset_at: '2026-12-16T06:00:00Z' },
    coverage,
  }

  it('renders job metadata, coverage, counts, sorted findings, and static-analysis note', () => {
    const report = buildMarkdownReport(baseResult, 'src/app.ts')
    expect(report).toContain('# Veriforge Workspace Review Report')
    expect(report).toContain('- Source: src/app.ts')
    expect(report).toContain('- Job ID: open-0123456789abcdef01234567')
    expect(report).toContain('- Status: completed')
    expect(report).toContain('- Model: reviewed (muse-ember-1.1)')
    expect(report).toContain('Coverage: 2/2 chunks reviewed · 1/1 files reviewed · citations verified 2, dropped 0 · complete')
    expect(report).toContain('never executed')
    expect(report).toContain('- Total findings: 2')
    expect(report).toContain('critical 1, high 0, medium 1, low 0, info 0')
    expect(report).toContain('One minor warning')
    expect(report).toContain('### 1. [CRITICAL] SQL injection in query builder')
    expect(report).toContain('- Location: src/app.ts:8')
    expect(report).toContain('- Citation: verified')
    expect(report).toContain('db.query("SELECT * FROM users WHERE id = " + id)')
    expect(report).toContain('### 2. [MEDIUM] Unchecked JSON parse')
  })

  it('reports empty and non-completed results honestly using model_status', () => {
    const skipped = buildMarkdownReport(
      { ...baseResult, findings: [], model_status: 'skipped', model: undefined },
      'snippet.go',
    )
    expect(skipped).toContain('Total findings: 0')
    expect(skipped).toContain('skipped')

    const failed = buildMarkdownReport(
      { ...baseResult, status: 'failed', findings: [], model_status: 'failed' },
      'Unified diff',
    )
    expect(failed).toContain('status `failed`')
  })

  it('guards against malformed findings, unknown severities, and non-array warnings', () => {
    const malformed = {
      ...baseResult,
      warnings: 'single string warning',
      findings: [
        null,
        'not an object',
        {
          severity: undefined,
          title: undefined,
          file: 123,
          line: '42',
          evidence: { nested: true },
        },
        {
          severity: 'urgent',
          title: '   ',
          file: 'src/worker.go',
          line: 12,
          evidence: '  ',
        },
        {
          severity: 'HIGH',
          title: '  Unescaped query  ',
          file: '  src/db.go  ',
          line: 7.9,
          evidence: 'db.Exec(q)',
          citation_verified: true,
        },
      ],
    } as unknown as WorkspaceReviewResult

    const report = buildMarkdownReport(malformed, '   ')
    expect(report).toContain('- Source: Workspace input')
    expect(report).toContain('- Total findings: 3')
    expect(report).toContain('critical 0, high 1, medium 0, low 0, info 0, unknown 2')
    expect(report).not.toContain('## Warnings')
    expect(report).toContain('### 1. [HIGH] Unescaped query')
    expect(report).toContain('- Location: src/db.go:7')
    expect(report).toContain('- Citation: verified')
    expect(report).toContain('### 2. [UNKNOWN] Untitled finding')
    expect(report).toContain('- Severity: unknown')
    expect(report).toContain('- Location: Location not reported')
    expect(report).toContain('### 3. [URGENT] Untitled finding')
    expect(report).toContain('- Severity: urgent')
    expect(report).toContain('- Location: src/worker.go:12')

    const mixedWarningsReport = buildMarkdownReport(
      {
        ...baseResult,
        findings: [],
        warnings: ['First warning', 42, null, '   ', 'Second warning'] as unknown as readonly string[],
      },
      'snippet.go',
    )
    expect(mixedWarningsReport).toContain('## Warnings')
    expect(mixedWarningsReport).toContain('- First warning\n- Second warning')
    expect(mixedWarningsReport).not.toContain('42')
  })
})

describe('malformed payload guards and normalization', () => {
  it('buildFixPrompt falls back safely when title, severity, file, line, or evidence are missing or non-string', () => {
    const prompt = buildFixPrompt(
      {
        severity: null,
        title: 42,
        file: { path: 'a.go' },
        line: Number.NaN,
        evidence: 99,
      } as unknown as WorkspaceFinding,
      'fallback.go',
    )
    expect(prompt).toContain('- Severity: unknown')
    expect(prompt).toContain('- Location: fallback.go')
    expect(prompt).toContain('- Finding: Untitled finding')
    expect(prompt).not.toContain('Quoted evidence:')

    const noFilePrompt = buildFixPrompt({
      severity: 'custom',
      title: '   ',
      line: -3,
    } as unknown as WorkspaceFinding)
    expect(noFilePrompt).toContain('- Severity: custom')
    expect(noFilePrompt).toContain('- Location: Location not reported')
    expect(noFilePrompt).toContain('- Finding: Untitled finding')
  })

  it('safeSeverityLabel and sanitizeWarnings normalize unexpected runtime values', () => {
    expect(safeSeverityLabel(' HIGH ')).toBe('high')
    expect(safeSeverityLabel('urgent')).toBe('urgent')
    expect(safeSeverityLabel('')).toBe('unknown')
    expect(safeSeverityLabel(undefined)).toBe('unknown')
    expect(safeSeverityLabel(123)).toBe('unknown')

    expect(sanitizeWarnings('not an array')).toBeUndefined()
    expect(sanitizeWarnings([])).toBeUndefined()
    expect(sanitizeWarnings([123, null, '   '])).toBeUndefined()
    expect(sanitizeWarnings(['  warn A  ', 0, false, 'warn B'])).toEqual(['warn A', 'warn B'])
  })

  it('assertOpenReviewResult normalizes malformed payloads without fabricating findings', () => {
    expect(() => assertOpenReviewResult(null)).toThrow('unexpected response')
    expect(() => assertOpenReviewResult([])).toThrow('unexpected response')
    expect(() => assertOpenReviewResult({ job_id: '   ', status: 'completed' })).toThrow('incomplete response')

    const defaulted = assertOpenReviewResult({
      job_id: ' open-1 ',
      status: 'completed',
      findings: 'invalid',
      warnings: 'string-warning',
      files_reviewed: '2',
      truncated: 'yes',
    })
    expect(defaulted.job_id).toBe('open-1')
    expect(defaulted.findings).toEqual([])
    expect(defaulted.warnings).toBeUndefined()
    expect(defaulted.files_reviewed).toBe(0)
    expect(defaulted.truncated).toBe(false)

    const sanitized = assertOpenReviewResult({
      job_id: 'open-2',
      status: 'completed',
      files_reviewed: 2.8,
      truncated: true,
      warnings: ['keep', 123, null, ''],
      coverage: {
        chunks_total: 1,
        chunks_reviewed: 1,
        chunks_failed: 0,
        files_total: 1,
        files_reviewed: 1,
        complete: true,
        failed_chunks: 'not-an-array',
      },
      findings: [
        null,
        'bad-entry',
        {
          severity: 'CRITICAL',
          title: '  Real finding  ',
          file: '  src/a.go  ',
          line: 14.7,
          evidence: '  badCall()  ',
          citation_verified: true,
        },
        {
          severity: 99,
          title: { text: 'bad' },
          file: 10,
          line: '5',
          evidence: false,
        },
      ],
    })
    expect(sanitized.files_reviewed).toBe(2)
    expect(sanitized.warnings).toEqual(['keep'])
    expect(sanitized.coverage?.failed_chunks).toEqual([])
    expect(sanitized.findings).toEqual([
      {
        severity: 'critical',
        title: 'Real finding',
        file: 'src/a.go',
        line: 14,
        evidence: '  badCall()  ',
        citation_verified: true,
      },
      {
        severity: 'unknown',
        title: 'Untitled finding',
      },
    ])
  })

  it('sorts and counts malformed or unknown-severity findings safely', () => {
    const mixed = [
      { severity: 'urgent', title: 'Urgent item' },
      { severity: undefined, title: 'Missing severity' },
      { severity: 'HIGH', title: 'High item' },
    ] as unknown as readonly WorkspaceFinding[]
    expect(countFindingsBySeverity(mixed)).toEqual({
      critical: 0,
      high: 1,
      medium: 0,
      low: 0,
      info: 0,
    })
    expect(sortFindingsBySeverity(mixed).map((item) => item.title)).toEqual([
      'High item',
      'Urgent item',
      'Missing severity',
    ])
    expect(filterFindingsBySeverity(mixed, 'high').map((item) => item.title)).toEqual(['High item'])
  })
})

describe('countLines', () => {
  it('counts LF, CRLF as one line break, and lone CR as one line break', () => {
    expect(countLines('')).toBe(1)
    expect(countLines('single line')).toBe(1)
    expect(countLines('a\nb\nc')).toBe(3)
    expect(countLines('a\nb\n')).toBe(3)
    expect(countLines('a\r\nb\r\nc')).toBe(3)
    expect(countLines('a\rb\rc')).toBe(3)
    expect(countLines('a\r')).toBe(2)
    expect(countLines('a\r\nb\rc\nd\r\r\ne')).toBe(6)
    expect(lineRangeForLine('a\r\nb\rc\nd\r\r\ne', 6)).toEqual({ start: 11, end: 12, line: 6 })
  })
})
