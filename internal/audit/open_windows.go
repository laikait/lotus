//go:build windows

package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Open opens (creating it if needed) the audit log at path for appending. The file may be renamed while it is open
// (rotation: rename, then reopen), which os.OpenFile would not allow on Windows. It refuses a symbolic link or other
// reparse point (it is opened, not followed, and then refused) and anything that is not a regular file. The file
// takes the permissions of its folder (in the program folder: Administrators and SYSTEM may change it, users may
// read it).
//
// A missing folder is created (in the program folder it inherits that folder's permissions). Only the last part of
// the path is checked for a link. The owner and the permissions of the file are not checked.
func Open(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("opening the audit log: %w", err)
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, fmt.Errorf("opening the audit log: %w", err)
	}
	h, err := syscall.CreateFile(p, syscall.FILE_APPEND_DATA|syscall.SYNCHRONIZE|fileReadAttributes,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, fmt.Errorf("opening the audit log %s: %w", path, err)
	}
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("audit log %s: %w", path, err)
	}
	const notFile = syscall.FILE_ATTRIBUTE_DIRECTORY | syscall.FILE_ATTRIBUTE_REPARSE_POINT
	if info.FileAttributes&notFile != 0 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("audit log %s: not a regular file (a link or a folder?)", path)
	}
	if info.NumberOfLinks > 1 {
		syscall.CloseHandle(h)
		return nil, fmt.Errorf("audit log %s: the file has %d names (hard links); use a file of its own", path, info.NumberOfLinks)
	}
	return os.NewFile(uintptr(h), path), nil
}

// fileReadAttributes is FILE_READ_ATTRIBUTES (not in package syscall): Stat needs it.
const fileReadAttributes = 0x80
