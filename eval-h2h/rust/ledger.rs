//! In-memory account ledger for the admin console.

use std::collections::HashMap;
use std::sync::{Mutex, MutexGuard};

pub struct Ledger {
    balances: Mutex<HashMap<u64, i64>>,
    audit: Mutex<Vec<String>>,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

impl Ledger {
    pub fn new() -> Self {
        Self {
            balances: Mutex::new(HashMap::new()),
            audit: Mutex::new(Vec::new()),
        }
    }

    /// Creates the account when it does not exist yet; an existing balance is
    /// kept.
    pub fn open(&self, account: u64, initial: i64) -> Result<(), String> {
        if initial < 0 {
            return Err("initial balance must be non-negative".to_string());
        }
        lock(&self.balances).entry(account).or_insert(initial);
        Ok(())
    }

    /// Moves `amount` from one account to another.
    pub fn transfer(&self, from: u64, to: u64, amount: i64) -> Result<(), String> {
        if amount <= 0 {
            return Err("amount must be positive".to_string());
        }

        let mut balances = lock(&self.balances);
        let mut audit = lock(&self.audit);

        if !balances.contains_key(&from) {
            return Err(format!("unknown account {from}"));
        }
        if !balances.contains_key(&to) {
            return Err(format!("unknown account {to}"));
        }
        if from == to {
            return Ok(());
        }

        let source_balance = *balances
            .get(&from)
            .ok_or_else(|| format!("unknown account {from}"))?;
        let dest_balance = *balances
            .get(&to)
            .ok_or_else(|| format!("unknown account {to}"))?;
        if source_balance < amount {
            return Err(format!("account {from} has insufficient funds"));
        }
        let new_source = source_balance
            .checked_sub(amount)
            .ok_or_else(|| format!("account {from} overflow"))?;
        let new_dest = dest_balance
            .checked_add(amount)
            .ok_or_else(|| format!("account {to} overflow"))?;

        balances.insert(from, new_source);
        balances.insert(to, new_dest);
        audit.push(format!("transfer {amount} from {from} to {to}"));
        Ok(())
    }

    /// Returns a printable snapshot of every balance for the audit page.
    pub fn snapshot(&self) -> Vec<String> {
        let audit = lock(&self.audit);
        let balances = lock(&self.balances);
        let mut rows: Vec<String> = balances
            .iter()
            .map(|(account, balance)| format!("{account}: {balance}"))
            .collect();
        rows.extend(audit.iter().cloned());
        rows
    }
}
