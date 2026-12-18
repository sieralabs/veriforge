//go:build unix

package bugbank

import (
	"os"
	"path/filepath"
	"syscall"
)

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
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
