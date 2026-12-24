//go:build !unix

package footprint

import "io/fs"

// inodeKey identifies a file across hard links (unused off unix).
type inodeKey struct{ Dev, Ino uint64 }

// diskUsage is the file's apparent size; hard links aren't detected.
func diskUsage(info fs.FileInfo) (int64, inodeKey, bool) {
	return info.Size(), inodeKey{}, false
}
