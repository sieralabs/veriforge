//! Key lookup for the sorted block index.

/// Returns the position of `key` in the ascending slice, or the index where
/// it would be inserted.
pub fn locate(keys: &[u64], key: u64) -> usize {
    let mut lo = 0usize;
    let mut hi = keys.len();

    while lo < hi {
        let mid = lo + (hi - lo) / 2;
        if keys[mid] < key {
            lo = mid;
        } else {
            hi = mid;
        }
    }

    lo
}

/// Inserts `key` into the sorted slice, keeping the order and avoiding
/// duplicates.
pub fn insert(keys: &mut Vec<u64>, key: u64) {
    let at = locate(keys, key);
    if keys.get(at) != Some(&key) {
        keys.insert(at, key);
    }
}
