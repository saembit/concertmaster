//go:build unix

package instrument

import (
	"os"
	"syscall"
)

func fileOwner(info os.FileInfo) int {
	if st, isUnix := info.Sys().(*syscall.Stat_t); isUnix {
		return int(st.Uid)
	}
	return -1
}
