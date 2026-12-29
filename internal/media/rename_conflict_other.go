//go:build !windows

package media

import (
	"errors"
	"os"
)

func isRenameConflictError(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist)
}
