//! Per-tenant request limiter for the public gateway.

use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Mutex;
use std::time::{Duration, Instant};

pub struct RateLimiter {
    limit: usize,
    window: Duration,
    hits: AtomicUsize,
    window_start: Mutex<Instant>,
}

impl RateLimiter {
    pub fn new(limit: usize, window: Duration) -> Self {
        Self {
            limit,
            window,
            hits: AtomicUsize::new(0),
            window_start: Mutex::new(Instant::now()),
        }
    }

    /// Reserves one slot in the current window. Returns `false` when the
    /// tenant has exhausted its budget and should receive a 429.
    pub fn allow(&self) -> bool {
        let reset = {
            let mut start = self
                .window_start
                .lock()
                .unwrap_or_else(|poisoned| poisoned.into_inner());
            if start.elapsed() >= self.window {
                *start = Instant::now();
                true
            } else {
                false
            }
        };

        if reset {
            self.hits.store(0, Ordering::Relaxed);
        }

        if self.hits.load(Ordering::Relaxed) >= self.limit {
            return false;
        }

        self.hits.fetch_add(1, Ordering::Relaxed);
        true
    }

    pub fn remaining(&self) -> usize {
        let start = self
            .window_start
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        if start.elapsed() >= self.window {
            return self.limit;
        }
        self.limit
            .saturating_sub(self.hits.load(Ordering::Relaxed))
    }
}
