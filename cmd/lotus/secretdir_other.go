//go:build !windows

package main

import "os"

// protectSecretDir makes dir private to its owner (the account that runs LOTUS), whatever the umask said.
func protectSecretDir(dir string) error { return os.Chmod(dir, 0o700) }
