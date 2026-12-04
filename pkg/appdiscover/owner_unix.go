package appdiscover

import (
	"os"
	"syscall"
)

// fileOwner is the owning uid of a stat, where the platform says.
func fileOwner(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
