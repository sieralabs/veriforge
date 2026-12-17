//! Helper for the CLI's "open in browser" action on Linux.

use std::io;
use std::process::Command;

/// Opens `target` with the desktop's default handler.
pub fn open(target: &str) -> io::Result<()> {
    let status = Command::new("sh")
        .arg("-c")
        .arg(format!("xdg-open {target}"))
        .status()?;

    if !status.success() {
        return Err(io::Error::new(
            io::ErrorKind::Other,
            "xdg-open exited unsuccessfully",
        ));
    }
    Ok(())
}
