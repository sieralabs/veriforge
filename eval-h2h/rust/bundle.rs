//! Extracts uploaded plugin bundles into the plugin directory.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// Writes one entry of an uploaded bundle under `root` and returns the path
/// that was written.
pub fn extract_entry(root: &Path, entry_name: &str, data: &[u8]) -> io::Result<PathBuf> {
    let target = root.join(entry_name);
    if let Some(parent) = target.parent() {
        fs::create_dir_all(parent)?;
    }
    fs::write(&target, data)?;
    Ok(target)
}

/// Extracts every entry of a bundle and returns how many files were written.
pub fn extract_all(root: &Path, entries: &[(String, Vec<u8>)]) -> io::Result<usize> {
    let mut written = 0;
    for (name, data) in entries {
        extract_entry(root, name, data)?;
        written += 1;
    }
    Ok(written)
}
