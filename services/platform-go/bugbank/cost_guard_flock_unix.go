//go:build unix

package bugbank

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	ledgerLockSupported = true
	ledgerLockWaitLimit = 1 * time.Second
	settleLockWaitLimit = 3 * time.Second
)

func acquireLedgerFileLock(ledgerPath string) (func(), error) {
	return acquireLedgerFileLockWithContext(context.Background(), ledgerPath, ledgerLockWaitLimit)
}

// AcquireFileLock acquires an advisory exclusive flock on targetPath+".lock"
// bounded by ctx and maxWait. Used to serialize cross-process ledger and
// checkpoint state updates.
func AcquireFileLock(ctx context.Context, targetPath string, maxWait time.Duration) (func(), error) {
	return acquireLedgerFileLockWithContext(ctx, targetPath, maxWait)
}

func acquireLedgerFileLockWithContext(ctx context.Context, targetPath string, maxWait time.Duration) (func(), error) {
	if targetPath == "" {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(targetPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if maxWait <= 0 {
		maxWait = ledgerLockWaitLimit
	}
	deadline := time.Now().Add(maxWait)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = f.Close()
			return nil, err
		}
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, errors.New("timed out waiting for advisory file lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
