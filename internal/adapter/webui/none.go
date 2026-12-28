//go:build !ui

package webui

import "io/fs"

// Files is nil in a build without the web interface.
func Files() fs.FS { return nil }
