//go:build !windows

package phpinstall

import (
	"os"
	"syscall"
)

// openNoFollow opens a file for reading and refuses a symbolic link in the last path element.
func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}
