//go:build unix

package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Open opens (creating it if needed, mode 0600) the audit log at path for appending. It refuses a symbolic link, a
// file that is not a regular file, a file with more than one name (a hard link could make LOTUS append to a file
// somebody else chose), a file owned by another user than this process's or root, and a file that others may write.
//
// A missing folder is created (mode 0750). Only the last part of the path is checked for a link: the folders above it
// are the administrator's to protect. The file is opened without blocking (a FIFO would otherwise wait for a reader
// before it could be refused).
func Open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("opening the audit log: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening the audit log: %w", err)
	}
	if err := check(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	return f, nil
}

func check(f *os.File) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("not a regular file")
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("other users may write it (mode %v); make it 0600", st.Mode().Perm())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if sys.Nlink > 1 {
		return fmt.Errorf("the file has %d names (hard links); use a file of its own", sys.Nlink)
	}
	if uid := int(sys.Uid); uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("owned by user %d, not by the user LOTUS runs as", uid)
	}
	return nil
}
