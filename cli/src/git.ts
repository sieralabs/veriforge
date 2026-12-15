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
export async function isInsideRealWorkTree(toplevel: string, target: string): Promise<boolean> {
  let realToplevel: string;
  let realTarget: string;
  try {
    [realToplevel, realTarget] = await Promise.all([realpath(toplevel), realpath(target)]);
  } catch {
    return false;
  }
  const rel = path.relative(realToplevel, realTarget);
  return rel.length > 0 && rel !== ".." && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
}

/**
 * Confirms an already-open file handle still resolves inside the real toplevel.
 * On Linux, /proc/self/fd/<fd> resolves to the real path of the opened file even
 * when a parent directory was swapped for a symlink after the pre-open checks,
 * which closes the remaining TOCTOU window between the check and the read.
 * Where /proc is unavailable, fall back to re-resolving the path (best effort).
 */
async function isOpenHandleInsideWorkTree(toplevel: string, handle: FileHandle, absPath: string): Promise<boolean> {
  let realToplevel: string;
  try {
    realToplevel = await realpath(toplevel);
  } catch {
    return false;
  }
  let realFile: string | undefined;
  try {
    realFile = await realpath(`/proc/self/fd/${handle.fd}`);
  } catch {
    realFile = undefined;
  }
  if (realFile === undefined) {
    return isInsideRealWorkTree(toplevel, absPath);
  }
  const rel = path.relative(realToplevel, realFile);
  return rel.length > 0 && rel !== ".." && !rel.startsWith(`..${path.sep}`) && !path.isAbsolute(rel);
}

// Every git invocation forces color off: `color.ui=always` in the user's config
// would otherwise embed ANSI escapes in diff output (even when piped), which the
// server parser rejects. --no-color additionally overrides color.diff=always.
const NO_COLOR_ARGS = ["-c", "color.ui=never"];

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
      if (!(await isInsideRealWorkTree(toplevel, absPath))) {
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
          } else if (!(await isOpenHandleInsideWorkTree(toplevel, handle, absPath))) {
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
export async function collectDiff(mode: DiffMode, cwd: string): Promise<DiffCollection> {
  const toplevel = await assertInsideWorkTree(cwd);

  let skippedBinary = 0;
  let skippedLarge = 0;
  let skippedSpecial = 0;
  let skippedUnreadable = 0;
  let skippedOutsideRepo = 0;
  let skippedOverBudget = 0;
  let diff: string;

  if (mode.kind === "staged") {
    // git diff --cached works in a repository without commits (compares against the empty tree).
    diff = await git(["diff", "--no-color", "--no-ext-diff", "--no-textconv", "--cached"], toplevel);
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
      diff = await git(["diff", "--no-color", "--no-ext-diff", "--no-textconv", "HEAD~1", "HEAD"], toplevel);
    } else {
      await assertRevisionExists(mode.ref, toplevel);
      diff = await git(["diff", "--no-color", "--no-ext-diff", "--no-textconv", `${mode.ref}..HEAD`], toplevel);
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
    const tracked = await git(["diff", "--no-color", "--no-ext-diff", "--no-textconv", trackedRef, "--"], toplevel);
    const untracked = await untrackedDiff(toplevel);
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
