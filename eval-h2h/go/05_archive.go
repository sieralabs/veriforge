package archive

import (
	"io"
	"os"
)

func CopyAll(srcs []string, dst io.Writer) error {
	for _, src := range srcs {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.Copy(dst, f); err != nil {
			return err
		}
	}
	return nil
}
