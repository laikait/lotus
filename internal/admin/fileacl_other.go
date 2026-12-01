//go:build !windows

package admin

import "os"

// protectFile makes a file private to its owner (the mode of a file made with CreateTemp is already 0600; this makes
// sure whatever the umask said).
func protectFile(path string) error { return os.Chmod(path, 0o600) }
