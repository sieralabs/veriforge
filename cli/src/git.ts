import { execFile } from "node:child_process";
import { constants as fsConstants } from "node:fs";
import { lstat, mkdtemp, mkdir, open, realpath, rm, writeFile } from "node:fs/promises";
import type { FileHandle } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { promisify } from "node:util";

const execFileP = promisify(execFile);

export const MAX_UNTRACKED_BYTES = 1024 * 1024;
/** Total budget for accumulated untracked diffs; further files are skipped with a note. */
export const MAX_UNTRACKED_TOTAL_BYTES = 4 * 1024 * 1024;
const BINARY_SNIFF_BYTES = 8000;
const GIT_MAX_BUFFER = 64 * 1024 * 1024;
const GIT_TIMEOUT_MS = 120_000;

export class GitError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "GitError";
  }
}

export type DiffMode =
  | { kind: "default" }
  | { kind: "staged" }
  | { kind: "committed"; ref?: string }
  | { kind: "base"; ref: string };

export interface DiffCollection {
  diff: string;
  skippedBinary: number;
  skippedLarge: number;
  skippedSpecial: number;
  skippedUnreadable: number;
  skippedOutsideRepo: number;
  skippedOverBudget: number;
}

/**
 * True when the target's real path (all symlinks resolved, including every
 * parent directory component) stays strictly inside the real toplevel.
 * Both sides are resolved so a repository reached through a symlinked path
 * (e.g. /tmp on macOS) keeps working, while an untracked file whose parent
 * directory is a symlink pointing outside the repository is rejected before it
 * is read or uploaded. O_NOFOLLOW alone only protects the final component.
 */
function isRealPathStrictlyInside(realRoot: string, realTarget: string): boolean {
  const rel = path.relative(realRoot, realTarget);
  return rel.length > 0 && rel !== ".." && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
}

export async function isInsideRealWorkTree(toplevel: string, target: string): Promise<boolean> {
  let realToplevel: string;
  let realTarget: string;
  try {
    [realToplevel, realTarget] = await Promise.all([realpath(toplevel), realpath(target)]);
  } catch {
    return false;
  }
  return isRealPathStrictlyInside(realToplevel, realTarget);
}

async function isInsidePinnedRealWorkTree(pinnedRealToplevel: string, target: string): Promise<boolean> {
  let realTarget: string;
  try {
    realTarget = await realpath(target);
  } catch {
    return false;
  }
  return isRealPathStrictlyInside(pinnedRealToplevel, realTarget);
}

/**
 * Confirms an already-open file handle resolves inside the pinned real toplevel.
 * Resolves the live file descriptor (/proc/self/fd/<fd> on Linux, /dev/fd/<fd>
 * on BSD/macOS) against the canonical root pinned before collection, and fails
 * closed if the descriptor path cannot be resolved rather than falling back to
 * rechecking a swappable pathname.
 */
async function isOpenHandleInsidePinnedWorkTree(pinnedRealToplevel: string, handle: FileHandle): Promise<boolean> {
  let realFile: string | undefined;
  for (const fdPath of [`/proc/self/fd/${handle.fd}`, `/dev/fd/${handle.fd}`]) {
    try {
      realFile = await realpath(fdPath);
      break;
    } catch {
      // Try next descriptor path; fail closed if none resolves.
    }
  }
  if (realFile === undefined) {
    return false;
  }
  return isRealPathStrictlyInside(pinnedRealToplevel, realFile);
}

// Every git invocation forces color off: `color.ui=always` in the user's config
// would otherwise embed ANSI escapes in diff output (even when piped), which the
// server parser rejects. --no-color additionally overrides color.diff=always.
const NO_COLOR_ARGS = ["-c", "color.ui=never"];
// Every tracked diff explicitly forces nonrecursive short submodule summaries so
// inherited git config (e.g. diff.submodule=diff) cannot invoke submodule diff
// helpers or textconv filters inside untrusted repository content.
const SAFE_DIFF_ARGS = ["--no-color", "--no-ext-diff", "--no-textconv", "--submodule=short"];

async function git(args: string[], cwd: string): Promise<string> {
  try {
    const { stdout } = await execFileP("git", [...NO_COLOR_ARGS, ...args], { cwd, maxBuffer: GIT_MAX_BUFFER, timeout: GIT_TIMEOUT_MS });
    return stdout;
  } catch (error) {
    const err = error as { stderr?: string; message?: string; killed?: boolean };
    const detail = (err.stderr ?? err.message ?? "").trim();
    if (err.killed) {
      throw new GitError(`git ${args[0]} timed out after ${GIT_TIMEOUT_MS / 1000}s`);
    }
    throw new GitError(`git ${args[0]} failed${detail ? `: ${detail}` : ""}`);
  }
}

async function gitAllowOne(args: string[], cwd: string): Promise<string> {
  try {
    const { stdout } = await execFileP("git", [...NO_COLOR_ARGS, ...args], { cwd, maxBuffer: GIT_MAX_BUFFER, timeout: GIT_TIMEOUT_MS });
    return stdout;
  } catch (error) {
    const err = error as { code?: number; stdout?: string; stderr?: string; message?: string; killed?: boolean };
    // git diff exits 1 when differences exist; the diff itself is on stdout.
    if (err.code === 1) {
      return err.stdout ?? "";
    }
    if (err.killed) {
      throw new GitError(`git ${args[0]} timed out after ${GIT_TIMEOUT_MS / 1000}s`);
    }
    const detail = (err.stderr ?? err.message ?? "").trim();
    throw new GitError(`git ${args[0]} failed${detail ? `: ${detail}` : ""}`);
  }
}

async function assertInsideWorkTree(cwd: string): Promise<string> {
  try {
    await git(["rev-parse", "--git-dir"], cwd);
  } catch {
    throw new GitError("not a git repository (or any of the parent directories)");
  }
  const inside = await git(["rev-parse", "--is-inside-work-tree"], cwd);
  if (inside.trim() !== "true") {
    throw new GitError("inside a bare git repository; run from a working tree checkout");
  }
  // Strip only the output line terminator: .trim() would also eat whitespace
  // that is part of the path (e.g. a toplevel directory named "project ").
  const toplevel = (await git(["rev-parse", "--show-toplevel"], cwd)).replace(/\r?\n$/, "");
  if (toplevel.length === 0) {
    throw new GitError("not a git repository (or any of the parent directories)");
  }
  return toplevel;
}

async function assertHeadExists(cwd: string): Promise<void> {
  try {
    await git(["rev-parse", "--verify", "--quiet", "HEAD"], cwd);
  } catch {
    throw new GitError("repository has no commits yet; there is nothing to diff against");
  }
}

async function assertRevisionExists(ref: string, cwd: string): Promise<void> {
  try {
    await git(["rev-parse", "--verify", "--quiet", `${ref}^{commit}`], cwd);
  } catch {
    throw new GitError(`unknown revision "${ref}"`);
  }
}

function isBinary(buffer: Buffer): boolean {
  const window = buffer.subarray(0, BINARY_SNIFF_BYTES);
  return window.includes(0);
}

async function untrackedDiff(
  toplevel: string,
  pinnedRealToplevel: string,
): Promise<{
  diff: string;
  skippedBinary: number;
  skippedLarge: number;
  skippedSpecial: number;
  skippedUnreadable: number;
  skippedOutsideRepo: number;
  skippedOverBudget: number;
}> {
  let skippedBinary = 0;
  let skippedLarge = 0;
  let skippedSpecial = 0;
  let skippedUnreadable = 0;
  let skippedOutsideRepo = 0;
  let skippedOverBudget = 0;
  let totalBytes = 0;
  const parts: string[] = [];
  const tempRoot = await mkdtemp(path.join(tmpdir(), "veriforge-cli-untracked-"));
  try {
    // ":/" lists untracked files relative to the repository root, so running the
    // CLI from a subdirectory still reviews untracked files across the whole repo.
    const out = await git(["ls-files", "--others", "--exclude-standard", "-z", "--", ":/"], toplevel);
    for (const name of out.split("\0").filter((entry) => entry.length > 0)) {
      if (totalBytes >= MAX_UNTRACKED_TOTAL_BYTES) {
        skippedOverBudget += 1;
        continue;
      }
      const absPath = path.resolve(toplevel, name);
      let fileInfo: { isFile: boolean; isSymbolicLink: boolean; size: number; mode: number };
      try {
        const stats = await lstat(absPath);
        fileInfo = { isFile: stats.isFile(), isSymbolicLink: stats.isSymbolicLink(), size: stats.size, mode: stats.mode };
      } catch {
        skippedUnreadable += 1;
        continue;
      }
      if (!fileInfo.isFile || fileInfo.isSymbolicLink) {
        // Symlink targets (including through intermediate directories) can be special
        // files or live outside the repository; never read through them.
        skippedSpecial += 1;
        continue;
      }
      // O_NOFOLLOW below only protects the final path component; resolve the whole
      // path and require it to stay inside the real toplevel so a symlinked parent
      // directory cannot disclose a file outside the repository.
      if (!(await isInsidePinnedRealWorkTree(pinnedRealToplevel, absPath))) {
        skippedOutsideRepo += 1;
        continue;
      }
      if (fileInfo.size > MAX_UNTRACKED_BYTES) {
        skippedLarge += 1;
        continue;
      }
      // Pre-check with the on-disk size so the accumulated total stays bounded even
      // when a diff is larger than its source file.
      if (totalBytes + fileInfo.size > MAX_UNTRACKED_TOTAL_BYTES) {
        skippedOverBudget += 1;
        continue;
      }
      let buffer: Buffer | undefined;
      try {
        // O_NOFOLLOW closes the lstat/read race where the final component is swapped
        // for a symlink; O_NONBLOCK keeps a FIFO swapped in after lstat from blocking
        // the open. The opened handle is then re-checked (regular file only) and
        // confined to the real toplevel, so a symlinked parent directory swapped in
        // between the checks cannot make the read escape the repository. The read is
        // capped so a file grown after the lstat check cannot blow the budget.
        const handle = await open(absPath, fsConstants.O_RDONLY | fsConstants.O_NOFOLLOW | fsConstants.O_NONBLOCK);
        let outcome: "ok" | "oversize" | "special" | "outside" = "ok";
        try {
          const handleStats = await handle.stat();
          if (!handleStats.isFile()) {
            outcome = "special";
          } else if (!(await isOpenHandleInsidePinnedWorkTree(pinnedRealToplevel, handle))) {
            outcome = "outside";
          } else {
            const capped = Buffer.alloc(MAX_UNTRACKED_BYTES + 1);
            let filled = 0;
            for (;;) {
              // read() may return fewer bytes than requested; loop until EOF or over the cap.
              const { bytesRead } = await handle.read(capped, filled, capped.length - filled, filled);
              if (bytesRead === 0) {
                break;
              }
              filled += bytesRead;
              if (filled > MAX_UNTRACKED_BYTES) {
                outcome = "oversize";
                break;
              }
            }
            if (outcome === "ok") {
              buffer = capped.subarray(0, filled);
            }
          }
        } finally {
          await handle.close();
        }
        if (outcome === "special") {
          skippedSpecial += 1;
          continue;
        }
        if (outcome === "outside") {
          skippedOutsideRepo += 1;
          continue;
        }
        if (outcome === "oversize" || buffer === undefined) {
          skippedLarge += 1;
          continue;
        }
      } catch (error) {
        if ((error as { code?: string }).code === "ELOOP") {
          skippedSpecial += 1;
        } else {
          skippedUnreadable += 1;
        }
        continue;
      }
      if (buffer === undefined) {
        // Not reachable via the outcome counters above; keeps the type narrow.
        skippedUnreadable += 1;
        continue;
      }
      if (isBinary(buffer)) {
        skippedBinary += 1;
        continue;
      }
      // Snapshot the read content into the temp tree and diff that, so git never
      // re-reads the swappable working-tree path (no symlink-swap race).
      const tempPath = path.join(tempRoot, name);
      if (!path.resolve(tempPath).startsWith(`${tempRoot}${path.sep}`)) {
        skippedSpecial += 1;
        continue;
      }
      try {
        await mkdir(path.dirname(tempPath), { recursive: true });
        await writeFile(tempPath, buffer, { mode: fileInfo.mode & 0o777 });
      } catch {
        skippedUnreadable += 1;
        continue;
      }
      let diff: string;
      try {
        // A bare "-" operand is read as stdin by git even after "--"; prefix
        // dash-leading names with "./" so the file itself is diffed.
        const operand = name.startsWith("-") ? `./${name}` : name;
        diff = await gitAllowOne(["diff", "--no-color", "--no-ext-diff", "--no-textconv", "--no-index", "--", "/dev/null", operand], tempRoot);
        if (operand !== name) {
          // git embeds the "./" operand verbatim in the patch headers; restore the
          // repository-relative name in header lines only, never in content lines.
          diff = diff
            .split("\n")
            .map((line) =>
              line.startsWith("diff --git ")
                ? line.replace("a/./", "a/").replace("b/./", "b/")
                : line.startsWith("--- ")
                  ? line.replace("--- a/./", "--- a/")
                  : line.startsWith("+++ ")
                    ? line.replace("+++ b/./", "+++ b/")
                    : line,
            )
            .join("\n");
        }
      } catch {
        skippedUnreadable += 1;
        continue;
      }
      if (diff.trim().length > 0) {
        const added = Buffer.byteLength(diff);
        // A diff can be larger than its source file; if it pushes the total over the
        // budget, drop it so the accumulated total stays within MAX_UNTRACKED_TOTAL_BYTES.
        if (totalBytes + added > MAX_UNTRACKED_TOTAL_BYTES) {
          skippedOverBudget += 1;
          continue;
        }
        totalBytes += added;
        parts.push(diff);
      }
    }
  } finally {
    await rm(tempRoot, { recursive: true, force: true });
  }
  return {
    diff: parts.join(""),
    skippedBinary,
    skippedLarge,
    skippedSpecial,
    skippedUnreadable,
    skippedOutsideRepo,
    skippedOverBudget,
  };
}

/**
 * Collects the unified diff for the requested mode. All git commands run at the
 * repository toplevel so the diff covers the whole tree regardless of the
 * caller's subdirectory.
 * - default: `git diff HEAD` (staged + unstaged tracked) plus untracked files
 *   rendered as new-file diffs (binary, special/symlink, unreadable, and files
 *   above MAX_UNTRACKED_BYTES are skipped and reported; accumulated untracked
 *   diffs stop at MAX_UNTRACKED_TOTAL_BYTES).
 * - staged: `git diff --cached`.
 * - committed: without ref `git diff HEAD~1 HEAD`; with ref `git diff <ref>..HEAD`.
 * - base: `git diff <ref>` (working tree vs ref, untracked files included).
 */
export interface RepoContextFile {
  path: string;
  content: string;
}

export interface RepoContextCollection {
  fullFiles: RepoContextFile[];
  contextFiles: RepoContextFile[];
}

const MAX_FULL_FILES = 50;
const MAX_FULL_FILE_CHARS = 200_000;
const MAX_FULL_TOTAL_CHARS = 360_000;
const MAX_CONTEXT_FILES = 12;
const MAX_CONTEXT_FILE_CHARS = 100_000;
const MAX_CONTEXT_TOTAL_CHARS = 160_000;
const MAX_SCAN_CANDIDATES = 400;

const LOCKFILE_NAMES = new Set([
  "package-lock.json",
  "yarn.lock",
  "pnpm-lock.yaml",
  "cargo.lock",
  "go.sum",
  "poetry.lock",
  "pipfile.lock",
  "composer.lock",
  "gemfile.lock",
]);

const CODE_CONTEXT_EXTENSIONS = new Set([
  ".ts",
  ".tsx",
  ".mts",
  ".cts",
  ".js",
  ".jsx",
  ".mjs",
  ".cjs",
  ".css",
  ".scss",
  ".html",
  ".htm",
  ".go",
  ".py",
  ".rs",
  ".glsl",
  ".vert",
  ".frag",
]);

function isLockfile(relPath: string): boolean {
  return LOCKFILE_NAMES.has(path.posix.basename(relPath).toLowerCase());
}

function isSensitiveContextPath(relPath: string): boolean {
  const normalized = relPath.replace(/\\/g, "/");
  const segments = normalized.toLowerCase().split("/");
  for (const seg of segments) {
    if (
      seg === ".git" ||
      seg === ".ssh" ||
      seg === ".aws" ||
      seg === ".gnupg" ||
      seg === ".kube" ||
      seg === ".docker" ||
      seg.includes("credentials") ||
      seg.includes("secret")
    ) {
      return true;
    }
  }
  const base = segments[segments.length - 1] ?? "";
  if (
    base === ".env" ||
    base.startsWith(".env.") ||
    base === ".envrc" ||
    base === ".npmrc" ||
    base === ".netrc" ||
    base === ".pypirc" ||
    base === ".pgpass" ||
    base === ".htpasswd"
  ) {
    return true;
  }
  if (
    base.endsWith(".pem") ||
    base.endsWith(".key") ||
    base.endsWith(".p12") ||
    base.endsWith(".pfx") ||
    base.endsWith(".jks") ||
    base.includes("id_rsa") ||
    base.includes("id_ed25519") ||
    base.startsWith(".git-cred")
  ) {
    return true;
  }
  return false;
}

function isSafeRepoRelPath(relPath: string): boolean {
  if (
    !relPath ||
    relPath.startsWith("/") ||
    relPath.startsWith("-") ||
    relPath.includes("\\") ||
    relPath.includes(":") ||
    relPath.includes("\0") ||
    /[\r\n]/.test(relPath)
  ) {
    return false;
  }
  const segments = relPath.split("/");
  return !segments.some((seg) => seg === "" || seg === "." || seg === "..");
}

function parseModifiedPathsFromDiff(diff: string): string[] {
  const paths: string[] = [];
  const seen = new Set<string>();
  let inHeader = false;
  let sawMinusHeader = false;
  for (const line of diff.split(/\r?\n/)) {
    if (line.startsWith("diff --git ")) {
      inHeader = true;
      sawMinusHeader = false;
      continue;
    }
    if (inHeader && line.startsWith("--- ")) {
      sawMinusHeader = true;
      continue;
    }
    if (inHeader && sawMinusHeader && line.startsWith("+++ b/")) {
      inHeader = false;
      sawMinusHeader = false;
      const rel = line.slice(6).replace(/\t.*$/, "");
      if (!rel || rel === "/dev/null" || seen.has(rel) || !isSafeRepoRelPath(rel) || isLockfile(rel) || isSensitiveContextPath(rel)) {
        continue;
      }
      seen.add(rel);
      paths.push(rel);
      continue;
    }
    if (line.startsWith("@@ ")) {
      inHeader = false;
      sawMinusHeader = false;
    }
  }
  return paths;
}

async function readSafeRepoTextFile(
  toplevel: string,
  pinnedRealToplevel: string,
  relPath: string,
  maxChars: number,
): Promise<string | null> {
  if (isSensitiveContextPath(relPath) || isLockfile(relPath)) {
    return null;
  }
  const absPath = path.resolve(toplevel, relPath);
  try {
    const stats = await lstat(absPath);
    if (stats.isSymbolicLink() || !stats.isFile() || stats.size > maxChars * 4) {
      return null;
    }
    const realTarget = await realpath(absPath);
    if (!isRealPathStrictlyInside(pinnedRealToplevel, realTarget)) {
      return null;
    }
    const realRel = path.relative(pinnedRealToplevel, realTarget).replace(/\\/g, "/");
    if (isSensitiveContextPath(realRel) || isLockfile(realRel)) {
      return null;
    }
    const openFlags = fsConstants.O_RDONLY | (fsConstants.O_NOFOLLOW ?? 0);
    const handle = await open(absPath, openFlags);
    try {
      const fstats = await handle.stat();
      if (!fstats.isFile() || fstats.size > maxChars * 4) {
        return null;
      }
      if (!(await isOpenHandleInsidePinnedWorkTree(pinnedRealToplevel, handle))) {
        return null;
      }
      const buf = await handle.readFile();
      if (isBinary(buf)) {
        return null;
      }
      const text = buf.toString("utf8");
      if (text.length > maxChars) {
        return null;
      }
      return text;
    } finally {
      await handle.close();
    }
  } catch {
    return null;
  }
}

async function readFileForDiffMode(
  toplevel: string,
  pinnedRealToplevel: string,
  relPath: string,
  mode: DiffMode,
  maxChars: number,
): Promise<string | null> {
  if (!isSafeRepoRelPath(relPath) || isSensitiveContextPath(relPath) || isLockfile(relPath)) {
    return null;
  }
  if (mode.kind === "staged" || mode.kind === "committed") {
    const spec = mode.kind === "staged" ? `:${relPath}` : `HEAD:${relPath}`;
    try {
      const sizeStr = (await git(["cat-file", "-s", spec], toplevel)).trim();
      const size = Number.parseInt(sizeStr, 10);
      if (!Number.isFinite(size) || size < 0 || size > maxChars * 4) {
        return null;
      }
      const text = await git(["show", spec], toplevel);
      if (text.includes("\0") || text.length > maxChars) {
        return null;
      }
      return text;
    } catch {
      return null;
    }
  }
  return readSafeRepoTextFile(toplevel, pinnedRealToplevel, relPath, maxChars);
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function extractDiffSignals(diff: string): { cssVars: Set<string>; cssClasses: Set<string>; relImports: Map<string, string[]> } {
  const cssVars = new Set<string>();
  const cssClasses = new Set<string>();
  const relImports = new Map<string, string[]>();
  let currentFile = "";
  const varDefRe = /^\+\s*(--[a-zA-Z0-9_-]{2,})\s*:/;
  const classSelRe = /\.([a-zA-Z][a-zA-Z0-9_-]{2,})/g;
  const importRe = /(?:from\s+['"](\.[^'"]+)['"]|import\s+['"](\.[^'"]+)['"]|@import\s+['"](\.[^'"]+)['"])/g;

  let inHeader = false;
  let sawMinusHeader = false;
  for (const line of diff.split(/\r?\n/)) {
    if (line.startsWith("diff --git ")) {
      inHeader = true;
      sawMinusHeader = false;
      currentFile = "";
      continue;
    }
    if (inHeader && line.startsWith("--- ")) {
      sawMinusHeader = true;
      continue;
    }
    if (inHeader && sawMinusHeader && line.startsWith("+++ b/")) {
      inHeader = false;
      sawMinusHeader = false;
      currentFile = line.slice(6).replace(/\t.*$/, "");
      continue;
    }
    if (line.startsWith("@@ ")) {
      inHeader = false;
      sawMinusHeader = false;
      continue;
    }
    if (inHeader || !currentFile || !line.startsWith("+") || line.startsWith("+++")) {
      continue;
    }
    if (/\.(css|scss)$/i.test(currentFile)) {
      const vm = varDefRe.exec(line);
      if (vm) {
        cssVars.add(vm[1]);
      }
      // Capture class selectors on selector lines (excluding property declarations).
      if (!line.includes(":") || line.includes("{")) {
        for (const m of line.matchAll(classSelRe)) {
          cssClasses.add(m[1]);
        }
      }
    }
    for (const m of line.matchAll(importRe)) {
      const spec = m[1] || m[2] || m[3];
      if (spec) {
        const list = relImports.get(currentFile) ?? [];
        list.push(spec);
        relImports.set(currentFile, list);
      }
    }
  }
  return { cssVars, cssClasses, relImports };
}

function resolveImportCandidates(fromRelPath: string, spec: string): string[] {
  const dir = path.posix.dirname(fromRelPath);
  const cleaned = spec.replace(/[?#].*$/, "");
  const base = path.posix.normalize(path.posix.join(dir, cleaned));
  if (base.startsWith("..") || path.posix.isAbsolute(base)) {
    return [];
  }
  const candidates = [base];
  const ext = path.posix.extname(base);
  if (ext === ".js" || ext === ".mjs") {
    const stem = base.slice(0, -ext.length);
    candidates.push(`${stem}.ts`, `${stem}.tsx`);
  } else if (!ext) {
    candidates.push(`${base}.ts`, `${base}.tsx`, `${base}.js`, `${base}.jsx`, `${base}.css`, `${base}/index.ts`, `${base}/index.tsx`);
  }
  return candidates;
}

/**
 * Collects bounded full postimage files for modified diff entries plus
 * read-only unchanged repository context files (direct imports and files
 * referencing modified CSS custom properties or classes).
 */
export async function collectRepoContext(diff: string, mode: DiffMode, cwd: string): Promise<RepoContextCollection> {
  const toplevel = await assertInsideWorkTree(cwd);
  const pinnedRealToplevel = await realpath(toplevel);
  const modifiedPaths = parseModifiedPathsFromDiff(diff);
  const modifiedSet = new Set(modifiedPaths);

  const fullFiles: RepoContextFile[] = [];
  let fullChars = 0;
  for (const relPath of modifiedPaths) {
    if (fullFiles.length >= MAX_FULL_FILES || fullChars >= MAX_FULL_TOTAL_CHARS) {
      break;
    }
    const content = await readFileForDiffMode(toplevel, pinnedRealToplevel, relPath, mode, MAX_FULL_FILE_CHARS);
    if (content === null || content.trim().length === 0) {
      continue;
    }
    if (fullChars + content.length > MAX_FULL_TOTAL_CHARS) {
      continue;
    }
    fullFiles.push({ path: relPath, content });
    fullChars += content.length;
  }

  const { cssVars, cssClasses, relImports } = extractDiffSignals(diff);
  const fullImportRe = /(?:from\s+['"](\.[^'"]+)['"]|import\s+['"](\.[^'"]+)['"]|@import\s+['"](\.[^'"]+)['"])/g;
  for (const ff of fullFiles) {
    for (const m of ff.content.matchAll(fullImportRe)) {
      const spec = m[1] || m[2] || m[3];
      if (spec) {
        const list = relImports.get(ff.path) ?? [];
        if (!list.includes(spec)) {
          list.push(spec);
          relImports.set(ff.path, list);
        }
      }
    }
  }
  const contextFiles: RepoContextFile[] = [];
  const addedContext = new Set<string>();
  let contextChars = 0;

  // 1. Resolve direct relative imports first.
  importLoop: for (const [fromPath, specs] of relImports.entries()) {
    for (const spec of specs) {
      for (const candidate of resolveImportCandidates(fromPath, spec)) {
        if (contextFiles.length >= MAX_CONTEXT_FILES || contextChars >= MAX_CONTEXT_TOTAL_CHARS) {
          break importLoop;
        }
        if (modifiedSet.has(candidate) || addedContext.has(candidate)) {
          continue;
        }
        const content = await readFileForDiffMode(toplevel, pinnedRealToplevel, candidate, mode, MAX_CONTEXT_FILE_CHARS);
        if (content !== null && contextChars + content.length <= MAX_CONTEXT_TOTAL_CHARS) {
          contextFiles.push({ path: candidate, content });
          addedContext.add(candidate);
          contextChars += content.length;
          break;
        }
      }
    }
  }

  // 2. Discover unchanged consumers of modified CSS custom properties or classes
  // within the same source tree(s).
  if ((cssVars.size > 0 || cssClasses.size > 0) && contextFiles.length < MAX_CONTEXT_FILES) {
    const searchRoots = new Set<string>();
    for (const p of modifiedPaths) {
      const dir = path.posix.dirname(p);
      if (dir === "." || dir === "") {
        searchRoots.add(".");
        continue;
      }
      const dirParts = dir.split("/");
      // Walk up one level from dedicated styles/css subfolders so sibling TS/HTML consumers are found.
      const last = dirParts[dirParts.length - 1]?.toLowerCase() ?? "";
      const rootParts =
        dirParts.length >= 2 && (last === "styles" || last === "style" || last === "css")
          ? dirParts.slice(0, -1)
          : dirParts.slice(0, Math.min(dirParts.length, 3));
      searchRoots.add(rootParts.join("/"));
    }
    let trackedOut = "";
    try {
      const lsArgs = ["ls-files", "-z", "--", ...Array.from(searchRoots)];
      trackedOut = await git(lsArgs, toplevel);
    } catch {
      trackedOut = "";
    }
    const candidates = trackedOut
      .split("\0")
      .filter((p) => {
        if (!p || modifiedSet.has(p) || addedContext.has(p) || isLockfile(p) || isSensitiveContextPath(p)) {
          return false;
        }
        const ext = path.posix.extname(p).toLowerCase();
        if (!CODE_CONTEXT_EXTENSIONS.has(ext)) {
          return false;
        }
        // Skip test files when looking for runtime CSS/token consumers.
        const base = path.posix.basename(p).toLowerCase();
        if (base.includes(".test.") || base.includes(".spec.") || base.endsWith("_test.go")) {
          return false;
        }
        return true;
      })
      .slice(0, MAX_SCAN_CANDIDATES);

    const cssVarPatterns = Array.from(cssVars).map(
      (v) => new RegExp(`var\\(\\s*${escapeRegExp(v)}(?![a-zA-Z0-9_-])`),
    );
    const classMatchPatterns = Array.from(cssClasses).map(
      (cls) => new RegExp(`(?<![a-zA-Z0-9_-])${escapeRegExp(cls)}(?![a-zA-Z0-9_-])`),
    );
    const scored: { path: string; content: string; score: number }[] = [];
    for (const relPath of candidates) {
      const content = await readFileForDiffMode(toplevel, pinnedRealToplevel, relPath, mode, MAX_CONTEXT_FILE_CHARS);
      if (content === null) {
        continue;
      }
      let score = 0;
      for (const vre of cssVarPatterns) {
        if (vre.test(content)) {
          score += 5;
        }
      }
      for (const re of classMatchPatterns) {
        if (re.test(content)) {
          score += 1;
        }
      }
      if (score > 0) {
        scored.push({ path: relPath, content, score });
      }
    }
    scored.sort((a, b) => (b.score !== a.score ? b.score - a.score : a.path.localeCompare(b.path)));
    for (const entry of scored) {
      if (contextFiles.length >= MAX_CONTEXT_FILES) {
        break;
      }
      if (contextChars + entry.content.length > MAX_CONTEXT_TOTAL_CHARS) {
        continue;
      }
      contextFiles.push({ path: entry.path, content: entry.content });
      addedContext.add(entry.path);
      contextChars += entry.content.length;
    }
  }

  return { fullFiles, contextFiles };
}

export async function collectDiff(mode: DiffMode, cwd: string): Promise<DiffCollection> {
  const toplevel = await assertInsideWorkTree(cwd);
  const pinnedRealToplevel = await realpath(toplevel);

  let skippedBinary = 0;
  let skippedLarge = 0;
  let skippedSpecial = 0;
  let skippedUnreadable = 0;
  let skippedOutsideRepo = 0;
  let skippedOverBudget = 0;
  let diff: string;

  if (mode.kind === "staged") {
    // git diff --cached works in a repository without commits (compares against the empty tree).
    diff = await git(["-c", "diff.submodule=short", "diff", ...SAFE_DIFF_ARGS, "--cached"], toplevel);
  } else if (mode.kind === "committed") {
    await assertHeadExists(toplevel);
    if (mode.ref === undefined) {
      // rev-list reports a missing parent with its own detail; a generic catch
      // here would mask unrelated git failures (timeouts, corrupt objects) as
      // "no parent commit".
      const headLine = (await git(["rev-list", "--parents", "-n", "1", "HEAD"], toplevel)).trim();
      if (headLine.split(/\s+/).length < 2) {
        throw new GitError("HEAD has no parent commit; pass a ref: veriforge review --committed <ref>");
      }
      diff = await git(["-c", "diff.submodule=short", "diff", ...SAFE_DIFF_ARGS, "HEAD~1", "HEAD"], toplevel);
    } else {
      await assertRevisionExists(mode.ref, toplevel);
      diff = await git(["-c", "diff.submodule=short", "diff", ...SAFE_DIFF_ARGS, `${mode.ref}..HEAD`], toplevel);
    }
  } else {
    const trackedRef = mode.kind === "base" ? mode.ref : "HEAD";
    await assertHeadExists(toplevel);
    if (mode.kind === "base") {
      await assertRevisionExists(mode.ref, toplevel);
    }
    // Trailing "--" separates the revision from paths: without it a ref that
    // also names a checkout path (e.g. --base v1 with a file called v1, or a
    // path named HEAD in default mode) makes git diff exit 128.
    const tracked = await git(["-c", "diff.submodule=short", "diff", ...SAFE_DIFF_ARGS, trackedRef, "--"], toplevel);
    const untracked = await untrackedDiff(toplevel, pinnedRealToplevel);
    diff = tracked + untracked.diff;
    skippedBinary = untracked.skippedBinary;
    skippedLarge = untracked.skippedLarge;
    skippedSpecial = untracked.skippedSpecial;
    skippedUnreadable = untracked.skippedUnreadable;
    skippedOutsideRepo = untracked.skippedOutsideRepo;
    skippedOverBudget = untracked.skippedOverBudget;
  }

  return { diff, skippedBinary, skippedLarge, skippedSpecial, skippedUnreadable, skippedOutsideRepo, skippedOverBudget };
}
