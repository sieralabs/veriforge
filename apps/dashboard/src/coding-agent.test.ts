import { describe, expect, it } from 'vitest'
import {
  applyWrites,
  buildTurnRequest,
  codingErrorMessage,
  decodeCodingFileBytes,
  defaultRunSelection,
  diffLineCounts,
  isSecretLikePath,
  MAX_CODING_FILES,
  parseRunResult,
  parseTurnJob,
  validateCodingPath,
  validateCodingProject,
  type CodingFile,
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
    expect(diffLineCounts('', 'a\nb')).toEqual({ added: 2, removed: 0 })
    expect(diffLineCounts('a\nb', '')).toEqual({ added: 0, removed: 2 })
    expect(diffLineCounts('a\nb\nc', 'a\nx\ny\nc')).toEqual({ added: 2, removed: 1 })
    expect(diffLineCounts('same\nline', 'same\nline')).toEqual({ added: 0, removed: 0 })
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
    expect(() =>
      parseTurnJob({
        job_id: 'code-1',
        status: 'completed',
        reply: 'Done',
        plan: ['Step'],
        discovered_files: [],
        files: [{ path: '.env', content: 'SECRET=1', action: 'create' }],
        run: null,
      }),
    ).toThrow()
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
