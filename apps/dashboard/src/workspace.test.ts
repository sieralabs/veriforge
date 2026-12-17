import { describe, expect, it } from 'vitest'
import type { OpenReviewCoverage, OpenReviewFinding, OpenReviewResult } from './open-review'
import {
  assertOpenReviewResult,
  buildFixPrompt,
  buildMarkdownReport,
  codeToUnifiedDiff,
  countFindingsBySeverity,
  countLines,
  decodeUtf8FileBytes,
  filterFindingsBySeverity,
  findDiffLineRange,
  hasBinaryContent,
  isSnapshotCurrent,
  lineRangeForLine,
  looksLikeUnifiedDiff,
  MAX_WORKSPACE_CHARS,
  mountWorkspacePage,
  resolveFindingJumpRange,
  safeSeverityLabel,
  sanitizeWarnings,
  sortFindingsBySeverity,
  unquoteGitPath,
  validateWorkspaceFilename,
  type WorkspaceFinding,
  type WorkspaceReviewResult,
  type WorkspaceSnapshot,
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

  it('matches context lines including blank lines without leading space and never matches deleted lines', () => {
    const matchContext = findDiffLineRange(diff, 'a.go', 1)
    expect(matchContext).toBeDefined()
    expect(diff.slice(matchContext!.start, matchContext!.end)).toBe(' package a')

    const contextAndDeleteDiff = [
      '--- a/ctx.go',
      '+++ b/ctx.go',
      '@@ -1,4 +1,3 @@',
      '-deletedFirst()',
      ' keptFirst()',
      '',
      '+addedThird()',
    ].join('\n')

    const line1 = findDiffLineRange(contextAndDeleteDiff, 'ctx.go', 1)
    expect(line1).toBeDefined()
    expect(contextAndDeleteDiff.slice(line1!.start, line1!.end)).toBe(' keptFirst()')

    const blankLine2 = findDiffLineRange(contextAndDeleteDiff, 'ctx.go', 2)
    expect(blankLine2).toBeDefined()
    expect(contextAndDeleteDiff.slice(blankLine2!.start, blankLine2!.end)).toBe('')

    const line3 = findDiffLineRange(contextAndDeleteDiff, 'ctx.go', 3)
    expect(line3).toBeDefined()
    expect(contextAndDeleteDiff.slice(line3!.start, line3!.end)).toBe('+addedThird()')

    const deleteOnlyDiff = [
      '--- a/del.go',
      '+++ b/del.go',
      '@@ -5,1 +4,0 @@',
      '-removedOnly()',
    ].join('\n')
    expect(findDiffLineRange(deleteOnlyDiff, 'del.go', 4)).toBeUndefined()
    expect(findDiffLineRange(deleteOnlyDiff, 'del.go', 5)).toBeUndefined()

    const deletedFileDiff = [
      'diff --git a/gone.go b/gone.go',
      'deleted file mode 100644',
      '--- a/gone.go',
      '+++ /dev/null',
      '@@ -1,1 +0,0 @@',
      '-gone()',
    ].join('\n')
    expect(findDiffLineRange(deletedFileDiff, 'gone.go', 1)).toBeUndefined()

    expect(findDiffLineRange(diff, 'missing.go', 2)).toBeUndefined()
    expect(findDiffLineRange(diff, 'a.go', undefined)).toBeUndefined()
  })

  it('decodes quoted git paths with spaces and non-ASCII octal escapes to UTF-8', () => {
    expect(unquoteGitPath('"dir with spaces/caf\\303\\251\\t\\042v\\042.go"')).toBe(
      'dir with spaces/café\t"v".go',
    )
    expect(unquoteGitPath('"ok-\\342\\234\\223-\\360\\237\\230\\200.ts"')).toBe('ok-✓-😀.ts')
    expect(unquoteGitPath('plain/path.go')).toBe('plain/path.go')

    const quotedDiff = [
      'diff --git "a/dir with spaces/caf\\303\\251.go" "b/dir with spaces/caf\\303\\251.go"',
      'index 1111111..2222222 100644',
      '--- "a/dir with spaces/caf\\303\\251.go"\t2026-12-16',
      '+++ "b/dir with spaces/caf\\303\\251.go"\t2026-12-16',
      '@@ -1,1 +1,2 @@',
      ' package main',
      '+func greet() {}',
    ].join('\n')

    const ctxRange = findDiffLineRange(quotedDiff, 'dir with spaces/café.go', 1)
    expect(ctxRange).toBeDefined()
    expect(quotedDiff.slice(ctxRange!.start, ctxRange!.end)).toBe(' package main')

    const addRange = findDiffLineRange(quotedDiff, 'dir with spaces/café.go', 2)
    expect(addRange).toBeDefined()
    expect(quotedDiff.slice(addRange!.start, addRange!.end)).toBe('+func greet() {}')
  })

  it('follows server plain-patch and git-patch a/ b/ stripping rules and /dev/null new files', () => {
    const plainLiteralADiff = [
      '--- a/src/main.go',
      '+++ a/src/main.go',
      '@@ -1,1 +1,2 @@',
      ' package main',
      '+func keepLiteralA() {}',
    ].join('\n')
    expect(findDiffLineRange(plainLiteralADiff, 'src/main.go', 2)).toBeUndefined()
    const literalAMatch = findDiffLineRange(plainLiteralADiff, 'a/src/main.go', 2)
    expect(literalAMatch).toBeDefined()
    expect(plainLiteralADiff.slice(literalAMatch!.start, literalAMatch!.end)).toBe('+func keepLiteralA() {}')

    const plainLiteralBDiff = [
      '--- b/example.go',
      '+++ b/example.go',
      '@@ -1,1 +1,2 @@',
      ' package main',
      '+func keepLiteralB() {}',
    ].join('\n')
    expect(findDiffLineRange(plainLiteralBDiff, 'example.go', 2)).toBeUndefined()
    expect(findDiffLineRange(plainLiteralBDiff, 'b/example.go', 2)).toBeDefined()

    const gitStrippedDiff = [
      'diff --git a/src/main.go b/src/main.go',
      '--- a/src/main.go',
      '+++ b/src/main.go',
      '@@ -1,1 +1,2 @@',
      ' package main',
      '+func strippedGit() {}',
    ].join('\n')
    const gitMatch = findDiffLineRange(gitStrippedDiff, 'src/main.go', 2)
    expect(gitMatch).toBeDefined()
    expect(gitStrippedDiff.slice(gitMatch!.start, gitMatch!.end)).toBe('+func strippedGit() {}')

    const plainDevNullDiff = [
      '--- /dev/null',
      '+++ b/src/new.go',
      '@@ -0,0 +1,2 @@',
      '+package main',
      '+func created() {}',
    ].join('\n')
    const newFileMatch = findDiffLineRange(plainDevNullDiff, 'src/new.go', 2)
    expect(newFileMatch).toBeDefined()
    expect(plainDevNullDiff.slice(newFileMatch!.start, newFileMatch!.end)).toBe('+func created() {}')

    const plainDevNullLiteralADiff = [
      '--- /dev/null',
      '+++ a/src/new.go',
      '@@ -0,0 +1,1 @@',
      '+package main',
    ].join('\n')
    expect(findDiffLineRange(plainDevNullLiteralADiff, 'a/src/new.go', 1)).toBeDefined()
    expect(findDiffLineRange(plainDevNullLiteralADiff, 'src/new.go', 1)).toBeUndefined()

    const renameQuotedDiff = [
      'diff --git a/old.go "b/caf\\303\\251.go"',
      'similarity index 90%',
      'rename from old.go',
      'rename to "caf\\303\\251.go"',
      '--- a/old.go',
      '+++ "b/caf\\303\\251.go"',
      '@@ -1,1 +1,1 @@',
      '-old()',
      '+new()',
    ].join('\n')
    const renameMatch = findDiffLineRange(renameQuotedDiff, 'café.go', 1)
    expect(renameMatch).toBeDefined()
    expect(renameQuotedDiff.slice(renameMatch!.start, renameMatch!.end)).toBe('+new()')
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

describe('review snapshot jump guard', () => {
  it('allows jumps only when mode, filename, and text match the submitted snapshot and re-enables on revert', () => {
    const codeSnapshot: WorkspaceSnapshot = {
      mode: 'code',
      filename: 'src/main.go',
      text: 'package main\nfunc risky() {}\n',
    }
    const finding: WorkspaceFinding = {
      severity: 'high',
      file: 'src/main.go',
      line: 2,
      title: 'Risky function',
    }

    expect(isSnapshotCurrent(codeSnapshot, { ...codeSnapshot })).toBe(true)
    const exactRange = resolveFindingJumpRange(codeSnapshot, { ...codeSnapshot }, finding)
    expect(exactRange).toBeDefined()
    expect(codeSnapshot.text.slice(exactRange!.start, exactRange!.end)).toBe('func risky() {}')

    // Editing text disables jumps rather than selecting unrelated lines.
    const editedText: WorkspaceSnapshot = { ...codeSnapshot, text: '// inserted\npackage main\nfunc risky() {}\n' }
    expect(isSnapshotCurrent(codeSnapshot, editedText)).toBe(false)
    expect(resolveFindingJumpRange(codeSnapshot, editedText, finding)).toBeUndefined()

    // Editing filename in code mode disables jumps.
    const editedFilename: WorkspaceSnapshot = { ...codeSnapshot, filename: 'src/other.go' }
    expect(isSnapshotCurrent(codeSnapshot, editedFilename)).toBe(false)
    expect(resolveFindingJumpRange(codeSnapshot, editedFilename, finding)).toBeUndefined()

    // Switching mode disables jumps even if text happens to match.
    const switchedMode: WorkspaceSnapshot = { mode: 'diff', text: codeSnapshot.text }
    expect(isSnapshotCurrent(codeSnapshot, switchedMode)).toBe(false)
    expect(resolveFindingJumpRange(codeSnapshot, switchedMode, finding)).toBeUndefined()

    // Reverting back to the exact submitted state re-enables jumping.
    expect(isSnapshotCurrent(codeSnapshot, { mode: 'code', filename: 'src/main.go', text: codeSnapshot.text })).toBe(
      true,
    )
    expect(
      resolveFindingJumpRange(
        codeSnapshot,
        { mode: 'code', filename: 'src/main.go', text: codeSnapshot.text },
        finding,
      ),
    ).toEqual(exactRange)
  })

  it('tracks diff mode snapshots independently of code filename and blocks stale diff jumps', () => {
    const diffText = [
      '--- a/app.go',
      '+++ b/app.go',
      '@@ -1,1 +1,2 @@',
      ' package app',
      '+func run() {}',
    ].join('\n')
    const diffSnapshot: WorkspaceSnapshot = { mode: 'diff', text: diffText }
    const finding: WorkspaceFinding = { severity: 'medium', file: 'app.go', line: 1, title: 'Context issue' }

    const range = resolveFindingJumpRange(diffSnapshot, { mode: 'diff', filename: 'ignored.go', text: diffText }, finding)
    expect(range).toBeDefined()
    expect(diffText.slice(range!.start, range!.end)).toBe(' package app')

    expect(
      resolveFindingJumpRange(diffSnapshot, { mode: 'diff', text: `${diffText}\n+// edited` }, finding),
    ).toBeUndefined()
  })
})

describe('decodeUtf8FileBytes', () => {
  it('decodes valid ASCII and multibyte UTF-8 without altering bytes', () => {
    const sample = 'package main\n// café 🚀 日本語\n'
    const encoded = new TextEncoder().encode(sample)
    expect(decodeUtf8FileBytes(encoded)).toBe(sample)
    expect(decodeUtf8FileBytes(encoded.buffer)).toBe(sample)
  })

  it('rejects invalid UTF-8 sequences honestly instead of silently replacing bytes', () => {
    expect(() => decodeUtf8FileBytes(new Uint8Array([0xff, 0xfe, 0x61]))).toThrow(
      'not valid UTF-8; convert the file to UTF-8 and retry',
    )
    expect(() => decodeUtf8FileBytes(new Uint8Array([0x80]))).toThrow(
      'not valid UTF-8; convert the file to UTF-8 and retry',
    )
    expect(() => decodeUtf8FileBytes(new Uint8Array([0xc3, 0x28]))).toThrow(
      'not valid UTF-8; convert the file to UTF-8 and retry',
    )
  })

  it('keeps NUL-byte and MAX_WORKSPACE_CHARS guards', () => {
    expect(() => decodeUtf8FileBytes(new Uint8Array([0x61, 0x00, 0x62]))).toThrow('NUL bytes')
    const oversized = new Uint8Array(MAX_WORKSPACE_CHARS + 1).fill(0x61)
    expect(() => decodeUtf8FileBytes(oversized)).toThrow('exceeding')
  })

  it('uses clean human copy without eyebrows, quick-start bloat, or wrong-page OSV disclaimers', async () => {
    const { readFileSync } = await import('node:fs')
    const src = readFileSync(new URL('./workspace.ts', import.meta.url), 'utf8')
    expect(src).toContain('Security checks to run deterministic runtime rules')
    expect(src).not.toContain('Security checks runs deterministic')
    expect(src).not.toContain('VERIFORGE / SECURITY AUDIT')
    expect(src).not.toContain('VERIFORGE / VERIFY CODE')
    expect(src).not.toContain('VERIFORGE / WORKSPACE')
    expect(src).not.toContain('vf-quickstart-grid')
    expect(src).not.toContain('(mode: security)')
    expect(src).not.toContain('api.osv.dev')
  })

  it('preserves or safely restores focus when findingsPanel.replaceChildren() re-renders', async () => {
    type Listener = (evt: { preventDefault: () => void; key?: string; ctrlKey?: boolean; metaKey?: boolean }) => void
    let activeEl: MiniEl | null = null
    class MiniEl {
      readonly tagName: string
      className = ''
      id = ''
      type = ''
      value = ''
      name = ''
      placeholder = ''
      title = ''
      href = ''
      target = ''
      rel = ''
      accept = ''
      rows = 0
      tabIndex = 0
      scrollTop = 0
      selectionStart = 0
      selectionEnd = 0
      spellcheck = false
      readOnly = false
      disabled = false
      hidden = false
      textContent = ''
      dataset: Record<string, string> = {}
      attributes = new Map<string, string>()
      children: MiniEl[] = []
      files: unknown[] = []
      style: Record<string, string> = {}
      private listeners = new Map<string, Set<Listener>>()
      constructor(tag: string) {
        this.tagName = tag.toUpperCase()
      }
      readonly classList = {
        add: (...names: string[]) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          names.forEach((n) => s.add(n))
          this.className = Array.from(s).join(' ')
        },
        remove: (...names: string[]) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          names.forEach((n) => s.delete(n))
          this.className = Array.from(s).join(' ')
        },
        toggle: (name: string, force?: boolean) => {
          const s = new Set(this.className.split(/\s+/).filter(Boolean))
          const next = force !== undefined ? force : !s.has(name)
          if (next) s.add(name)
          else s.delete(name)
          this.className = Array.from(s).join(' ')
          return next
        },
        contains: (name: string) => this.className.split(/\s+/).includes(name),
      }
      setAttribute(name: string, value: string): void {
        this.attributes.set(name, value)
        if (name === 'id') this.id = value
      }
      getAttribute(name: string): string | null {
        return this.attributes.get(name) ?? null
      }
      removeAttribute(name: string): void {
        this.attributes.delete(name)
      }
      append(...nodes: unknown[]): void {
        for (const n of nodes) {
          if (n instanceof MiniEl) this.children.push(n)
        }
      }
      appendChild(node: unknown): unknown {
        if (node instanceof MiniEl) this.children.push(node)
        return node
      }
      replaceChildren(...nodes: unknown[]): void {
        this.children = []
        this.append(...nodes)
      }
      contains(target: unknown): boolean {
        if (target === this) return true
        return this.children.some((c) => c.contains(target))
      }
      focus(): void {
        activeEl = this
      }
      addEventListener(type: string, fn: Listener): void {
        let bucket = this.listeners.get(type)
        if (!bucket) {
          bucket = new Set()
          this.listeners.set(type, bucket)
        }
        bucket.add(fn)
      }
      click(): void {
        const evt = { preventDefault() {} }
        for (const fn of this.listeners.get('click') ?? []) fn(evt)
      }
      findAll(pred: (el: MiniEl) => boolean): MiniEl[] {
        const out: MiniEl[] = []
        const walk = (node: MiniEl): void => {
          if (pred(node)) out.push(node)
          for (const child of node.children) walk(child)
        }
        walk(this)
        return out
      }
    }

    const origDocument = globalThis.document
    const origWindow = globalThis.window
    const head = new MiniEl('head')
    const body = new MiniEl('body')
    const root = new MiniEl('div')
    ;(globalThis as unknown as { document: unknown }).document = {
      head,
      body,
      get activeElement() {
        return activeEl
      },
      getElementById: (id: string) => head.findAll((el) => el.id === id)[0] ?? null,
      createElement: (tag: string) => new MiniEl(tag),
      createTextNode: (text: string) => ({ textContent: text }),
    }
    ;(globalThis as unknown as { window: unknown }).window = {
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      requestAnimationFrame: (cb: () => void) => {
        cb()
        return 1
      },
      getComputedStyle: () => ({ lineHeight: '20px', paddingTop: '8px' }),
      addEventListener: () => {},
      removeEventListener: () => {},
    }

    try {
      const cleanup = mountWorkspacePage(root as unknown as HTMLElement, { focus: 'secure' })
      const textarea = root.findAll((el) => el.tagName === 'TEXTAREA')[0]!
      const filenameInput = root.findAll((el) => el.tagName === 'INPUT' && el.type === 'text')[0]!
      filenameInput.value = 'handler.js'
      textarea.value = 'const { execSync } = require("child_process");\nexecSync("ls " + userInput);\n'

      const runSecBtn = root.findAll(
        (el) => el.tagName === 'BUTTON' && el.textContent === 'Security checks',
      )[0]!
      runSecBtn.click()
      await new Promise((r) => setTimeout(r, 25))

      const findingsPanel = root.findAll((el) => el.classList.contains('workspace-findings-panel'))[0]!
      const downloadBtnBefore = findingsPanel.findAll(
        (el) => el.dataset.focusKey === 'workspace-download-report',
      )[0]!
      expect(downloadBtnBefore).toBeDefined()

      // 1. Focus a control that persists across renderWorkspaceView (Download report button during in-flight review)
      const origFetch = globalThis.fetch
      let resolveReviewSubmit: ((res: Response) => void) | null = null
      ;(globalThis as unknown as { fetch: typeof fetch }).fetch = async () =>
        new Promise<Response>((resolve) => {
          resolveReviewSubmit = resolve
        })
      try {
        const runReviewBtn = root.findAll(
          (el) => el.tagName === 'BUTTON' && el.classList.contains('primary-button'),
        )[0]!
        runReviewBtn.click()
        await new Promise((r) => setTimeout(r, 25))

        // Security checks finished while review is still running -> both Stop waiting & Download report exist
        const downloadDuringReview = findingsPanel.findAll(
          (el) => el.dataset.focusKey === 'workspace-download-report',
        )[0]!
        expect(downloadDuringReview).toBeDefined()
        downloadDuringReview.focus()
        expect(activeEl).toBe(downloadDuringReview)

        // Complete the review -> triggers renderWorkspaceView -> download button recreated & focus preserved!
        ;(resolveReviewSubmit as ((res: Response) => void) | null)?.(
          new Response(
            JSON.stringify({
              job_id: 'job_focus_1',
              status: 'completed',
              files_reviewed: 1,
              truncated: false,
              model_status: 'reviewed',
              findings: [],
            }),
            { status: 200, headers: { 'Content-Type': 'application/json' } },
          ),
        )
        await new Promise((r) => setTimeout(r, 25))

        const downloadAfterReview = findingsPanel.findAll(
          (el) => el.dataset.focusKey === 'workspace-download-report',
        )[0]!
        expect(downloadAfterReview).toBeDefined()
        expect(downloadAfterReview).not.toBe(downloadDuringReview)
        expect(activeEl).toBe(downloadAfterReview)

        // 2. Start another review, focus Stop waiting, and click it -> Stop waiting disappears,
        // focus falls back safely to findingsPanel with tabindex=-1
        runReviewBtn.click()
        await new Promise((r) => setTimeout(r, 25))
        const stopBtn = findingsPanel.findAll(
          (el) => el.dataset.focusKey === 'workspace-stop-waiting',
        )[0]!
        expect(stopBtn).toBeDefined()
        stopBtn.focus()
        expect(activeEl).toBe(stopBtn)
        stopBtn.click()
        expect(activeEl).toBe(findingsPanel)
        expect(findingsPanel.getAttribute('tabindex')).toBe('-1')
      } finally {
        ;(globalThis as unknown as { fetch: typeof fetch }).fetch = origFetch
      }

      cleanup()

      // Verify /verify omits OSV security disclaimer, eyebrows, and quick-start cards
      const verifyCleanup = mountWorkspacePage(root as unknown as HTMLElement, { focus: 'verify' })
      const verifyText = root.findAll(() => true).map((el) => el.textContent).join(' ')
      expect(verifyText).toContain('Verify Code')
      expect(verifyText).not.toContain('OSV.dev')
      expect(verifyText).not.toContain('VERIFORGE /')
      expect(root.findAll((el) => el.classList.contains('vf-quickstart-card'))).toHaveLength(0)
      verifyCleanup()

      // Verify /workspace Coding Agent sanitizes infra jargon and removes quick-start cards
      const agentCleanup = mountWorkspacePage(root as unknown as HTMLElement, { focus: 'all' })
      const agentText = root.findAll(() => true).map((el) => el.textContent).join(' ')
      expect(agentText).toContain('Coding Agent')
      expect(agentText).toContain('Isolated Sandbox')
      expect(agentText).not.toContain('/v1/open/coding/turns')
      expect(agentText).not.toContain('browser memory')
      expect(agentText).not.toContain('E2B')
      expect(root.findAll((el) => el.classList.contains('vf-quickstart-card'))).toHaveLength(0)
      agentCleanup()
    } finally {
      ;(globalThis as unknown as { document: unknown }).document = origDocument
      ;(globalThis as unknown as { window: unknown }).window = origWindow
    }
  })
})
