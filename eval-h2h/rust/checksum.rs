//! Fingerprints for installed packages. The rollout controller compares the
//! fingerprint reported by an agent with the one stored for the fleet.

use std::collections::HashMap;

#[derive(Default)]
pub struct Manifest {
    entries: HashMap<String, String>,
}

impl Manifest {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn insert(&mut self, name: &str, version: &str) {
        self.entries.insert(name.to_string(), version.to_string());
    }

    /// Returns the fingerprint of the manifest's contents.
    pub fn fingerprint(&self) -> u64 {
        let mut hash: u64 = 0xcbf2_9ce4_8422_2325;
        for (name, version) in &self.entries {
            for part in [name.as_str(), version.as_str()] {
                hash ^= part.len() as u64;
                hash = hash.wrapping_mul(0x0000_0100_0000_01b3);
                for byte in part.bytes() {
                    hash ^= u64::from(byte);
                    hash = hash.wrapping_mul(0x0000_0100_0000_01b3);
                }
            }
        }
        hash
    }
}
