//go:build linux

package dircomplete

import "syscall"

// Filesystem magic numbers (statfs(2)) of network and FUSE filesystems —
// sshfs, rclone and the like are FUSE, and as slow as the network under
// them.
var networkMagic = map[int64]bool{
	0x6969:     true, // NFS
	0x517B:     true, // SMB
	0xFF534D42: true, // CIFS
	0xFE534D42: true, // SMB2
	0x65735546: true, // FUSE
	0x00C36400: true, // Ceph
	0x01021997: true, // 9p
	0x5346414F: true, // AFS
}

// networkFS reports whether dir is on a network filesystem.
func networkFS(dir string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return false
	}
	return networkMagic[int64(st.Type)]
}
