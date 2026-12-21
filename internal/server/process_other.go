//go:build !linux && !windows

package server

// readProcess reports nothing on platforms without a reader: the process_*
// series are left out rather than guessed.
func readProcess() processStats { return processStats{} }
