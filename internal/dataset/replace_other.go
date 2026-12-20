//go:build !linux

package dataset

func replaceDir(staging, root string) error {
	return replaceDirFallback(staging, root)
}
