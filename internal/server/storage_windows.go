//go:build windows

package server

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func diskUsage(path string) (totalBytes, freeBytes uint64, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid path %q: %w", path, err)
	}
	var freeAvail uint64
	if err := windows.GetDiskFreeSpaceEx(p, &freeAvail, &totalBytes, &freeBytes); err != nil {
		return 0, 0, fmt.Errorf("GetDiskFreeSpaceEx(%q): %w", path, err)
	}
	return totalBytes, freeAvail, nil
}
