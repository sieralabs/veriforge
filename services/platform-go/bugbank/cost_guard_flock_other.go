//go:build !unix

package bugbank

import (
	"context"
	"errors"
	"time"
)

const (
	ledgerLockSupported = false
	ledgerLockWaitLimit = 1 * time.Second
	settleLockWaitLimit = 3 * time.Second
)

func acquireLedgerFileLock(string) (func(), error) {
	return nil, errors.New("cross-process ledger file lock is unsupported on this platform")
}

// AcquireFileLock reports unsupported cross-process locking on non-Unix builds.
func AcquireFileLock(context.Context, string, time.Duration) (func(), error) {
	return nil, errors.New("cross-process advisory file lock is unsupported on this platform")
}

func acquireLedgerFileLockWithContext(context.Context, string, time.Duration) (func(), error) {
	return nil, errors.New("cross-process ledger file lock is unsupported on this platform")
}
