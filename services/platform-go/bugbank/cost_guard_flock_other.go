//go:build !unix

package bugbank

import "errors"

func acquireLedgerFileLock(string) (func(), error) {
	return nil, errors.New("cross-process ledger file lock is unsupported on this platform")
}
