//go:build !windows

package media

func isTransientRenameError(err error) bool {
	return false
}
