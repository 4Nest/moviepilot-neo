//go:build !unix

package cloud115

import "os"

func statDevIno(_ os.FileInfo) (uint64, uint64) {
	return 0, 0
}
