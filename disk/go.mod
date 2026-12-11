module github.com/lythka/hao/disk

go 1.26.0

require (
	github.com/charmbracelet/x/term v0.2.2
	github.com/klauspost/compress v1.20.5
	github.com/lythka/hao/core v0.0.0
	golang.org/x/crypto v0.60.0
	golang.org/x/sync v0.25.0
	golang.org/x/sys v0.50.0
	howett.net/plist v1.0.2-0.20261103220614-57dc085d2783
)

replace github.com/lythka/hao/core => ../core
