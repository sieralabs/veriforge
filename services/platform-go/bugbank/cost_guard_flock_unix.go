//go:build unix

package bugbank

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const ledgerLockWaitLimit = 1 * time.Second

func acquireLedgerFileLock(ledgerPath string) (func(), error) {
	if ledgerPath == "" {
		return func() {}, nil
	}
	dir := filepath.Dir(ledgerPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(ledgerPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(ledgerLockWaitLimit)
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
		if !time.Now().Before(deadline) {
			_ = f.Close()
			return nil, errors.New("timed out waiting for retrieval cost ledger lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
