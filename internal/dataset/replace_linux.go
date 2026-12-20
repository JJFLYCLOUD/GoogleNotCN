//go:build linux

package dataset

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// replaceDir swaps staging into root. On Linux renameat2(RENAME_EXCHANGE)
// makes the exchange atomic; filesystems without exchange support fall back
// to two renames while keeping the old tree on failure.
func replaceDir(staging, root string) error {
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return os.Rename(staging, root)
	} else if err != nil {
		return err
	}
	err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, root, unix.RENAME_EXCHANGE)
	if err == nil {
		// staging now points at the previous data tree.
		return os.RemoveAll(staging)
	}
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EOPNOTSUPP) {
		return replaceDirFallback(staging, root)
	}
	return fmt.Errorf("atomic exchange %s <-> %s: %w", staging, root, err)
}
