//! A deliberately small local execution boundary prototype.
//!
//! This crate never invokes a shell. It validates an immutable checkout path,
//! accepts only exact argv entries, captures bounded output, enforces a wall
//! clock deadline, and cleans up its temporary artifact directory. It is a
//! contract/prototype, not an OS-level security boundary: network namespaces,
//! seccomp, cgroups and a separate UID must be supplied by a production runner.

use std::{
    collections::BTreeMap,
    fs,
    io::{self, Read, Write},
    path::{Component, Path, PathBuf},
    process::{Child, Command, Stdio},
    sync::{
        atomic::{AtomicBool, AtomicUsize, Ordering},
        Arc,
    },
    thread,
    time::{Duration, Instant},
};

#[cfg(unix)]
use std::os::fd::{AsRawFd, FromRawFd, RawFd};

#[cfg(not(unix))]
use std::fs::OpenOptions;

pub const DEFAULT_MAX_CPU: Duration = Duration::from_secs(30);
pub const DEFAULT_MAX_WALL: Duration = Duration::from_secs(60);
pub const DEFAULT_MAX_MEMORY_BYTES: u64 = 256 * 1024 * 1024;
pub const DEFAULT_MAX_OUTPUT_BYTES: usize = 1024 * 1024;
const CLEANUP_GRACE: Duration = Duration::from_millis(100);
static NEXT_ARTIFACT_ID: AtomicUsize = AtomicUsize::new(0);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CommandSpec {
    pub program: String,
    pub args: Vec<String>,
}

impl CommandSpec {
    pub fn argv(
        program: impl Into<String>,
        args: impl IntoIterator<Item = impl Into<String>>,
    ) -> Self {
        Self {
            program: program.into(),
            args: args.into_iter().map(Into::into).collect(),
        }
    }

    pub fn as_argv(&self) -> impl Iterator<Item = &str> {
        std::iter::once(self.program.as_str()).chain(self.args.iter().map(String::as_str))
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum NetworkPolicy {
    Deny,
    Allow,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct ResourceLimits {
    pub cpu: Duration,
    pub wall: Duration,
    pub memory_bytes: u64,
    pub output_bytes: usize,
}

impl Default for ResourceLimits {
    fn default() -> Self {
        Self {
            cpu: DEFAULT_MAX_CPU,
            wall: DEFAULT_MAX_WALL,
            memory_bytes: DEFAULT_MAX_MEMORY_BYTES,
            output_bytes: DEFAULT_MAX_OUTPUT_BYTES,
        }
    }
}

#[derive(Debug, Clone)]
pub struct SandboxPolicy {
    pub allowed: Vec<CommandSpec>,
    pub network: NetworkPolicy,
    pub limits: ResourceLimits,
}

impl SandboxPolicy {
    pub fn validate(&self, command: &CommandSpec) -> Result<(), BoundaryError> {
        if command.program.is_empty()
            || command.program.contains('/')
            || command.program.contains('\\')
        {
            return Err(BoundaryError::InvalidCommand(
                "program must be an allowlisted executable name",
            ));
        }
        if command
            .as_argv()
            .any(|part| part.chars().any(char::is_control))
        {
            return Err(BoundaryError::InvalidCommand(
                "arguments may not contain control characters",
            ));
        }
        if self.network == NetworkPolicy::Deny && command.as_argv().any(looks_networked) {
            return Err(BoundaryError::NetworkDenied);
        }
        if !self.allowed.iter().any(|candidate| candidate == command) {
            return Err(BoundaryError::NotAllowlisted);
        }
        if self.limits.cpu.is_zero()
            || self.limits.wall.is_zero()
            || self.limits.memory_bytes == 0
            || self.limits.output_bytes == 0
        {
            return Err(BoundaryError::InvalidLimits);
        }
        Ok(())
    }
}

fn looks_networked(part: &str) -> bool {
    [
        "curl", "wget", "nc", "netcat", "ssh", "scp", "ftp", "http://", "https://",
    ]
    .iter()
    .any(|needle| part == *needle || part.starts_with(needle))
}

#[derive(Debug)]
pub enum BoundaryError {
    Io(io::Error),
    InvalidCheckout(&'static str),
    InvalidArtifactPath(&'static str),
    InvalidCommand(&'static str),
    NotAllowlisted,
    NetworkDenied,
    InvalidLimits,
    TimedOut,
    OutputLimitExceeded,
    NonZeroExit(i32),
}

impl From<io::Error> for BoundaryError {
    fn from(value: io::Error) -> Self {
        Self::Io(value)
    }
}

#[derive(Debug, PartialEq, Eq)]
pub struct ExecutionResult {
    pub status: Option<i32>,
    pub timed_out: bool,
    pub stdout: Vec<u8>,
    pub stderr: Vec<u8>,
    pub artifacts: PathBuf,
}

pub struct ArtifactDir {
    path: Option<PathBuf>,
    #[cfg(unix)]
    parent_fd: RawFd,
    #[cfg(unix)]
    dir_fd: RawFd,
}
impl ArtifactDir {
    pub fn new(parent: &Path) -> Result<Self, BoundaryError> {
        validate_artifact_parent(parent)?;
        #[cfg(not(unix))]
        {
            fs::create_dir_all(parent)?;
            validate_artifact_parent(parent)?;
        }
        #[cfg(unix)]
        let parent_fd = open_or_create_artifact_parent_fd(parent)?;
        let mut attempt = 0u32;
        loop {
            let name = if attempt < 100 {
                format!("run-{attempt}")
            } else {
                format!(
                    "run-{}-{}",
                    std::process::id(),
                    NEXT_ARTIFACT_ID.fetch_add(1, Ordering::Relaxed)
                )
            };
            #[cfg(unix)]
            {
                let name_c = std::ffi::CString::new(name.as_str()).expect("run name has no NUL");
                let result = unsafe { libc::mkdirat(parent_fd, name_c.as_ptr(), 0o700) };
                if result == 0 {
                    let dir_fd = match open_directory_at(parent_fd, &name_c) {
                        Ok(fd) => fd,
                        Err(error) => {
                            let _ = unsafe {
                                libc::unlinkat(parent_fd, name_c.as_ptr(), libc::AT_REMOVEDIR)
                            };
                            close_fd(parent_fd);
                            return Err(error);
                        }
                    };
                    match same_directory_at(parent_fd, &name_c, dir_fd) {
                        Ok(true) => {}
                        Ok(false) => {
                            close_fd(dir_fd);
                            close_fd(parent_fd);
                            return Err(BoundaryError::InvalidArtifactPath(
                                "artifact directory was replaced during allocation",
                            ));
                        }
                        Err(error) => {
                            close_fd(dir_fd);
                            close_fd(parent_fd);
                            return Err(error);
                        }
                    }
                    return Ok(Self {
                        path: Some(parent.join(&name)),
                        parent_fd,
                        dir_fd,
                    });
                } else if io::Error::last_os_error().kind() == io::ErrorKind::AlreadyExists {
                    attempt = attempt.saturating_add(1);
                    continue;
                } else {
                    let error = io::Error::last_os_error();
                    close_fd(parent_fd);
                    return Err(error.into());
                }
            }
            #[cfg(not(unix))]
            {
                match fs::create_dir(parent.join(&name)) {
                    Ok(()) => {
                        return Ok(Self {
                            path: Some(parent.join(&name)),
                        })
                    }
                    Err(e) if e.kind() == io::ErrorKind::AlreadyExists => {
                        attempt = attempt.saturating_add(1);
                        continue;
                    }
                    Err(e) => return Err(e.into()),
                }
            }
        }
    }
    pub fn path(&self) -> &Path {
        self.path.as_deref().expect("artifact directory is active")
    }
    pub fn cleanup(mut self) -> Result<(), BoundaryError> {
        let path = self.path().to_path_buf();
        #[cfg(unix)]
        {
            self.remove_contents()?;
            remove_owned_dir_at(
                self.parent_fd,
                &path.file_name().unwrap().to_string_lossy(),
                self.dir_fd,
            )?;
            close_fd(self.dir_fd);
            close_fd(self.parent_fd);
        }
        #[cfg(not(unix))]
        {
            fs::remove_dir_all(path)?;
        }
        self.path.take();
        Ok(())
    }
    fn preserve(mut self) -> Result<PathBuf, BoundaryError> {
        let path = self.path.take().expect("artifact directory is active");
        #[cfg(unix)]
        if !same_directory(&path, self.dir_fd)? {
            self.path = Some(path);
            return Err(BoundaryError::InvalidArtifactPath(
                "artifact directory path no longer identifies the owned directory",
            ));
        }
        #[cfg(not(unix))]
        if !path.is_dir() {
            self.path = Some(path);
            return Err(BoundaryError::InvalidArtifactPath(
                "artifact directory path no longer identifies the owned directory",
            ));
        }
        #[cfg(unix)]
        {
            close_fd(self.dir_fd);
            close_fd(self.parent_fd);
        }
        Ok(path)
    }
    pub fn write_log(&self, name: &str, data: &[u8]) -> Result<(), BoundaryError> {
        if name.contains('/') || name.contains('\\') {
            return Err(BoundaryError::InvalidCommand("invalid artifact name"));
        }
        #[cfg(unix)]
        let mut file = unsafe {
            let name = std::ffi::CString::new(name)
                .map_err(|_| BoundaryError::InvalidCommand("invalid artifact name"))?;
            let fd = libc::openat(
                self.dir_fd,
                name.as_ptr(),
                libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL | libc::O_CLOEXEC | libc::O_NOFOLLOW,
                0o600,
            );
            if fd < 0 {
                return Err(io::Error::last_os_error().into());
            }
            std::fs::File::from_raw_fd(fd)
        };
        #[cfg(not(unix))]
        let mut file = OpenOptions::new()
            .create_new(true)
            .write(true)
            .open(self.path().join(name))?;
        file.write_all(data)?;
        Ok(())
    }

    #[cfg(unix)]
    fn remove_contents(&self) -> Result<(), BoundaryError> {
        remove_contents_at(self.dir_fd)
    }
}

#[cfg(unix)]
fn same_directory(path: &Path, fd: RawFd) -> Result<bool, BoundaryError> {
    let metadata = match fs::symlink_metadata(path) {
        Ok(metadata) => metadata,
        Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(false),
        Err(error) => return Err(error.into()),
    };
    if !metadata.is_dir() {
        return Ok(false);
    }
    let mut stat = unsafe { std::mem::zeroed::<libc::stat>() };
    if unsafe { libc::fstat(fd, &mut stat) } != 0 {
        return Err(io::Error::last_os_error().into());
    }
    use std::os::unix::fs::MetadataExt;
    Ok(metadata.dev() == stat.st_dev as u64 && metadata.ino() == stat.st_ino as u64)
}

#[cfg(unix)]
fn same_directory_at(
    parent_fd: RawFd,
    name: &std::ffi::CStr,
    dir_fd: RawFd,
) -> Result<bool, BoundaryError> {
    let mut path_stat = unsafe { std::mem::zeroed::<libc::stat>() };
    if unsafe {
        libc::fstatat(
            parent_fd,
            name.as_ptr(),
            &mut path_stat,
            libc::AT_SYMLINK_NOFOLLOW,
        )
    } != 0
    {
        return Err(io::Error::last_os_error().into());
    }
    let mut fd_stat = unsafe { std::mem::zeroed::<libc::stat>() };
    if unsafe { libc::fstat(dir_fd, &mut fd_stat) } != 0 {
        return Err(io::Error::last_os_error().into());
    }
    Ok(path_stat.st_dev == fd_stat.st_dev && path_stat.st_ino == fd_stat.st_ino)
}

impl Drop for ArtifactDir {
    fn drop(&mut self) {
        if let Some(path) = self.path.as_ref().cloned() {
            #[cfg(unix)]
            {
                let _ = self.remove_contents();
                let _ = remove_owned_dir_at(
                    self.parent_fd,
                    &path.file_name().unwrap().to_string_lossy(),
                    self.dir_fd,
                );
                close_fd(self.dir_fd);
                close_fd(self.parent_fd);
            }
            #[cfg(not(unix))]
            let _ = fs::remove_dir_all(path);
            self.path.take();
        }
    }
}

#[cfg(unix)]
fn open_directory_at(parent_fd: RawFd, name: &std::ffi::CStr) -> Result<RawFd, BoundaryError> {
    let fd = unsafe {
        libc::openat(
            parent_fd,
            name.as_ptr(),
            libc::O_RDONLY | libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_CLOEXEC,
        )
    };
    if fd < 0 {
        Err(io::Error::last_os_error().into())
    } else {
        Ok(fd)
    }
}

#[cfg(unix)]
fn remove_dir_at(parent_fd: RawFd, name: &str) -> Result<(), BoundaryError> {
    let name =
        std::ffi::CString::new(name).map_err(|_| io::Error::other("invalid artifact name"))?;
    let result = unsafe { libc::unlinkat(parent_fd, name.as_ptr(), libc::AT_REMOVEDIR) };
    if result == 0 || io::Error::last_os_error().kind() == io::ErrorKind::NotFound {
        Ok(())
    } else {
        Err(io::Error::last_os_error().into())
    }
}

#[cfg(unix)]
fn remove_owned_dir_at(parent_fd: RawFd, name: &str, dir_fd: RawFd) -> Result<(), BoundaryError> {
    let name_c =
        std::ffi::CString::new(name).map_err(|_| io::Error::other("invalid artifact name"))?;
    if !same_directory_at(parent_fd, &name_c, dir_fd)? {
        return Err(BoundaryError::InvalidArtifactPath(
            "artifact directory path no longer identifies the owned directory",
        ));
    }
    remove_dir_at(parent_fd, name)
}

#[cfg(unix)]
const MAX_CLEANUP_OPEN_FDS: usize = 32;
#[cfg(unix)]
const MAX_CLEANUP_ENTRIES: usize = 100_000;

#[cfg(unix)]
fn open_or_create_artifact_parent_fd(parent: &Path) -> Result<RawFd, BoundaryError> {
    if parent.as_os_str().is_empty() {
        return Err(BoundaryError::InvalidArtifactPath(
            "artifact parent path must not be empty",
        ));
    }
    let mut components = parent.components();
    let mut cur_fd = match components.next() {
        Some(Component::RootDir) => {
            let root = std::ffi::CString::new("/").expect("root path has no NUL");
            let fd = unsafe {
                libc::open(
                    root.as_ptr(),
                    libc::O_RDONLY | libc::O_DIRECTORY | libc::O_CLOEXEC,
                )
            };
            if fd < 0 {
                return Err(io::Error::last_os_error().into());
            }
            fd
        }
        Some(Component::CurDir) => {
            let dot = std::ffi::CString::new(".").expect("dot has no NUL");
            let fd = unsafe {
                libc::open(
                    dot.as_ptr(),
                    libc::O_RDONLY | libc::O_DIRECTORY | libc::O_CLOEXEC,
                )
            };
            if fd < 0 {
                return Err(io::Error::last_os_error().into());
            }
            fd
        }
        Some(Component::Normal(first)) => {
            let dot = std::ffi::CString::new(".").expect("dot has no NUL");
            let base_fd = unsafe {
                libc::open(
                    dot.as_ptr(),
                    libc::O_RDONLY | libc::O_DIRECTORY | libc::O_CLOEXEC,
                )
            };
            if base_fd < 0 {
                return Err(io::Error::last_os_error().into());
            }
            match step_or_create_dir_component(base_fd, first) {
                Ok(next_fd) => {
                    close_fd(base_fd);
                    next_fd
                }
                Err(error) => {
                    close_fd(base_fd);
                    return Err(error);
                }
            }
        }
        _ => {
            return Err(BoundaryError::InvalidArtifactPath(
                "artifact parent path contains invalid component",
            ));
        }
    };

    for component in components {
        match component {
            Component::CurDir => continue,
            Component::Normal(segment) => match step_or_create_dir_component(cur_fd, segment) {
                Ok(next_fd) => {
                    close_fd(cur_fd);
                    cur_fd = next_fd;
                }
                Err(error) => {
                    close_fd(cur_fd);
                    return Err(error);
                }
            },
            _ => {
                close_fd(cur_fd);
                return Err(BoundaryError::InvalidArtifactPath(
                    "artifact parent path contains parent traversal or invalid component",
                ));
            }
        }
    }
    Ok(cur_fd)
}

#[cfg(unix)]
fn step_or_create_dir_component(
    parent_fd: RawFd,
    segment: &std::ffi::OsStr,
) -> Result<RawFd, BoundaryError> {
    use std::os::unix::ffi::OsStrExt;
    let seg_c = std::ffi::CString::new(segment.as_bytes()).map_err(|_| {
        BoundaryError::InvalidArtifactPath("artifact parent component contains NUL")
    })?;
    let flags = libc::O_RDONLY | libc::O_DIRECTORY | libc::O_NOFOLLOW | libc::O_CLOEXEC;
    let fd = unsafe { libc::openat(parent_fd, seg_c.as_ptr(), flags) };
    if fd >= 0 {
        return Ok(fd);
    }
    let err = io::Error::last_os_error();
    match err.raw_os_error() {
        Some(libc::ENOENT) => {
            let mk = unsafe { libc::mkdirat(parent_fd, seg_c.as_ptr(), 0o700) };
            if mk != 0 {
                let mk_err = io::Error::last_os_error();
                if mk_err.kind() != io::ErrorKind::AlreadyExists {
                    return Err(mk_err.into());
                }
            }
            let fd2 = unsafe { libc::openat(parent_fd, seg_c.as_ptr(), flags) };
            if fd2 >= 0 {
                Ok(fd2)
            } else {
                let err2 = io::Error::last_os_error();
                if matches!(err2.raw_os_error(), Some(libc::ELOOP | libc::ENOTDIR)) {
                    Err(BoundaryError::InvalidArtifactPath(
                        "artifact parent component is a symlink or non-directory",
                    ))
                } else {
                    Err(err2.into())
                }
            }
        }
        Some(libc::ELOOP | libc::ENOTDIR) => Err(BoundaryError::InvalidArtifactPath(
            "artifact parent component is a symlink or non-directory",
        )),
        _ => Err(err.into()),
    }
}

#[cfg(unix)]
fn reopen_rel_dir(root_fd: RawFd, rel_path: &[std::ffi::CString]) -> Result<RawFd, BoundaryError> {
    let mut cur_fd = unsafe { libc::dup(root_fd) };
    if cur_fd < 0 {
        return Err(io::Error::last_os_error().into());
    }
    for segment in rel_path {
        match open_directory_at(cur_fd, segment) {
            Ok(next_fd) => {
                close_fd(cur_fd);
                cur_fd = next_fd;
            }
            Err(error) => {
                close_fd(cur_fd);
                return Err(error);
            }
        }
    }
    Ok(cur_fd)
}

#[cfg(unix)]
fn list_dir_entries(dir_fd: RawFd) -> Result<Vec<std::ffi::CString>, BoundaryError> {
    let duplicate = unsafe { libc::dup(dir_fd) };
    if duplicate < 0 {
        return Err(io::Error::last_os_error().into());
    }
    let directory = unsafe { libc::fdopendir(duplicate) };
    if directory.is_null() {
        let error = io::Error::last_os_error();
        close_fd(duplicate);
        return Err(error.into());
    }
    let mut names = Vec::new();
    loop {
        unsafe { *libc::__errno_location() = 0 };
        let entry = unsafe { libc::readdir(directory) };
        if entry.is_null() {
            let error = io::Error::last_os_error();
            unsafe { libc::closedir(directory) };
            return if error.raw_os_error() == Some(0) {
                Ok(names)
            } else {
                Err(error.into())
            };
        }
        let name = unsafe { std::ffi::CStr::from_ptr((*entry).d_name.as_ptr()) };
        if name.to_bytes() != b"." && name.to_bytes() != b".." {
            names.push(name.to_owned());
        }
    }
}

/// Iteratively removes all entries under `root_dir_fd` with bounded stack and
/// open file descriptors so deeply nested directories cannot overflow the
/// caller thread stack or exhaust file descriptors.
#[cfg(unix)]
fn remove_contents_at(root_dir_fd: RawFd) -> Result<(), BoundaryError> {
    struct Frame {
        name: Option<std::ffi::CString>,
        fd: Option<RawFd>,
        pending_dirs: Vec<std::ffi::CString>,
        scanned: bool,
    }

    let mut stack: Vec<Frame> = vec![Frame {
        name: None,
        fd: None,
        pending_dirs: Vec::new(),
        scanned: false,
    }];
    let mut rel_path: Vec<std::ffi::CString> = Vec::new();
    let mut open_fds: usize = 0;
    let mut entries_visited: usize = 0;

    let close_all = |stack: &mut Vec<Frame>| {
        for frame in stack.iter_mut() {
            if let Some(fd) = frame.fd.take() {
                close_fd(fd);
            }
        }
    };

    let result: Result<(), BoundaryError> = (|| {
        while let Some(top_idx) = stack.len().checked_sub(1) {
            let cur_fd = if top_idx == 0 {
                root_dir_fd
            } else {
                if stack[top_idx].fd.is_none() {
                    let reopened = reopen_rel_dir(root_dir_fd, &rel_path)?;
                    stack[top_idx].fd = Some(reopened);
                    open_fds += 1;
                }
                stack[top_idx].fd.expect("reopened fd")
            };

            if !stack[top_idx].scanned {
                stack[top_idx].scanned = true;
                let entries = list_dir_entries(cur_fd)?;
                let mut subdirs = Vec::new();
                for entry_name in entries {
                    entries_visited += 1;
                    if entries_visited > MAX_CLEANUP_ENTRIES {
                        return Err(io::Error::other(
                            "artifact cleanup exceeded maximum entry budget",
                        )
                        .into());
                    }
                    let rc = unsafe { libc::unlinkat(cur_fd, entry_name.as_ptr(), 0) };
                    if rc == 0 || io::Error::last_os_error().kind() == io::ErrorKind::NotFound {
                        continue;
                    }
                    let err = io::Error::last_os_error();
                    if matches!(err.raw_os_error(), Some(libc::EISDIR | libc::EPERM)) {
                        subdirs.push(entry_name);
                    } else {
                        return Err(err.into());
                    }
                }
                stack[top_idx].pending_dirs = subdirs;
            }

            if let Some(next_dir) = stack[top_idx].pending_dirs.pop() {
                if open_fds >= MAX_CLEANUP_OPEN_FDS {
                    for ancestor in stack.iter_mut().skip(1) {
                        if let Some(old_fd) = ancestor.fd.take() {
                            close_fd(old_fd);
                            open_fds = open_fds.saturating_sub(1);
                            break;
                        }
                    }
                }
                let child_fd = match open_directory_at(cur_fd, &next_dir) {
                    Ok(fd) => fd,
                    Err(BoundaryError::Io(err)) if err.kind() == io::ErrorKind::NotFound => {
                        continue;
                    }
                    Err(error) => return Err(error),
                };
                open_fds += 1;
                rel_path.push(next_dir.clone());
                stack.push(Frame {
                    name: Some(next_dir),
                    fd: Some(child_fd),
                    pending_dirs: Vec::new(),
                    scanned: false,
                });
                continue;
            }

            let finished = stack.pop().expect("non-empty stack");
            if let Some(fd) = finished.fd {
                close_fd(fd);
                open_fds = open_fds.saturating_sub(1);
            }
            if let Some(dir_name) = finished.name {
                rel_path.pop();
                let parent_idx = stack.len() - 1;
                let parent_fd = if parent_idx == 0 {
                    root_dir_fd
                } else {
                    if stack[parent_idx].fd.is_none() {
                        let reopened = reopen_rel_dir(root_dir_fd, &rel_path)?;
                        stack[parent_idx].fd = Some(reopened);
                        open_fds += 1;
                    }
                    stack[parent_idx].fd.expect("reopened parent fd")
                };
                let rc =
                    unsafe { libc::unlinkat(parent_fd, dir_name.as_ptr(), libc::AT_REMOVEDIR) };
                if rc != 0 && io::Error::last_os_error().kind() != io::ErrorKind::NotFound {
                    return Err(io::Error::last_os_error().into());
                }
            }
        }
        Ok(())
    })();

    close_all(&mut stack);
    result
}

#[cfg(unix)]
fn close_fd(fd: RawFd) {
    unsafe {
        libc::close(fd);
    }
}

#[cfg(unix)]
fn set_nonblocking(fd: RawFd) -> Result<(), BoundaryError> {
    let flags = unsafe { libc::fcntl(fd, libc::F_GETFL) };
    if flags < 0 {
        return Err(io::Error::last_os_error().into());
    }
    if unsafe { libc::fcntl(fd, libc::F_SETFL, flags | libc::O_NONBLOCK) } < 0 {
        return Err(io::Error::last_os_error().into());
    }
    Ok(())
}

fn validate_artifact_parent(parent: &Path) -> Result<(), BoundaryError> {
    if !parent.is_absolute() {
        return Err(BoundaryError::InvalidArtifactPath(
            "artifact parent must be an absolute path",
        ));
    }
    validate_path_components(parent, |message| {
        BoundaryError::InvalidArtifactPath(message)
    })
}

fn validate_path_components<E>(path: &Path, error: impl Fn(&'static str) -> E) -> Result<(), E> {
    let mut current = PathBuf::new();
    for component in path.components() {
        match component {
            Component::RootDir => current.push(component.as_os_str()),
            Component::Normal(part) => {
                current.push(part);
                if let Ok(metadata) = fs::symlink_metadata(&current) {
                    if metadata.file_type().is_symlink() {
                        return Err(error("path may not contain symlinks"));
                    }
                    if !metadata.is_dir() {
                        return Err(error("path components must be directories"));
                    }
                }
            }
            _ => return Err(error("path contains unsupported components")),
        }
    }
    Ok(())
}

pub fn validate_immutable_checkout(checkout: &Path) -> Result<PathBuf, BoundaryError> {
    if !checkout.is_absolute() {
        return Err(BoundaryError::InvalidCheckout(
            "checkout must be an absolute path",
        ));
    }
    validate_path_components(checkout, BoundaryError::InvalidCheckout)?;
    let root_metadata = fs::symlink_metadata(checkout)
        .map_err(|_| BoundaryError::InvalidCheckout("checkout must exist"))?;
    if root_metadata.file_type().is_symlink() {
        return Err(BoundaryError::InvalidCheckout(
            "checkout root may not be a symlink",
        ));
    }
    let canonical = checkout
        .canonicalize()
        .map_err(|_| BoundaryError::InvalidCheckout("checkout must exist"))?;
    let metadata = fs::symlink_metadata(&canonical)?;
    if !metadata.is_dir() {
        return Err(BoundaryError::InvalidCheckout(
            "checkout must be a directory",
        ));
    }
    let mut stack = vec![canonical.clone()];
    while let Some(dir) = stack.pop() {
        for entry in fs::read_dir(dir)? {
            let entry = entry?;
            let metadata = fs::symlink_metadata(entry.path())?;
            if metadata.file_type().is_symlink() {
                return Err(BoundaryError::InvalidCheckout(
                    "checkout may not contain symlinks",
                ));
            }
            if metadata.is_dir() {
                stack.push(entry.path());
            }
        }
    }
    Ok(canonical)
}

pub fn execute(
    checkout: &Path,
    command: &CommandSpec,
    policy: &SandboxPolicy,
    artifacts_parent: &Path,
    env: &BTreeMap<String, String>,
) -> Result<ExecutionResult, BoundaryError> {
    let checkout = validate_immutable_checkout(checkout)?;
    policy.validate(command)?;
    let artifacts = ArtifactDir::new(artifacts_parent)?;
    let run_token = next_run_token();
    let mut child = spawn(command, &checkout, policy.limits, env, &run_token)?;
    let started = Instant::now();
    let deadline = started + policy.limits.wall;
    let stdout = match child.stdout.take() {
        Some(stdout) => stdout,
        None => {
            let _ = terminate_tree(
                &mut child,
                &run_token,
                Instant::now() + CLEANUP_GRACE,
                false,
            );
            return Err(io::Error::other("stdout pipe missing").into());
        }
    };
    let stderr = match child.stderr.take() {
        Some(stderr) => stderr,
        None => {
            let _ = terminate_tree(
                &mut child,
                &run_token,
                Instant::now() + CLEANUP_GRACE,
                false,
            );
            return Err(io::Error::other("stderr pipe missing").into());
        }
    };
    let total = Arc::new(AtomicUsize::new(0));
    let exceeded = Arc::new(AtomicBool::new(false));
    #[cfg(unix)]
    if let Err(error) = set_nonblocking(stdout.as_raw_fd()) {
        let _ = terminate_tree(
            &mut child,
            &run_token,
            Instant::now() + CLEANUP_GRACE,
            false,
        );
        return Err(error);
    }
    #[cfg(unix)]
    if let Err(error) = set_nonblocking(stderr.as_raw_fd()) {
        let _ = terminate_tree(
            &mut child,
            &run_token,
            Instant::now() + CLEANUP_GRACE,
            false,
        );
        return Err(error);
    }
    let stdout_reader = start_reader(
        stdout,
        policy.limits.output_bytes,
        Arc::clone(&total),
        Arc::clone(&exceeded),
        deadline,
    );
    let stderr_reader = start_reader(
        stderr,
        policy.limits.output_bytes,
        Arc::clone(&total),
        Arc::clone(&exceeded),
        deadline,
    );
    let mut timed_out = false;
    let mut status = None;
    let mut tree_terminated = false;
    loop {
        if status.is_none() {
            if let Some(exit_status) = child.try_wait()? {
                status = Some(exit_status);
                timed_out |= started.elapsed() >= policy.limits.wall;
                // A direct child can exit while descendants retain either pipe.
                // End the whole run group before allowing monitoring to finish.
                terminate_tree(&mut child, &run_token, deadline + CLEANUP_GRACE, true)?;
                tree_terminated = true;
            }
        }
        if exceeded.load(Ordering::Acquire) && !tree_terminated {
            let cleanup_deadline = Instant::now() + CLEANUP_GRACE;
            match terminate_tree(&mut child, &run_token, cleanup_deadline, false) {
                Ok(Some(exit_status)) => status = Some(exit_status),
                Ok(None) => {}
                Err(BoundaryError::TimedOut) => {
                    spawn_reaper(child);
                    return Err(BoundaryError::TimedOut);
                }
                Err(error) => return Err(error),
            }
            tree_terminated = true;
        }
        if started.elapsed() >= policy.limits.wall && !tree_terminated {
            let cleanup_deadline = Instant::now() + CLEANUP_GRACE;
            match terminate_tree(&mut child, &run_token, cleanup_deadline, false) {
                Ok(Some(exit_status)) => status = Some(exit_status),
                Ok(None) => {}
                Err(BoundaryError::TimedOut) => {
                    spawn_reaper(child);
                    return Err(BoundaryError::TimedOut);
                }
                Err(error) => return Err(error),
            }
            timed_out = true;
            tree_terminated = true;
        }
        // Closing both pipes does not prove that the process group has exited:
        // a command may close its descriptors and continue running. Keep the
        // deadline active until the direct child has also been reaped.
        if status.is_some() && stdout_reader.is_finished() && stderr_reader.is_finished() {
            break;
        }
        if Instant::now() >= deadline + CLEANUP_GRACE {
            timed_out = true;
            break;
        }
        thread::sleep(Duration::from_millis(5));
    }
    let status = status.ok_or(BoundaryError::TimedOut)?;
    let (stdout, stderr) = join_readers(stdout_reader, stderr_reader, deadline)?;
    if exceeded.load(Ordering::Acquire) {
        return Err(BoundaryError::OutputLimitExceeded);
    }
    artifacts.write_log("stdout.log", &stdout)?;
    artifacts.write_log("stderr.log", &stderr)?;
    if !timed_out && !status.success() {
        return Err(BoundaryError::NonZeroExit(status.code().unwrap_or(-1)));
    }
    let artifact_path = artifacts.preserve()?;
    Ok(ExecutionResult {
        status: status.code(),
        timed_out,
        stdout,
        stderr,
        artifacts: artifact_path,
    })
}

struct ReaderResult {
    data: Vec<u8>,
    error: Option<io::Error>,
}

fn start_reader<R: Read + Send + 'static>(
    mut pipe: R,
    max: usize,
    total: Arc<AtomicUsize>,
    exceeded: Arc<AtomicBool>,
    deadline: Instant,
) -> thread::JoinHandle<ReaderResult> {
    thread::spawn(move || {
        let mut data = Vec::new();
        let mut buffer = [0_u8; 8192];
        loop {
            match pipe.read(&mut buffer) {
                Ok(0) => return ReaderResult { data, error: None },
                Ok(count) => {
                    let previous = total.fetch_add(count, Ordering::AcqRel);
                    if previous.saturating_add(count) > max {
                        exceeded.store(true, Ordering::Release);
                        return ReaderResult { data, error: None };
                    }
                    data.extend_from_slice(&buffer[..count]);
                }
                Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => {
                    if Instant::now() >= deadline {
                        return ReaderResult { data, error: None };
                    }
                    thread::sleep(Duration::from_millis(1));
                }
                Err(error) => {
                    return ReaderResult {
                        data,
                        error: Some(error),
                    }
                }
            }
        }
    })
}

fn join_readers(
    stdout: thread::JoinHandle<ReaderResult>,
    stderr: thread::JoinHandle<ReaderResult>,
    deadline: Instant,
) -> Result<(Vec<u8>, Vec<u8>), BoundaryError> {
    let handles = [stdout, stderr];
    while !handles.iter().all(thread::JoinHandle::is_finished) {
        if Instant::now() >= deadline {
            return Err(BoundaryError::TimedOut);
        }
        thread::sleep(Duration::from_millis(1));
    }
    let mut results = handles.into_iter().map(|handle| {
        handle
            .join()
            .map_err(|_| io::Error::other("output reader panicked"))
    });
    let stdout = results.next().expect("stdout reader exists")?;
    let stderr = results.next().expect("stderr reader exists")?;
    let stdout = match stdout.error {
        Some(error) => return Err(error.into()),
        None => stdout.data,
    };
    let stderr = match stderr.error {
        Some(error) => return Err(error.into()),
        None => stderr.data,
    };
    Ok((stdout, stderr))
}

const RUN_TOKEN_ENV: &str = "VERIFORGE_SANDBOX_RUN_TOKEN";
static NEXT_RUN_TOKEN_ID: AtomicUsize = AtomicUsize::new(1);

const TRUSTED_EXECUTABLE_DIRS: &[&str] = &["/usr/local/bin", "/usr/bin", "/bin"];
const TRUSTED_CHILD_PATH: &str = "/usr/local/bin:/usr/bin:/bin";
const FORBIDDEN_CALLER_ENV_KEYS: &[&str] = &[
    "PATH",
    "LD_PRELOAD",
    "LD_LIBRARY_PATH",
    "LD_AUDIT",
    "LD_DYNAMIC_WEAK",
    "DYLD_INSERT_LIBRARIES",
    "DYLD_LIBRARY_PATH",
    "DYLD_FRAMEWORK_PATH",
    "BASH_ENV",
    "ENV",
    "IFS",
    "VERIFORGE_SANDBOX_RUN_TOKEN",
];

fn next_run_token() -> String {
    let seq = NEXT_RUN_TOKEN_ID.fetch_add(1, Ordering::Relaxed);
    let nanos = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or(0);
    format!("vf-{}-{}-{}", std::process::id(), seq, nanos)
}

fn validate_caller_env(env: &BTreeMap<String, String>) -> Result<(), BoundaryError> {
    for key in env.keys() {
        let upper = key.to_ascii_uppercase();
        if FORBIDDEN_CALLER_ENV_KEYS.contains(&upper.as_str()) {
            return Err(BoundaryError::InvalidCommand(
                "caller environment may not override executable search or loader variables",
            ));
        }
    }
    Ok(())
}

/// Resolves an allowlisted bare program name against fixed trusted system
/// directories only — never the caller-supplied `PATH` — so untrusted search
/// paths cannot substitute an unapproved binary.
fn resolve_trusted_executable(program: &str) -> Result<PathBuf, BoundaryError> {
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        for dir in TRUSTED_EXECUTABLE_DIRS {
            let candidate = Path::new(dir).join(program);
            if let Ok(meta) = fs::metadata(&candidate) {
                if meta.is_file() && (meta.permissions().mode() & 0o111 != 0) {
                    return Ok(candidate);
                }
            }
        }
        Err(io::Error::new(
            io::ErrorKind::NotFound,
            "allowlisted program not found in trusted executable directories",
        )
        .into())
    }
    #[cfg(not(unix))]
    {
        Ok(PathBuf::from(program))
    }
}

#[cfg(target_os = "linux")]
fn kill_detached_run_descendants(root_pid: libc::pid_t, run_token: &str) {
    let self_pid = std::process::id() as libc::pid_t;
    let needle = format!("{RUN_TOKEN_ENV}={run_token}");
    let needle_bytes = needle.as_bytes();
    let euid = unsafe { libc::geteuid() };

    for _ in 0..3 {
        let mut parent_map: Vec<(libc::pid_t, libc::pid_t)> = Vec::new();
        let mut tagged_pids: Vec<libc::pid_t> = Vec::new();

        let Ok(entries) = fs::read_dir("/proc") else {
            break;
        };
        for entry in entries.flatten() {
            let Some(name) = entry.file_name().to_str().map(str::to_owned) else {
                continue;
            };
            let Ok(pid) = name.parse::<libc::pid_t>() else {
                continue;
            };
            if pid <= 1 || pid == self_pid {
                continue;
            }
            let proc_dir = entry.path();
            if let Ok(meta) = fs::metadata(&proc_dir) {
                use std::os::unix::fs::MetadataExt;
                if meta.uid() != euid {
                    continue;
                }
            } else {
                continue;
            }
            if let Ok(stat) = fs::read_to_string(proc_dir.join("stat")) {
                if let Some(rparen) = stat.rfind(')') {
                    let fields: Vec<&str> = stat[rparen + 1..].split_whitespace().collect();
                    if fields.len() >= 2 {
                        if let Ok(ppid) = fields[1].parse::<libc::pid_t>() {
                            parent_map.push((pid, ppid));
                        }
                    }
                }
            }
            if let Ok(environ) = fs::read(proc_dir.join("environ")) {
                if environ.split(|&b| b == 0).any(|kv| kv == needle_bytes) {
                    tagged_pids.push(pid);
                }
            }
        }

        let mut to_kill: std::collections::BTreeSet<libc::pid_t> =
            tagged_pids.into_iter().collect();
        let mut frontier: Vec<libc::pid_t> = to_kill.iter().copied().collect();
        frontier.push(root_pid);
        while let Some(parent) = frontier.pop() {
            for &(pid, ppid) in &parent_map {
                if ppid == parent && pid != self_pid && to_kill.insert(pid) {
                    frontier.push(pid);
                }
            }
        }
        to_kill.remove(&self_pid);
        if to_kill.is_empty() {
            break;
        }
        let mut killed_any = false;
        for pid in to_kill {
            if unsafe { libc::kill(pid, libc::SIGKILL) } == 0 {
                killed_any = true;
            }
        }
        if !killed_any {
            break;
        }
        thread::sleep(Duration::from_millis(2));
    }
}

fn terminate_tree(
    child: &mut Child,
    run_token: &str,
    deadline: Instant,
    already_reaped: bool,
) -> Result<Option<std::process::ExitStatus>, BoundaryError> {
    #[cfg(unix)]
    {
        let raw_pid = child.id() as libc::pid_t;
        let pgid = -raw_pid;
        // Kill the child's process group first, then sweep any descendants that
        // detached into a separate session or process group (e.g. via setsid).
        if unsafe { libc::kill(pgid, libc::SIGKILL) } != 0 {
            let error = io::Error::last_os_error();
            if error.raw_os_error() != Some(libc::ESRCH) {
                return Err(error.into());
            }
        }
        #[cfg(target_os = "linux")]
        kill_detached_run_descendants(raw_pid, run_token);
        #[cfg(not(target_os = "linux"))]
        let _ = run_token;
    }
    #[cfg(not(unix))]
    {
        let _ = run_token;
        if !already_reaped {
            child.kill()?;
        }
    }
    if already_reaped {
        return Ok(None);
    }
    loop {
        if let Some(status) = child.try_wait()? {
            #[cfg(target_os = "linux")]
            kill_detached_run_descendants(child.id() as libc::pid_t, run_token);
            return Ok(Some(status));
        }
        if Instant::now() >= deadline {
            return Err(BoundaryError::TimedOut);
        }
        thread::sleep(Duration::from_millis(1));
    }
}

fn spawn_reaper(mut child: Child) {
    let _ = thread::Builder::new()
        .name("sandbox-child-reaper".to_owned())
        .spawn(move || loop {
            match child.try_wait() {
                Ok(Some(_)) | Err(_) => break,
                Ok(None) => thread::sleep(Duration::from_millis(10)),
            }
        });
}

fn spawn(
    command: &CommandSpec,
    checkout: &Path,
    limits: ResourceLimits,
    env: &BTreeMap<String, String>,
    run_token: &str,
) -> Result<Child, BoundaryError> {
    validate_caller_env(env)?;
    let executable = resolve_trusted_executable(&command.program)?;
    let mut process = Command::new(&executable);
    process
        .args(&command.args)
        .current_dir(checkout)
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .env_clear()
        .envs(env)
        .env("PATH", TRUSTED_CHILD_PATH)
        .env(RUN_TOKEN_ENV, run_token);
    #[cfg(unix)]
    {
        use std::os::unix::process::CommandExt;
        unsafe {
            process.pre_exec(move || {
                if libc::setpgid(0, 0) != 0 {
                    return Err(io::Error::last_os_error());
                }
                #[cfg(target_os = "linux")]
                {
                    let _ = libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0);
                    let _ = libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL, 0, 0, 0);
                }
                // These are best-effort local limits; a production runner must also use cgroups.
                let cpu = limits.cpu.as_secs().max(1) as libc::rlim_t;
                let memory = limits.memory_bytes as libc::rlim_t;
                let cpu_limit = libc::rlimit {
                    rlim_cur: cpu,
                    rlim_max: cpu,
                };
                let memory_limit = libc::rlimit {
                    rlim_cur: memory,
                    rlim_max: memory,
                };
                if libc::setrlimit(libc::RLIMIT_CPU, &cpu_limit) != 0
                    || libc::setrlimit(libc::RLIMIT_AS, &memory_limit) != 0
                {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
    }
    Ok(process.spawn()?)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{fs, time::Duration};

    fn policy(command: CommandSpec) -> SandboxPolicy {
        SandboxPolicy {
            allowed: vec![command],
            network: NetworkPolicy::Deny,
            limits: ResourceLimits {
                wall: Duration::from_millis(100),
                ..Default::default()
            },
        }
    }

    #[test]
    fn exact_argv_is_allowlisted_and_shell_metacharacters_do_not_execute() {
        let allowed = CommandSpec::argv("printf", ["ok"]);
        let p = policy(allowed.clone());
        assert!(p.validate(&allowed).is_ok());
        assert!(matches!(
            p.validate(&CommandSpec::argv("printf", ["ok; touch escaped"])),
            Err(BoundaryError::NotAllowlisted)
        ));
    }

    #[test]
    fn network_is_denied_by_default_even_if_command_is_allowlisted() {
        let command = CommandSpec::argv("curl", ["https://example.invalid"]);
        let p = policy(command.clone());
        assert!(matches!(
            p.validate(&command),
            Err(BoundaryError::NetworkDenied)
        ));
    }

    #[test]
    fn symlinked_checkout_is_rejected() {
        let root = std::env::temp_dir().join(format!("vf-checkout-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("real")).unwrap();
        #[cfg(unix)]
        std::os::unix::fs::symlink(root.join("real"), root.join("link")).unwrap();
        #[cfg(unix)]
        assert!(validate_immutable_checkout(&root).is_err());
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn execution_captures_logs_and_preserves_success_artifacts() {
        let root = std::env::temp_dir().join(format!("vf-run-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("printf", ["ok"]);
        let p = policy(command.clone());
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert_eq!(result.stdout, b"ok");
        assert!(result.artifacts.join("stdout.log").exists());
        let artifact_path = result.artifacts.clone();
        assert!(artifact_path.exists());
        fs::remove_dir_all(&artifact_path).unwrap();
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn spawn_failure_removes_allocated_artifacts() {
        let root = std::env::temp_dir().join(format!("vf-spawn-failure-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv(
            "veriforge-command-does-not-exist",
            std::iter::empty::<&str>(),
        );
        let p = policy(command.clone());
        assert!(matches!(
            execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()),
            Err(BoundaryError::Io(_))
        ));
        assert!(!artifacts.join("run-0").exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn nonzero_exit_removes_partial_artifacts() {
        let root = std::env::temp_dir().join(format!("vf-failed-run-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sh", ["-c", "printf output; exit 7"]);
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        assert!(matches!(
            execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()),
            Err(BoundaryError::NonZeroExit(7))
        ));
        assert!(!artifacts.join("run-0").exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn wall_timeout_kills_a_long_running_allowlisted_command() {
        let root = std::env::temp_dir().join(format!("vf-timeout-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sleep", ["2"]);
        let mut p = policy(command.clone());
        p.limits.wall = Duration::from_millis(20);
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert!(result.timed_out);
        fs::remove_dir_all(result.artifacts).unwrap();
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(unix)]
    #[test]
    fn checkout_root_symlink_is_rejected() {
        let root = std::env::temp_dir().join(format!("vf-root-link-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("real")).unwrap();
        std::os::unix::fs::symlink(root.join("real"), root.join("link")).unwrap();
        assert!(matches!(
            validate_immutable_checkout(&root.join("link")),
            Err(BoundaryError::InvalidCheckout(_))
        ));
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(unix)]
    #[test]
    fn artifact_symlink_parent_is_rejected() {
        let root = std::env::temp_dir().join(format!("vf-artifact-link-{}", std::process::id()));
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("real")).unwrap();
        std::os::unix::fs::symlink(root.join("real"), root.join("link")).unwrap();
        assert!(matches!(
            ArtifactDir::new(&root.join("link")),
            Err(BoundaryError::InvalidArtifactPath(_))
        ));
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(unix)]
    #[test]
    fn artifact_handles_survive_parent_replacement_without_touching_replacement() {
        let root = std::env::temp_dir().join(format!("vf-artifact-replace-{}", std::process::id()));
        let parent = root.join("artifacts");
        let moved_parent = root.join("moved-artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&parent).unwrap();

        let artifact = ArtifactDir::new(&parent).unwrap();
        fs::rename(&parent, &moved_parent).unwrap();
        fs::create_dir(&parent).unwrap();
        artifact.write_log("stdout.log", b"stable").unwrap();
        assert!(!parent.join("run-0/stdout.log").exists());
        artifact.cleanup().unwrap();
        assert!(!moved_parent.join("run-0").exists());
        assert!(parent.exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn partial_log_write_failure_releases_artifact_slot() {
        let root =
            std::env::temp_dir().join(format!("vf-artifact-log-failure-{}", std::process::id()));
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&artifacts).unwrap();

        let artifact = ArtifactDir::new(&artifacts).unwrap();
        artifact.write_log("stdout.log", b"partial").unwrap();
        assert!(artifact.write_log("stdout.log", b"duplicate").is_err());
        let run_path = artifact.path().to_path_buf();
        drop(artifact);
        assert!(!run_path.exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn cleanup_removes_unexpected_nested_entries_without_following_them() {
        let root = std::env::temp_dir().join(format!("vf-artifact-nested-{}", std::process::id()));
        let artifacts = root.join("artifacts");
        let outside = root.join("outside");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&artifacts).unwrap();
        fs::create_dir_all(&outside).unwrap();
        fs::write(outside.join("keep.txt"), b"keep").unwrap();

        let artifact = ArtifactDir::new(&artifacts).unwrap();
        let nested = artifact.path().join("nested");
        fs::create_dir(&nested).unwrap();
        fs::write(nested.join("stray.txt"), b"stray").unwrap();
        std::os::unix::fs::symlink(&outside, nested.join("outside-link")).unwrap();
        let run_path = artifact.path().to_path_buf();
        drop(artifact);

        assert!(!run_path.exists());
        assert_eq!(fs::read(outside.join("keep.txt")).unwrap(), b"keep");
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn preserve_rejects_path_after_parent_replacement() {
        let root =
            std::env::temp_dir().join(format!("vf-artifact-preserve-{}", std::process::id()));
        let parent = root.join("artifacts");
        let moved_parent = root.join("moved-artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&parent).unwrap();

        let artifact = ArtifactDir::new(&parent).unwrap();
        fs::rename(&parent, &moved_parent).unwrap();
        fs::create_dir(&parent).unwrap();
        assert!(matches!(
            artifact.preserve(),
            Err(BoundaryError::InvalidArtifactPath(_))
        ));
        assert!(!moved_parent.join("run-0").exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn cleanup_does_not_remove_replacement_at_owned_name() {
        let root =
            std::env::temp_dir().join(format!("vf-artifact-name-replace-{}", std::process::id()));
        let parent = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&parent).unwrap();

        let artifact = ArtifactDir::new(&parent).unwrap();
        let path = artifact.path().to_path_buf();
        let replacement = path.with_file_name("replacement");
        fs::rename(&path, &replacement).unwrap();
        fs::create_dir(&path).unwrap();
        fs::write(path.join("must-stay.txt"), b"replacement").unwrap();
        drop(artifact);

        assert_eq!(
            fs::read(path.join("must-stay.txt")).unwrap(),
            b"replacement"
        );
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn output_is_rejected_while_process_is_running() {
        let root = std::env::temp_dir().join(format!("vf-output-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sh", ["-c", "printf 0123456789; sleep 2"]);
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        p.limits.output_bytes = 4;
        assert!(matches!(
            execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()),
            Err(BoundaryError::OutputLimitExceeded)
        ));
        assert!(!artifacts.join("run-0").exists());
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn repeated_failed_runs_release_artifact_slots() {
        let root = std::env::temp_dir().join(format!("vf-failed-slots-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();

        let nonzero = CommandSpec::argv("sh", ["-c", "exit 7"]);
        let mut nonzero_policy = policy(nonzero.clone());
        nonzero_policy.network = NetworkPolicy::Allow;
        for _ in 0..105 {
            assert!(matches!(
                execute(
                    &checkout,
                    &nonzero,
                    &nonzero_policy,
                    &artifacts,
                    &BTreeMap::new()
                ),
                Err(BoundaryError::NonZeroExit(7))
            ));
        }

        let output = CommandSpec::argv("sh", ["-c", "printf 0123456789"]);
        let mut output_policy = policy(output.clone());
        output_policy.network = NetworkPolicy::Allow;
        output_policy.limits.output_bytes = 4;
        for _ in 0..105 {
            assert!(matches!(
                execute(
                    &checkout,
                    &output,
                    &output_policy,
                    &artifacts,
                    &BTreeMap::new()
                ),
                Err(BoundaryError::OutputLimitExceeded)
            ));
        }

        let success = CommandSpec::argv("printf", ["ok"]);
        let success_result = execute(
            &checkout,
            &success,
            &policy(success.clone()),
            &artifacts,
            &BTreeMap::new(),
        )
        .unwrap();
        assert_eq!(success_result.artifacts.file_name().unwrap(), "run-0");
        fs::remove_dir_all(success_result.artifacts).unwrap();
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn descendant_held_pipes_do_not_extend_wall_deadline() {
        let root = std::env::temp_dir().join(format!("vf-reader-deadline-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sh", ["-c", "sleep 2 & exit 0"]);
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        p.limits.wall = Duration::from_millis(40);
        let started = Instant::now();
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert_eq!(result.status, Some(0));
        assert!(started.elapsed() < Duration::from_millis(300));
        fs::remove_dir_all(result.artifacts).unwrap();
        fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn artifact_allocator_falls_back_after_legacy_slots_are_occupied() {
        let root = std::env::temp_dir().join(format!("vf-artifact-slots-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        for attempt in 0..100 {
            fs::create_dir_all(artifacts.join(format!("run-{attempt}"))).unwrap();
        }
        let command = CommandSpec::argv("printf", ["ok"]);
        let result = execute(
            &checkout,
            &command,
            &policy(command.clone()),
            &artifacts,
            &BTreeMap::new(),
        )
        .unwrap();
        assert_ne!(result.artifacts.file_name().unwrap(), "run-0");
        assert!(result.artifacts.join("stdout.log").exists());
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    #[test]
    fn closed_output_pipes_do_not_bypass_wall_deadline() {
        let root = std::env::temp_dir().join(format!("vf-closed-pipes-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sh", ["-c", "exec 1>&- 2>&-; sleep 2"]);
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        p.limits.wall = Duration::from_millis(20);
        let started = Instant::now();
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert!(result.timed_out);
        assert!(started.elapsed() < Duration::from_secs(1));
        fs::remove_dir_all(result.artifacts).unwrap();
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn nonzero_exit_is_reported() {
        let root = std::env::temp_dir().join(format!("vf-exit-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv("sh", ["-c", "exit 7"]);
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        assert!(matches!(
            execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()),
            Err(BoundaryError::NonZeroExit(7))
        ));
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(unix)]
    #[test]
    fn direct_exit_does_not_leave_a_descendant_holding_output_pipes() {
        let root = std::env::temp_dir().join(format!("vf-direct-exit-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let pid_file = checkout.join("child.pid");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv(
            "sh",
            ["-c", "sleep 2 & child=$!; echo $child > child.pid; exit 0"],
        );
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert_eq!(result.status, Some(0));
        let child_pid: libc::pid_t = fs::read_to_string(pid_file)
            .unwrap()
            .trim()
            .parse()
            .unwrap();
        // A descendant killed with the process group can briefly be a zombie
        // until the sandbox host reaps it. Treat that state as terminated;
        // requiring kill(2) to fail would make this regression test flaky.
        assert!(!process_is_live(child_pid));
        fs::remove_dir_all(root).unwrap();
    }

    #[cfg(unix)]
    fn process_is_live(pid: libc::pid_t) -> bool {
        if unsafe { libc::kill(pid, 0) } != 0 {
            return false;
        }
        #[cfg(target_os = "linux")]
        {
            let stat = match fs::read_to_string(format!("/proc/{pid}/stat")) {
                Ok(stat) => stat,
                Err(_) => return false,
            };
            // /proc/<pid>/stat field 3 is the single-character process state.
            stat.split_whitespace().nth(2) != Some("Z")
        }
        #[cfg(not(target_os = "linux"))]
        {
            true
        }
    }

    #[cfg(unix)]
    #[test]
    fn wall_timeout_kills_process_group_descendants() {
        let root = std::env::temp_dir().join(format!("vf-tree-timeout-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let pid_file = checkout.join("child.pid");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();
        let command = CommandSpec::argv(
            "sh",
            ["-c", "sleep 2 & child=$!; echo $child > child.pid; wait"],
        );
        let mut p = policy(command.clone());
        p.network = NetworkPolicy::Allow;
        p.limits.wall = Duration::from_millis(30);
        let result = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new()).unwrap();
        assert!(result.timed_out);
        let child_pid: libc::pid_t = fs::read_to_string(&pid_file)
            .unwrap()
            .trim()
            .parse()
            .unwrap();
        for _ in 0..20 {
            if !process_is_live(child_pid) {
                break;
            }
            std::thread::sleep(Duration::from_millis(5));
        }
        assert!(!process_is_live(child_pid));
        fs::remove_dir_all(result.artifacts).unwrap();
        let _ = fs::remove_dir_all(root);
    }

    #[test]
    fn zero_resource_limits_are_rejected_before_spawn() {
        let command = CommandSpec::argv("printf", ["ok"]);
        let mut p = policy(command.clone());
        p.limits.memory_bytes = 0;
        assert!(matches!(
            p.validate(&command),
            Err(BoundaryError::InvalidLimits)
        ));
    }

    #[cfg(unix)]
    #[test]
    fn caller_path_override_is_rejected_and_cannot_shadow_allowlisted_binary() {
        let root = std::env::temp_dir().join(format!("vf-path-override-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();

        let command = CommandSpec::argv("printf", ["ok"]);
        let p = policy(command.clone());
        let mut env = BTreeMap::new();
        env.insert("PATH".to_owned(), checkout.display().to_string());
        assert!(matches!(
            execute(&checkout, &command, &p, &artifacts, &env),
            Err(BoundaryError::InvalidCommand(_))
        ));
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(unix)]
    #[test]
    fn iterative_artifact_cleanup_handles_deeply_nested_directories() {
        let root = std::env::temp_dir().join(format!("vf-deep-cleanup-{}", std::process::id()));
        let artifacts = root.join("artifacts");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&artifacts).unwrap();

        let artifact = ArtifactDir::new(&artifacts).unwrap();
        let run_path = artifact.path().to_path_buf();
        let mut cur = run_path.clone();
        for i in 0..80 {
            cur = cur.join(format!("d{i}"));
            fs::create_dir(&cur).unwrap();
        }
        fs::write(cur.join("leaf.txt"), b"leaf").unwrap();
        drop(artifact);

        assert!(!run_path.exists());
        let _ = fs::remove_dir_all(root);
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn detached_setsid_descendant_is_terminated_on_timeout() {
        let root = std::env::temp_dir().join(format!("vf-detached-child-{}", std::process::id()));
        let checkout = root.join("checkout");
        let artifacts = root.join("artifacts");
        let pid_file = root.join("detached.pid");
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(&checkout).unwrap();

        let script = format!(
            "setsid sleep 30 </dev/null >/dev/null 2>&1 & echo $! > {}; sleep 30",
            pid_file.display()
        );
        let command = CommandSpec::argv("sh", ["-c", &script]);
        let mut p = policy(command.clone());
        p.limits.wall = Duration::from_millis(250);
        let res = execute(&checkout, &command, &p, &artifacts, &BTreeMap::new());
        assert!(res.is_ok() || matches!(res, Err(BoundaryError::TimedOut)));
        if let Ok(pid_text) = fs::read_to_string(&pid_file) {
            if let Ok(pid) = pid_text.trim().parse::<libc::pid_t>() {
                thread::sleep(Duration::from_millis(50));
                let alive = unsafe { libc::kill(pid, 0) } == 0;
                assert!(!alive, "detached setsid child {pid} survived run timeout");
            }
        }
        let _ = fs::remove_dir_all(root);
    }
}
