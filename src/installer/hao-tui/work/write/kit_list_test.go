package write

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit"
)

func TestInstalledListChecksTheWrittenKit(t *testing.T) {
	f := newFixture(t)
	d := f.open()
	im := writeImages(t, d, plan)
	stageLinks(t, f, im.Dir)
	must(t, os.Chmod(im.Dir, 0700))
	must(t, os.Chmod(filepath.Join(im.Dir, "filesystem.dmg"), 0664))
	executable := f.path("kit/py-x86_64/bin/python3.12")
	// Group 80 (admin) may write the staging file. The installer takes that
	// permission away. Hosts outside admin exercise that conversion on the row.
	if err := os.Chown(executable, -1, 80); err != nil {
		must(t, os.Chmod(executable, 0755))
	}
	data := strings.Repeat("matching contents", 128)
	f.write("kit/bin/part", data)
	p := f.write("kit/lib/part", data)
	must(t, os.Chmod(p, 0755))
	must(t, os.Symlink("missing", f.path("kit/dangling")))
	link := get[*os.File](t)(os.OpenFile(f.path("kit/dangling"), os.O_RDONLY|unix.O_SYMLINK, 0))
	must(t, link.Chmod(0700))
	must(t, link.Close())
	must(t, kit.RecordInstalled(t.Context(), nil, f.kit, im.Dir))
	k := f.kitOf()
	k.Rows = []Row{rowOf(t, f)}
	err, _ := step(t, func(ctx context.Context, rep *work.Report) error { return d.WriteKit(ctx, rep, k) })
	must(t, err)
	result := filepath.Join(f.vols.Kit.Mount, "kit")
	must(t, kit.CheckKit(result, true)(t.Context(), nil))
	if there(filepath.Join(result, "cryptex-cache/in")) {
		t.Fatal("wrote unused sealed images")
	}
	if inode(t, filepath.Join(result, "bin/part")) == inode(t, filepath.Join(result, "lib/part")) {
		t.Fatal("same contents with different modes became hard links")
	}
	if info := get[os.FileInfo](t)(os.Stat(filepath.Join(result, "py-x86_64/bin/python3.12"))); info.Mode().Perm() != 0755 {
		t.Fatal(info.Mode())
	}
}
