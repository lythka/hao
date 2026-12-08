//go:build deps

// Package work: this file only keeps the libraries the engine is built on in go.mod while its parts are written side by
// side. Delete a line when the part that uses it is in; delete the file when it is empty.
package work

import (
	_ "github.com/cavaliergopher/grab/v3"
	_ "github.com/charmbracelet/x/exp/golden"
	_ "github.com/dustin/go-humanize"
	_ "github.com/hiddeco/sshsig"
	_ "github.com/sethvargo/go-retry"
	_ "golang.org/x/crypto/ssh"
	_ "golang.org/x/sys/unix"
	_ "howett.net/plist"
)
