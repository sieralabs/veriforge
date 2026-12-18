//go:build !unix

package bugbank

func acquireLedgerFileLock(string) (func(), error) {
	return func() {}, nil
}
