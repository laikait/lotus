//go:build !windows

package phpinstall

import "os"

// RuntimeURL is where the person gets the Visual C++ runtime that PHP for Windows needs.
const RuntimeURL = "https://aka.ms/vs/17/release/vc_redist.x64.exe"

// RuntimeCheck has nothing to check outside Windows.
func RuntimeCheck() error { return nil }

// lockDir has nothing to do outside Windows: the folder is made with mode 0755 (only the owner writes).
func lockDir(dir string) error { return os.Chmod(dir, 0o755) }

// writableByOthers is not checked outside Windows (the Linux manager does not use it).
func writableByOthers(dir string) bool { return false }

// DefaultInstallDir is empty outside Windows: the Linux manager uses the system's packages.
func DefaultInstallDir() string { return "" }
