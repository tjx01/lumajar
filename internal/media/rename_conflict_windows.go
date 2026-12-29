//go:build windows

package media

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func isRenameConflictError(err error) bool {
	return errors.Is(err, os.ErrPermission) ||
		errors.Is(err, os.ErrExist) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
