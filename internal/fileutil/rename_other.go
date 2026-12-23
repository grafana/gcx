//go:build !windows

package fileutil

import "os"

// RenameWithRetry replaces newpath with oldpath. An open reader does not
// block a rename outside Windows, so it does not retry.
func RenameWithRetry(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}
