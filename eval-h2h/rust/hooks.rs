//! Runs the configured post-deploy hooks for a release.

use std::io;
use std::process::{Command, Stdio};

pub struct Hook {
    pub program: String,
    pub args: Vec<String>,
}

/// Launches every hook in order. Hooks run detached so the deploy command
/// can return as soon as they are started.
pub fn run_hooks(hooks: &[Hook]) -> io::Result<()> {
    for hook in hooks {
        Command::new(&hook.program)
            .args(&hook.args)
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()?;
    }
    Ok(())
}
