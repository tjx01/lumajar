//go:build unix

package server

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func diskUsage(path string) (totalBytes, freeBytes uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs(%q): %w", path, err)
	}
	// Use Bsize instead of Linux-only Frsize so macOS/Darwin builds compile cleanly.
	if st.Bsize <= 0 {
		return 0, 0, fmt.Errorf("statfs(%q): invalid block size %d", path, st.Bsize)
	}
	bsize := uint64(st.Bsize)
	return st.Blocks * bsize, st.Bavail * bsize, nil
}
