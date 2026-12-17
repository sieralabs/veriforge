//! Daily log rotation for the ingestion service.

use std::fs::{self, File, OpenOptions};
use std::io::{self, Write};
use std::path::PathBuf;
use std::time::{SystemTime, UNIX_EPOCH};

pub struct Rotator {
    active: PathBuf,
    archive_dir: PathBuf,
    max_bytes: u64,
    written: u64,
}

impl Rotator {
    pub fn new(active: PathBuf, archive_dir: PathBuf, max_bytes: u64) -> io::Result<Self> {
        if max_bytes == 0 {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "max_bytes must be positive",
            ));
        }
        fs::create_dir_all(&archive_dir)?;
        let written = fs::metadata(&active).map(|m| m.len()).unwrap_or(0);
        Ok(Self {
            active,
            archive_dir,
            max_bytes,
            written,
        })
    }

    pub fn write_line(&mut self, line: &str) -> io::Result<()> {
        let mut file = OpenOptions::new()
            .create(true)
            .append(true)
            .open(&self.active)?;
        file.write_all(line.as_bytes())?;
        file.write_all(b"\n")?;

        self.written += line.len() as u64 + 1;
        if self.written >= self.max_bytes {
            drop(file);
            self.rotate()?;
            self.written = 0;
        }
        Ok(())
    }

    fn rotate(&mut self) -> io::Result<()> {
        let stamp = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|elapsed| elapsed.as_nanos())
            .unwrap_or(0);
        let archive = self.archive_dir.join(format!("ingest-{stamp}.log"));
        let _ = fs::rename(&self.active, &archive);
        File::create(&self.active)?;
        Ok(())
    }
}
