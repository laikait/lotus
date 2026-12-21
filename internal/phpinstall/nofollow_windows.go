package phpinstall

import "os"

// openNoFollow: the root helper is for Linux; on Windows this is only here so that the package builds.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
