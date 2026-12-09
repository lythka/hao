// Package kitlayout describes the files and permissions on a completed installer.
package kitlayout

import (
	"path"
	"strings"
)

// Skip reports entries excluded when copying a staged kit to the installer.
func Skip(name string, isDir bool) bool {
	base := path.Base(name)
	return name == "cryptex-cache/in" || base == ".DS_Store" || base == "__pycache__" || !isDir && strings.HasPrefix(base, "._")
}

// OtherWrite is removed from every file and directory when the writer finishes.
const OtherWrite = 0022
