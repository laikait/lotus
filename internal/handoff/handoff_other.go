//go:build !unix

package handoff

import (
	"errors"
	"os"
)

// Supported reports whether this platform can pass sockets to a new process.
const Supported = false

var errUnsupported = errors.New("binary upgrade is not supported on this platform")

// FromEnv returns nil: sockets are never passed on this platform.
func FromEnv() (*Inherited, error) { return nil, nil }

// SyncFromEnv returns nil: sockets are never passed on this platform.
func SyncFromEnv() (*Sync, error) { return nil, nil }

// NewSyncPair fails on this platform.
func NewSyncPair() (*Sync, *os.File, error) { return nil, nil, errUnsupported }
