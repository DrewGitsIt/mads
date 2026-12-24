//go:build unix

package footprint

import (
	"io/fs"
	"syscall"
)

// inodeKey identifies a file across hard links.
type inodeKey struct{ Dev, Ino uint64 }

// diskUsage is the allocated size of info (like du, so sparse files and
// small files count what they really take), and its inode identity when it
// has more than one link.
func diskUsage(info fs.FileInfo) (int64, inodeKey, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return info.Size(), inodeKey{}, false
	}
	//nolint:unconvert // field widths differ across unix platforms
	return int64(st.Blocks) * 512, inodeKey{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}, !info.IsDir() && st.Nlink > 1
}
