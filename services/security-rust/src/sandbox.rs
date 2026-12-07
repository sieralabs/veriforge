use std::{
    fs, io,
    path::{Component, Path, PathBuf},
    process::{Command, ExitStatus, Stdio},
    thread,
    time::{Duration, Instant, SystemTime, UNIX_EPOCH},
};

const MAX_COMMAND_BYTES: usize = 4 * 1024;
const MAX_ARTIFACTS: usize = 16;
const MAX_ARTIFACT_BYTES: u64 = 4 * 1024 * 1024;
const MAX_OUTPUT_BYTES: usize = 1024 * 1024;
const MAX_TIMEOUT: Duration = Duration::from_secs(300);

/// Resource and isolation policy for one repository execution.
#[derive(Clone, Debug)]
pub struct SandboxPolicy {
    pub timeout: Duration,
    pub cpu_seconds: u64,
    pub memory_bytes: u64,
    pub max_output_bytes: usize,
}

impl Default for SandboxPolicy {
    fn default() -> Self {
        Self {
            timeout: Duration::from_secs(60),
            cpu_seconds: 60,
            memory_bytes: 512 * 1024 * 1024,
            max_output_bytes: MAX_OUTPUT_BYTES,
        }
    }
}

#[derive(Debug, PartialEq, Eq)]
pub struct CapturedArtifact {
    pub path: String,
    pub bytes: Vec<u8>,
}

#[derive(Debug)]
pub struct SandboxResult {
    pub status: ExitStatus,
    pub timed_out: bool,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
    pub artifacts: Vec<CapturedArtifact>,
    pub commit: String,
}

#[derive(Debug)]
pub enum SandboxError {
    InvalidInput(&'static str),
    MissingTool(&'static str),
    Git(String),
    Io(io::Error),
    Limit(&'static str),
}

impl From<io::Error> for SandboxError {
    fn from(error: io::Error) -> Self {
        Self::Io(error)
    }
}

/// Executes an allowlisted command against an immutable commit in a disposable sandbox.
///
/// This deliberately requires bubblewrap and prlimit. If either is unavailable, execution
/// fails closed instead of silently degrading to a host process. The source checkout is
/// mounted read-only; only /tmp and /artifacts are writable. Network is unshared.
pub struct SandboxExecutor {
    policy: SandboxPolicy,
}

impl SandboxExecutor {
    pub fn new(policy: SandboxPolicy) -> Result<Self, SandboxError> {
        if policy.timeout.is_zero() || policy.timeout > MAX_TIMEOUT {
            return Err(SandboxError::Limit(
                "timeout is outside the permitted range",
            ));
        }
        if policy.cpu_seconds == 0 || policy.memory_bytes == 0 || policy.max_output_bytes == 0 {
            return Err(SandboxError::Limit("resource limits must be positive"));
        }
        require_tool("bwrap")?;
        require_tool("prlimit")?;
        require_tool("git")?;
        require_tool("tar")?;
        Ok(Self { policy })
    }

    pub fn run(
        &self,
        repository: &Path,
        commit: &str,
        command: &str,
        artifacts: &[String],
    ) -> Result<SandboxResult, SandboxError> {
        let command_argv = command_argv(command)?;
        validate_commit(commit)?;
        if artifacts.len() > MAX_ARTIFACTS {
            return Err(SandboxError::Limit("too many artifacts requested"));
        }
        for artifact in artifacts {
            validate_relative_path(artifact)?;
        }
        if !repository.is_dir() {
            return Err(SandboxError::InvalidInput("repository is not a directory"));
        }

        let root = TempDir::new("veriforge-sandbox")?;
        let source = root.path().join("source");
        let artifact_dir = root.path().join("artifacts");
        fs::create_dir(&source)?;
        fs::create_dir(&artifact_dir)?;
        let resolved_commit = materialize_commit(repository, commit, &source)?;

        let mut child = Command::new("prlimit")
            .args([
                format!("--cpu={}", self.policy.cpu_seconds),
                format!("--as={}", self.policy.memory_bytes),
                "--".to_owned(),
                "bwrap".to_owned(),
                "--die-with-parent".to_owned(),
                "--unshare-all".to_owned(),
                "--ro-bind".to_owned(),
                source.to_string_lossy().into_owned(),
                "/workspace".to_owned(),
                "--bind".to_owned(),
                artifact_dir.to_string_lossy().into_owned(),
                "/artifacts".to_owned(),
                "--tmpfs".to_owned(),
                "/tmp".to_owned(),
                "--proc".to_owned(),
                "/proc".to_owned(),
                "--dev".to_owned(),
                "/dev".to_owned(),
                "--chdir".to_owned(),
                "/workspace".to_owned(),
                "--setenv".to_owned(),
                "HOME".to_owned(),
                "/tmp/home".to_owned(),
                "--setenv".to_owned(),
                "CARGO_TARGET_DIR".to_owned(),
                "/tmp/target".to_owned(),
                "--setenv".to_owned(),
                "PYTHONDONTWRITEBYTECODE".to_owned(),
                "1".to_owned(),
                "--".to_owned(),
            ])
            .env_clear()
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .args(command_argv)
            .spawn()?;

        let deadline = Instant::now() + self.policy.timeout;
        loop {
            if let Some(status) = child.try_wait()? {
                let (stdout, stderr) = collect_output(&mut child, self.policy.max_output_bytes)?;
                let captured = capture_artifacts(&artifact_dir, artifacts)?;
                return Ok(SandboxResult {
                    status,
                    timed_out: false,
                    stdout,
                    stderr,
                    artifacts: captured,
                    commit: resolved_commit,
                });
            }
            if Instant::now() >= deadline {
                child.kill()?;
                let status = child.wait()?;
                let (stdout, stderr) = collect_output(&mut child, self.policy.max_output_bytes)?;
                let captured = capture_artifacts(&artifact_dir, artifacts)?;
                return Ok(SandboxResult {
                    status,
                    timed_out: true,
                    stdout,
                    stderr,
                    artifacts: captured,
                    commit: resolved_commit,
                });
            }
            thread::sleep(Duration::from_millis(10));
        }
    }
}

fn require_tool(name: &'static str) -> Result<(), SandboxError> {
    let available = Command::new("sh")
        .args(["-c", &format!("command -v {name} >/dev/null 2>&1")])
        .output()
        .map(|output| output.status.success())
        .unwrap_or(false);
    if available {
        Ok(())
    } else {
        Err(SandboxError::MissingTool(name))
    }
}

fn validate_commit(commit: &str) -> Result<(), SandboxError> {
    if !(7..=64).contains(&commit.len()) || !commit.bytes().all(|byte| byte.is_ascii_hexdigit()) {
        return Err(SandboxError::InvalidInput(
            "commit must be a hexadecimal object id",
        ));
    }
    Ok(())
}

fn command_argv(command: &str) -> Result<Vec<String>, SandboxError> {
    if command.is_empty()
        || command.len() > MAX_COMMAND_BYTES
        || command.chars().any(char::is_control)
    {
        return Err(SandboxError::InvalidInput(
            "command is empty, too large, or contains controls",
        ));
    }
    const ALLOWED: &[&str] = &[
        "cargo check --locked",
        "cargo clippy --locked --all-targets --all-features -- -D warnings",
        "cargo fmt -- --check",
        "cargo test --locked",
        "git diff --check",
        "git status --short",
        "go test ./...",
        "go vet ./...",
        "python -m py_compile services/ai-python/server.py",
    ];
    if !ALLOWED.contains(&command) {
        return Err(SandboxError::InvalidInput("command is not allowlisted"));
    }
    Ok(command
        .split_ascii_whitespace()
        .map(ToOwned::to_owned)
        .collect())
}

fn validate_relative_path(path: &str) -> Result<(), SandboxError> {
    if path.is_empty() || Path::new(path).is_absolute() || path.bytes().any(|byte| byte == 0) {
        return Err(SandboxError::InvalidInput("artifact path must be relative"));
    }
    if Path::new(path).components().any(|component| {
        matches!(
            component,
            Component::ParentDir | Component::RootDir | Component::Prefix(_)
        )
    }) {
        return Err(SandboxError::InvalidInput(
            "artifact path escapes artifact root",
        ));
    }
    Ok(())
}

fn materialize_commit(
    repository: &Path,
    commit: &str,
    destination: &Path,
) -> Result<String, SandboxError> {
    let verified = Command::new("git")
        .args([
            "-C",
            repository
                .to_str()
                .ok_or(SandboxError::InvalidInput("repository path is not UTF-8"))?,
            "rev-parse",
            "--verify",
            &format!("{commit}^{{commit}}"),
        ])
        .output()?;
    if !verified.status.success() {
        return Err(SandboxError::Git(
            "commit does not resolve to an object".to_owned(),
        ));
    }
    let resolved = String::from_utf8_lossy(&verified.stdout).trim().to_owned();
    let archive = Command::new("git")
        .args([
            "-C",
            repository
                .to_str()
                .ok_or(SandboxError::InvalidInput("repository path is not UTF-8"))?,
            "archive",
            "--format=tar",
            &resolved,
        ])
        .stdout(Stdio::piped())
        .spawn()?;
    let archive_output = archive.wait_with_output()?;
    if !archive_output.status.success() {
        return Err(SandboxError::Git(
            String::from_utf8_lossy(&archive_output.stderr)
                .trim()
                .to_owned(),
        ));
    }
    let mut extraction = Command::new("tar")
        .args([
            "-x",
            "-C",
            destination
                .to_str()
                .ok_or(SandboxError::InvalidInput("destination path is not UTF-8"))?,
        ])
        .stdin(Stdio::piped())
        .spawn()?;
    let mut stdin = extraction
        .stdin
        .take()
        .ok_or(SandboxError::InvalidInput("tar stdin unavailable"))?;
    use std::io::Write;
    stdin.write_all(&archive_output.stdout)?;
    drop(stdin);
    if !extraction.wait_with_output()?.status.success() {
        return Err(SandboxError::Git(
            "commit archive extraction failed".to_owned(),
        ));
    }
    Ok(resolved)
}

fn collect_output(
    child: &mut std::process::Child,
    max: usize,
) -> Result<(Vec<u8>, Vec<u8>), SandboxError> {
    let mut stdout = child
        .stdout
        .take()
        .ok_or(SandboxError::InvalidInput("sandbox stdout unavailable"))?;
    let mut stderr = child
        .stderr
        .take()
        .ok_or(SandboxError::InvalidInput("sandbox stderr unavailable"))?;
    let mut stdout_bytes = Vec::new();
    let mut stderr_bytes = Vec::new();
    use std::io::Read;
    stdout.read_to_end(&mut stdout_bytes)?;
    stderr.read_to_end(&mut stderr_bytes)?;
    child.wait()?;
    if stdout_bytes.len() > max || stderr_bytes.len() > max {
        return Err(SandboxError::Limit("sandbox output exceeded limit"));
    }
    Ok((stdout_bytes, stderr_bytes))
}

fn capture_artifacts(
    root: &Path,
    requested: &[String],
) -> Result<Vec<CapturedArtifact>, SandboxError> {
    requested
        .iter()
        .map(|relative| {
            let path = root.join(relative);
            let metadata = fs::symlink_metadata(&path)?;
            if !metadata.file_type().is_file() || metadata.len() > MAX_ARTIFACT_BYTES {
                return Err(SandboxError::Limit(
                    "artifact is not a regular file or is too large",
                ));
            }
            Ok(CapturedArtifact {
                path: relative.clone(),
                bytes: fs::read(path)?,
            })
        })
        .collect()
}

struct TempDir(PathBuf);
impl TempDir {
    fn new(prefix: &str) -> Result<Self, SandboxError> {
        let unique = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos();
        let path = std::env::temp_dir().join(format!("{prefix}-{}-{unique}", std::process::id()));
        fs::create_dir(&path)?;
        Ok(Self(path))
    }
    fn path(&self) -> &Path {
        &self.0
    }
}
impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rejects_shell_metacharacters_and_non_allowlisted_commands() {
        assert!(command_argv("git diff --check; touch /tmp/pwned").is_err());
        assert!(command_argv("curl https://example.com").is_err());
        assert_eq!(
            command_argv("git diff --check").unwrap(),
            ["git", "diff", "--check"]
        );
    }

    #[test]
    fn rejects_commit_and_artifact_traversal() {
        assert!(validate_commit("../../HEAD").is_err());
        assert!(validate_relative_path("../escape").is_err());
        assert!(validate_relative_path("/etc/passwd").is_err());
        assert!(validate_relative_path("reports/result.json").is_ok());
    }

    #[test]
    fn policy_rejects_unbounded_configuration() {
        assert!(SandboxExecutor::new(SandboxPolicy {
            timeout: Duration::from_secs(301),
            ..Default::default()
        })
        .is_err());
    }
}
