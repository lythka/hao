module github.com/lythka/hao/plan

go 1.26.0

require (
	github.com/cavaliergopher/grab/v3 v3.0.1
	github.com/charmbracelet/x/exp/golden v0.1.0
	github.com/dustin/go-humanize v1.1.0
	github.com/hiddeco/sshsig v0.6.0
	github.com/klauspost/compress v1.20.5
	github.com/lythka/hao/core v0.0.0
	github.com/lythka/hao/disk v0.0.0
	github.com/sethvargo/go-retry v0.7.0
	golang.org/x/crypto v0.60.0
	golang.org/x/sync v0.25.0
	golang.org/x/sys v0.50.0
	howett.net/plist v1.0.2-0.20261103220614-57dc085d2783
)

require github.com/aymanbagabas/go-udiff v0.4.1 // indirect

replace (
	github.com/lythka/hao/core => ../core
	github.com/lythka/hao/disk => ../disk
)
