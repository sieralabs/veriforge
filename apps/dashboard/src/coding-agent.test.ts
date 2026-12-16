import { describe, expect, it } from 'vitest'
import {
  applyWrites,
  buildTurnRequest,
  buildWritePreviewItems,
  captureComposerDraftOnSubmit,
  captureWriteBaselines,
  codingErrorMessage,
  decodeCodingFileBytes,
  defaultRunSelection,
  diffLineCounts,
  evaluateCodingActionState,
  isSecretLikePath,
  MAX_CODING_FILE_CHARS,
  MAX_CODING_FILES,
  mergeImportedFiles,
  parseRunResult,
  parseTurnJob,
  planWriteApplication,
  resolveComposerDraftAfterTurn,
  selectSandboxEntrypoint,
  validateCodingPath,
  validateCodingProject,
  type CodingFile,
  type CodingFileWrite,
} from './coding-agent'

describe('validateCodingPath and secret-filename policy', () => {
  it('accepts valid relative paths including .env.example', () => {
    expect(validateCodingPath('main.py')).toBe('main.py')
    expect(validateCodingPath('  src/app/index.js  ')).toBe('src/app/index.js')
    expect(validateCodingPath('.env.example')).toBe('.env.example')
    expect(validateCodingPath('config/.env.example')).toBe('config/.env.example')
  })

  it('rejects traversal, absolute, control chars, and secret-looking basenames', () => {
    for (const bad of [
      '',
      '../escape.py',
      'a/../b.py',
      '/etc/passwd',
      './main.py',
      'src/',
      'src\\main.py',
      'bad name.py',
      'a\nb.py',
      '.env',
      '.env.local',
      'certs/server.pem',
      'keys/private.key',
      'keys/cert.p12',
      'ssh/id_rsa',
      'ssh/id_ed25519',
      'credentials.json',
      'app/my_secret.py',
    ]) {
      expect(() => validateCodingPath(bad), `expected ${bad} to fail`).toThrow()
    }
    expect(isSecretLikePath('.env.example')).toBe(false)
    expect(isSecretLikePath('.env.production')).toBe(true)
  })
})

describe('validateCodingProject and decodeCodingFileBytes', () => {
  it('enforces file count, per-file, total char, duplicate, and NUL caps', () => {
    validateCodingProject([{ path: 'main.py', content: 'print(1)\n' }])

    expect(() =>
      validateCodingProject([
        { path: 'a.py', content: '1' },
        { path: 'a.py', content: '2' },
      ]),
    ).toThrow(/Duplicate/)

    expect(() =>
      validateCodingProject([{ path: 'a.py', content: 'abc\0def' }]),
    ).toThrow(/NUL/)

    expect(() =>
      validateCodingProject(
        Array.from({ length: MAX_CODING_FILES + 1 }, (_, i) => ({
          path: `f${i}.py`,
          content: 'x',
        })),
      ),
    ).toThrow(/at most 50/)

    expect(() =>
      validateCodingProject([
        { path: 'a.py', content: 'a'.repeat(100_000) },
        { path: 'b.py', content: 'b'.repeat(100_000) },
        { path: 'c.py', content: 'c'.repeat(100_000) },
        { path: 'd.py', content: 'd'.repeat(100_000) },
        { path: 'e.py', content: 'e' },
      ]),
    ).toThrow(/400,000/)
  })

  it('decodes valid UTF-8 and rejects invalid UTF-8 or NUL bytes', () => {
    const ok = new TextEncoder().encode('hello\n')
    expect(decodeCodingFileBytes(ok)).toBe('hello\n')
    expect(() => decodeCodingFileBytes(new Uint8Array([0xff, 0xfe]))).toThrow(/UTF-8/)
    expect(() => decodeCodingFileBytes(new Uint8Array([0x61, 0x00, 0x62]))).toThrow(/NUL/)
  })
})

describe('applyWrites and diffLineCounts', () => {
  it('creates new files and updates existing ones in stable order', () => {
    const initial: CodingFile[] = [
      { path: 'main.py', content: 'print("old")\n' },
      { path: 'README.md', content: '# Demo\n' },
    ]
    const updated = applyWrites(initial, [
      { path: 'main.py', content: 'print("new")\n', action: 'update' },
      { path: 'helper.py', content: 'def x():\n    return 1\n', action: 'create' },
    ])
    expect(updated).toEqual([
      { path: 'main.py', content: 'print("new")\n' },
      { path: 'README.md', content: '# Demo\n' },
      { path: 'helper.py', content: 'def x():\n    return 1\n' },
    ])
  })

  it('computes accurate added and removed line counts', () => {
    expect(diffLineCounts('', '')).toEqual({ added: 0, removed: 0 })
    expect(diffLineCounts('', 'a\nb')).toEqual({ added: 2, removed: 0 })
    expect(diffLineCounts('a\nb', '')).toEqual({ added: 0, removed: 2 })
    expect(diffLineCounts('a\nb\nc', 'a\nx\ny\nc')).toEqual({ added: 2, removed: 1 })
    expect(diffLineCounts('same\nline', 'same\nline')).toEqual({ added: 0, removed: 0 })
  })

  it('normalizes a single trailing newline as a line terminator without counting an extra empty line', () => {
    expect(diffLineCounts('', 'a\n')).toEqual({ added: 1, removed: 0 })
    expect(diffLineCounts('a\n', '')).toEqual({ added: 0, removed: 1 })
    expect(diffLineCounts('a', 'a\n')).toEqual({ added: 0, removed: 0 })
    expect(diffLineCounts('a\n', 'a')).toEqual({ added: 0, removed: 0 })
    expect(diffLineCounts('a\nb\n', 'a\nb')).toEqual({ added: 0, removed: 0 })
    expect(diffLineCounts('a\nb\r\n', 'a\nb\n')).toEqual({ added: 0, removed: 0 })
    expect(diffLineCounts('a\nb\n', 'a\nx\ny\n')).toEqual({ added: 2, removed: 1 })
    expect(diffLineCounts('a\nb', 'a\nx\ny\n')).toEqual({ added: 2, removed: 1 })
    expect(diffLineCounts('a\nb\n', 'a\nx\ny')).toEqual({ added: 2, removed: 1 })
    // A second trailing newline represents an actual trailing blank line.
    expect(diffLineCounts('a\n', 'a\n\n')).toEqual({ added: 1, removed: 0 })
    expect(diffLineCounts('', '\n')).toEqual({ added: 1, removed: 0 })
  })
})

describe('buildTurnRequest, parseTurnJob, parseRunResult, and helpers', () => {
  it('builds a validated turn request and rejects empty messages', () => {
    const req = buildTurnRequest(
      'Add a test',
      [{ path: 'main.py', content: 'print(1)\n' }],
      [{ role: 'user', content: 'Initial' }],
    )
    expect(req.message).toBe('Add a test')
    expect(req.files).toHaveLength(1)
    expect(req.history).toHaveLength(1)

    expect(() => buildTurnRequest('   ', [], [])).toThrow()
  })

  it('parses valid queued, completed, and failed turn payloads and rejects malformed ones', () => {
    expect(parseTurnJob({ job_id: 'code-1234', status: 'queued' })).toEqual({
      job_id: 'code-1234',
      status: 'queued',
    })

    const completed = parseTurnJob({
      job_id: 'code-1234',
      status: 'completed',
      reply: 'Updated main.py.',
      plan: ['Edit main.py'],
      discovered_files: [{ path: 'main.py', score: 10, reason: 'path match: main' }],
      files: [{ path: 'main.py', content: 'print(2)\n', action: 'update' }],
      run: { language: 'python', entrypoint: 'main.py' },
      model: 'muse-ember-1.1',
      model_status: 'completed',
    })
    expect(completed.status).toBe('completed')
    expect(completed.run).toEqual({ language: 'python', entrypoint: 'main.py' })

    const failed = parseTurnJob({
      job_id: 'code-1234',
      status: 'failed',
      error: { code: 'model_unavailable', message: 'No model configured' },
    })
    expect(failed.error?.code).toBe('model_unavailable')

    // Reject malformed payloads
    expect(() => parseTurnJob(null)).toThrow()
    expect(() => parseTurnJob({ job_id: 'code-1', status: 'weird' })).toThrow()
    expect(() =>
      parseTurnJob({
        job_id: 'code-1',
        status: 'completed',
        reply: '',
        plan: ['Step'],
        discovered_files: [],
        files: [],
        run: null,
      }),
    ).toThrow()
    for (const badWritePath of [
      '.env',
      '../escape.py',
      '/etc/passwd',
      'keys/server.pem',
      'app/my_secret.py',
      'src\\main.py',
    ]) {
      expect(
        () =>
          parseTurnJob({
            job_id: 'code-1',
            status: 'completed',
            reply: 'Done',
            plan: ['Step'],
            discovered_files: [],
            files: [{ path: badWritePath, content: 'x = 1', action: 'create' }],
            run: null,
          }),
        `expected parseTurnJob to reject ${badWritePath}`,
      ).toThrow()
    }
    const padded = parseTurnJob({
      job_id: 'code-1',
      status: 'completed',
      reply: 'Done',
      plan: ['Step'],
      discovered_files: [],
      files: [{ path: '  main.py  ', content: 'print(2)\n', action: 'update' }],
      run: null,
    })
    expect(padded.files).toEqual([{ path: 'main.py', content: 'print(2)\n', action: 'update' }])
    expect(() =>
      parseTurnJob({
        job_id: 'code-1',
        status: 'completed',
        reply: 'Done',
        plan: ['Step'],
        discovered_files: [],
        files: [],
        run: { language: 'node', entrypoint: 'main.py' },
      }),
    ).toThrow()
  })

  it('parses valid sandbox run results and rejects malformed ones', () => {
    const ok = parseRunResult({
      exit_code: 0,
      stdout: 'hi\n',
      stderr: '',
      duration_ms: 42,
      timed_out: false,
      truncated: false,
    })
    expect(ok.exit_code).toBe(0)
    expect(ok.stdout).toBe('hi\n')

    const timedOut = parseRunResult({
      exit_code: null,
      stdout: '',
      stderr: '',
      duration_ms: 10000,
      timed_out: true,
      truncated: false,
    })
    expect(timedOut.timed_out).toBe(true)

    expect(() => parseRunResult({ exit_code: '0', stdout: '', stderr: '' })).toThrow()
  })

  it('formats honest HTTP errors and defaults sandbox selection', () => {
    expect(codingErrorMessage(429, undefined, '60')).toContain('60 seconds')
    expect(
      codingErrorMessage(503, { error: { code: 'sandbox_unavailable', message: 'Sandbox offline' } }, null),
    ).toBe('Sandbox offline')

    const files: CodingFile[] = [
      { path: 'README.md', content: '# Hi' },
      { path: 'app.js', content: 'console.log(1)\n' },
      { path: 'main.py', content: 'print(1)\n' },
    ]
    expect(defaultRunSelection(files, { language: 'python', entrypoint: 'main.py' })).toEqual({
      language: 'python',
      entrypoint: 'main.py',
    })
    expect(defaultRunSelection(files, null)).toEqual({
      language: 'node',
      entrypoint: 'app.js',
    })
  })
})

describe('captureWriteBaselines and planWriteApplication (conflict-safe write apply)', () => {
  it('applies conflict-free creates and updates atomically when current files match baselines', () => {
    const initial: CodingFile[] = [
      { path: 'main.py', content: 'print("v1")\n' },
      { path: 'README.md', content: '# App\n' },
    ]
    const writes: CodingFileWrite[] = [
      { path: 'main.py', content: 'print("v2")\n', action: 'update' },
      { path: 'utils.py', content: 'def ok(): return True\n', action: 'create' },
    ]
    const baselines = captureWriteBaselines(initial, writes)
    expect(baselines).toEqual([
      { path: 'main.py', existed: true, content: 'print("v1")\n' },
      { path: 'utils.py', existed: false, content: null },
    ])

    const plan = planWriteApplication(initial, writes, baselines)
    expect(plan.ok).toBe(true)
    if (plan.ok) {
      expect(plan.appliedPaths).toEqual(['main.py', 'utils.py'])
      expect(plan.nextFiles).toEqual([
        { path: 'main.py', content: 'print("v2")\n' },
        { path: 'README.md', content: '# App\n' },
        { path: 'utils.py', content: 'def ok(): return True\n' },
      ])
    }
  })

  it('blocks all writes atomically when an update target was edited after proposal capture', () => {
    const submitted: CodingFile[] = [{ path: 'main.py', content: 'print("v1")\n' }]
    const writes: CodingFileWrite[] = [
      { path: 'main.py', content: 'print("agent")\n', action: 'update' },
      { path: 'helper.py', content: 'x = 1\n', action: 'create' },
    ]
    const baselines = captureWriteBaselines(submitted, writes)

    const userEdited: CodingFile[] = [{ path: 'main.py', content: 'print("user newer edit")\n' }]
    const plan = planWriteApplication(userEdited, writes, baselines)
    expect(plan.ok).toBe(false)
    if (!plan.ok) {
      expect(plan.nextFiles).toBe(userEdited)
      expect(plan.appliedPaths).toEqual([])
      expect(plan.conflicts).toEqual([{ path: 'main.py', action: 'update', reason: 'target_modified' }])
      expect(plan.message).toContain('main.py')
      expect(plan.message).toContain('modified')
    }

    // Reverting main.py back to baseline allows Apply to succeed cleanly.
    const revertedPlan = planWriteApplication(submitted, writes, baselines)
    expect(revertedPlan.ok).toBe(true)
  })

  it('blocks when an update target was deleted or a create target already exists, listing all conflicts', () => {
    const submitted: CodingFile[] = [
      { path: 'a.py', content: 'a = 1\n' },
      { path: 'b.py', content: 'b = 1\n' },
    ]
    const writes: CodingFileWrite[] = [
      { path: 'a.py', content: 'a = 2\n', action: 'update' },
      { path: 'b.py', content: 'b = 2\n', action: 'update' },
      { path: 'new.py', content: 'n = 1\n', action: 'create' },
    ]
    const baselines = captureWriteBaselines(submitted, writes)

    // User deleted a.py, edited b.py, and created new.py before clicking Apply.
    const current: CodingFile[] = [
      { path: 'b.py', content: 'b = 99\n' },
      { path: 'new.py', content: 'user_new = True\n' },
    ]
    const plan = planWriteApplication(current, writes, baselines)
    expect(plan.ok).toBe(false)
    if (!plan.ok) {
      expect(plan.conflicts).toEqual([
        { path: 'a.py', action: 'update', reason: 'target_deleted' },
        { path: 'b.py', action: 'update', reason: 'target_modified' },
        { path: 'new.py', action: 'create', reason: 'target_already_exists' },
      ])
      expect(plan.message).toContain('a.py')
      expect(plan.message).toContain('b.py')
      expect(plan.message).toContain('new.py')
      expect(plan.nextFiles).toEqual(current)
    }
  })

  it('fails closed when an update target is missing from baselines or did not exist at capture time', () => {
    const current: CodingFile[] = [{ path: 'main.py', content: 'print(1)\n' }]
    const missingBaselinePlan = planWriteApplication(
      current,
      [{ path: 'main.py', content: 'print(2)\n', action: 'update' }],
      [],
    )
    expect(missingBaselinePlan.ok).toBe(false)
    if (!missingBaselinePlan.ok) {
      expect(missingBaselinePlan.conflicts).toEqual([
        { path: 'main.py', action: 'update', reason: 'target_modified' },
      ])
    }

    const nonexistentUpdatePlan = planWriteApplication(
      [],
      [{ path: 'ghost.py', content: 'x = 1\n', action: 'update' }],
      [{ path: 'ghost.py', existed: false, content: null }],
    )
    expect(nonexistentUpdatePlan.ok).toBe(false)
    if (!nonexistentUpdatePlan.ok) {
      expect(nonexistentUpdatePlan.conflicts).toEqual([
        { path: 'ghost.py', action: 'update', reason: 'target_missing' },
      ])
    }

    expect(planWriteApplication(current, [], []).ok).toBe(true)
  })

  it('looks up baselines in render preview using validated paths rather than raw write.path', () => {
    const baselineFiles: CodingFile[] = [{ path: 'main.py', content: 'print(1)\nprint(2)\n' }]
    const writes: CodingFileWrite[] = [{ path: '  main.py  ', content: 'print(1)\nprint(3)\n', action: 'update' }]
    const previews = buildWritePreviewItems(baselineFiles, writes)
    expect(previews).toEqual([
      {
        path: 'main.py',
        action: 'update',
        content: 'print(1)\nprint(3)\n',
        beforeText: 'print(1)\nprint(2)\n',
        counts: { added: 1, removed: 1 },
      },
    ])
  })
})

describe('mergeImportedFiles (duplicate-safe multi-file import)', () => {
  it('never overwrites existing project files or earlier files in the same import batch', () => {
    const existing: CodingFile[] = [{ path: 'main.py', content: 'print("keep existing")\n' }]
    const result = mergeImportedFiles(existing, [
      { path: 'main.py', content: 'print("overwrite attempt")\n' },
      { path: 'helper.py', content: 'def v1(): pass\n' },
      { path: '  helper.py  ', content: 'def v2(): pass\n' },
      { path: 'utils.py', content: 'x = 42\n' },
    ])

    expect(result.files).toEqual([
      { path: 'main.py', content: 'print("keep existing")\n' },
      { path: 'helper.py', content: 'def v1(): pass\n' },
      { path: 'utils.py', content: 'x = 42\n' },
    ])
    expect(result.addedPaths).toEqual(['helper.py', 'utils.py'])
    expect(result.skippedDuplicates).toEqual(['main.py', 'helper.py'])
    expect(result.errors).toHaveLength(2)
    expect(result.errors[0]).toContain('main.py')
    expect(result.errors[1]).toContain('helper.py')
  })

  it('leaves existing project untouched when all incoming files collide', () => {
    const existing: CodingFile[] = [{ path: 'app.js', content: 'console.log("orig")\n' }]
    const result = mergeImportedFiles(existing, [{ path: 'app.js', content: 'console.log("new")\n' }])
    expect(result.files).toEqual(existing)
    expect(result.addedPaths).toEqual([])
    expect(result.skippedDuplicates).toEqual(['app.js'])
    expect(result.errors).toHaveLength(1)
  })

  it('rolls back invalid or limit-exceeding imports individually while keeping valid files', () => {
    const existing: CodingFile[] = [{ path: 'base.py', content: 'a'.repeat(MAX_CODING_FILE_CHARS) }]
    const result = mergeImportedFiles(existing, [
      { path: '.env', content: 'SECRET=1' },
      { path: 'good.py', content: 'print("ok")\n' },
      { path: 'huge.py', content: 'x'.repeat(MAX_CODING_FILE_CHARS + 1) },
      { path: 'nul.py', content: 'a\0b' },
      { path: 'also_good.py', content: 'print("still ok")\n' },
    ])

    expect(result.addedPaths).toEqual(['good.py', 'also_good.py'])
    expect(result.skippedDuplicates).toEqual([])
    expect(result.files.map((f) => f.path)).toEqual(['base.py', 'good.py', 'also_good.py'])
    expect(result.errors).toHaveLength(3)
    expect(result.errors.some((e) => e.includes('secret-filename'))).toBe(true)
    expect(result.errors.some((e) => e.includes('100,000'))).toBe(true)
    expect(result.errors.some((e) => e.includes('NUL'))).toBe(true)

    // Enforces MAX_CODING_FILES without mutating earlier valid files.
    const almostFull: CodingFile[] = Array.from({ length: MAX_CODING_FILES - 1 }, (_, i) => ({
      path: `f${i}.py`,
      content: 'x',
    }))
    const capResult = mergeImportedFiles(almostFull, [
      { path: 'last_ok.py', content: '1' },
      { path: 'too_many.py', content: '2' },
    ])
    expect(capResult.addedPaths).toEqual(['last_ok.py'])
    expect(capResult.files).toHaveLength(MAX_CODING_FILES)
    expect(capResult.errors).toHaveLength(1)
    expect(capResult.errors[0]).toContain(`at most ${MAX_CODING_FILES}`)
  })
})

describe('evaluateCodingActionState (invalid-draft action gating)', () => {
  it('enables send, sandbox run, and write apply when draft is valid and idle', () => {
    expect(
      evaluateCodingActionState({
        turnRunning: false,
        sandboxRunning: false,
        hasRunnableEntrypoint: true,
        invalidDraftPath: null,
        invalidDraftReason: null,
      }),
    ).toEqual({
      canSendTurn: true,
      canRunSandbox: true,
      canApplyWrites: true,
      blockedReason: null,
    })
  })

  it('disables send, run, and write apply with an honest notice while editor draft is invalid', () => {
    const state = evaluateCodingActionState({
      turnRunning: false,
      sandboxRunning: false,
      hasRunnableEntrypoint: true,
      invalidDraftPath: 'main.py',
      invalidDraftReason: 'File "main.py" exceeds the 100,000-character limit.',
    })
    expect(state.canSendTurn).toBe(false)
    expect(state.canRunSandbox).toBe(false)
    expect(state.canApplyWrites).toBe(false)
    expect(state.blockedReason).toContain('main.py')
    expect(state.blockedReason).toContain('100,000')
  })

  it('respects running flags and missing entrypoints independently of invalid drafts', () => {
    const busy = evaluateCodingActionState({
      turnRunning: true,
      sandboxRunning: false,
      hasRunnableEntrypoint: false,
      invalidDraftPath: null,
      invalidDraftReason: '   ',
    })
    expect(busy).toEqual({
      canSendTurn: false,
      canRunSandbox: false,
      canApplyWrites: true,
      blockedReason: null,
    })

    const runningSandbox = evaluateCodingActionState({
      turnRunning: false,
      sandboxRunning: true,
      hasRunnableEntrypoint: true,
      invalidDraftPath: null,
      invalidDraftReason: null,
    })
    expect(runningSandbox.canSendTurn).toBe(true)
    expect(runningSandbox.canRunSandbox).toBe(false)
    expect(runningSandbox.blockedReason).toBeNull()
  })
})

describe('selectSandboxEntrypoint (entrypoint preservation across navigation)', () => {
  const project: CodingFile[] = [
    { path: 'main.py', content: 'print(1)\n' },
    { path: 'test_main.py', content: 'assert True\n' },
    { path: 'app.js', content: 'console.log(1)\n' },
    { path: 'README.md', content: '# Doc\n' },
  ]

  it('preserves the user-selected entrypoint on ordinary refreshes even when a fallback proposal exists', () => {
    const result = selectSandboxEntrypoint({
      files: project,
      currentLanguage: 'python',
      currentEntrypoint: 'test_main.py',
      fallbackProposal: { language: 'python', entrypoint: 'main.py' },
    })
    expect(result).toEqual({
      language: 'python',
      entrypoint: 'test_main.py',
      candidates: ['main.py', 'test_main.py'],
    })

    // Also preserves Node selection across file navigation even if fallback proposal is Python.
    const nodeResult = selectSandboxEntrypoint({
      files: project,
      currentLanguage: 'node',
      currentEntrypoint: 'app.js',
      fallbackProposal: { language: 'python', entrypoint: 'main.py' },
    })
    expect(nodeResult).toEqual({
      language: 'node',
      entrypoint: 'app.js',
      candidates: ['app.js'],
    })
  })

  it('applies an incoming proposal only when explicitly supplied for a new turn or apply', () => {
    const applied = selectSandboxEntrypoint({
      files: project,
      currentLanguage: 'python',
      currentEntrypoint: 'test_main.py',
      incomingProposal: { language: 'node', entrypoint: 'app.js' },
      fallbackProposal: { language: 'node', entrypoint: 'app.js' },
    })
    expect(applied).toEqual({
      language: 'node',
      entrypoint: 'app.js',
      candidates: ['app.js'],
    })

    // Ignores an incoming proposal whose file does not exist yet (e.g. before clicking Apply).
    const pendingCreate = selectSandboxEntrypoint({
      files: project,
      currentLanguage: 'python',
      currentEntrypoint: 'test_main.py',
      incomingProposal: { language: 'python', entrypoint: 'not_applied_yet.py' },
    })
    expect(pendingCreate.language).toBe('python')
    expect(pendingCreate.entrypoint).toBe('test_main.py')
  })

  it('falls back cleanly when the selected file is removed or empty, and respects explicit language switch', () => {
    // Deleted currently selected file -> falls back to valid fallbackProposal.
    const afterDelete = selectSandboxEntrypoint({
      files: [
        { path: 'main.py', content: 'print(1)\n' },
        { path: 'app.js', content: 'console.log(1)\n' },
      ],
      currentLanguage: 'python',
      currentEntrypoint: 'test_main.py',
      fallbackProposal: { language: 'python', entrypoint: 'main.py' },
    })
    expect(afterDelete).toEqual({
      language: 'python',
      entrypoint: 'main.py',
      candidates: ['main.py'],
    })

    // No .py files left and no fallback -> switches to available Node file.
    const crossLangFallback = selectSandboxEntrypoint({
      files: [{ path: 'app.js', content: 'console.log(1)\n' }],
      currentLanguage: 'python',
      currentEntrypoint: '',
      fallbackProposal: null,
    })
    expect(crossLangFallback).toEqual({
      language: 'node',
      entrypoint: 'app.js',
      candidates: ['app.js'],
    })

    // Explicit user switch to Node when only .py files exist stays on Node with empty candidates.
    const explicitLangSwitch = selectSandboxEntrypoint({
      files: [{ path: 'main.py', content: 'print(1)\n' }],
      currentLanguage: 'node',
      currentEntrypoint: 'main.py',
      preserveLanguage: true,
    })
    expect(explicitLangSwitch).toEqual({
      language: 'node',
      entrypoint: '',
      candidates: [],
    })
  })
})

describe('captureComposerDraftOnSubmit and resolveComposerDraftAfterTurn', () => {
  it('clears the composer at submit start and preserves follow-up drafts on turn completion', () => {
    const captured = captureComposerDraftOnSubmit('Fix the parser bug')
    expect(captured).toEqual({
      submittedMessage: 'Fix the parser bug',
      nextDraft: '',
    })

    // Follow-up text typed while the previous turn was running survives completion.
    expect(
      resolveComposerDraftAfterTurn('Now add regression tests', captured.submittedMessage, 'completed'),
    ).toBe('Now add regression tests')

    // Empty composer remains empty on completion.
    expect(resolveComposerDraftAfterTurn('', captured.submittedMessage, 'completed')).toBe('')
  })

  it('restores the submitted draft on failure or stop only if the user has not typed a new draft', () => {
    expect(resolveComposerDraftAfterTurn('', 'Initial prompt', 'failed')).toBe('Initial prompt')
    expect(resolveComposerDraftAfterTurn('   ', 'Initial prompt', 'failed')).toBe('Initial prompt')
    expect(resolveComposerDraftAfterTurn('New follow-up draft', 'Initial prompt', 'failed')).toBe(
      'New follow-up draft',
    )

    expect(resolveComposerDraftAfterTurn('', 'Initial prompt', 'stopped')).toBe('Initial prompt')
    expect(resolveComposerDraftAfterTurn('Typed while waiting', 'Initial prompt', 'stopped')).toBe(
      'Typed while waiting',
    )
  })
})
