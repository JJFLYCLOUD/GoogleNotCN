package dataset

import (
	"fmt"
	"os"
	"time"
)

// replaceDirFallback preserves the old tree if the new tree cannot be moved in.
func replaceDirFallback(staging, root string) error {
	old := fmt.Sprintf("%s.old-%d", root, time.Now().UnixNano())
	if err := os.Rename(root, old); err != nil {
		return err
	}
	if err := os.Rename(staging, root); err != nil {
		// Try to restore the previous data tree.
		_ = os.Rename(old, root)
		return err
	}
	_ = os.RemoveAll(old)
	return nil
}
