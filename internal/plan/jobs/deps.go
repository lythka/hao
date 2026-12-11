//go:build deps

// Package work: this file only keeps the libraries the engine is built on in go.mod while its parts are written side by
// side. Delete a line when the part that uses it is in; delete the file when it is empty.
package jobs

import (
	_ "github.com/charmbracelet/x/exp/golden"
	_ "github.com/dustin/go-humanize"
	_ "howett.net/plist"
)
