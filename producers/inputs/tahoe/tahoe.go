// Package tahoe takes the Intel drivers and system files macOS 27 no longer has out of Apple's macOS Tahoe installer: one
// step that makes eight of hao's rows. macOS's own tools and the pinned ipsw program read Apple's formats; hao's part is to
// say which files are needed and to write down what they are.
package tahoe

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
	"github.com/lythka/hao/producers/inputs/dsc"
)

// Rows are the rows the step makes, work.MakeStep(Rows[0]) among the steps.
var Rows = []string{"tahoe_kmutil", "tahoe_os_cache_x86_64h", "tahoe_basesystem", "tahoe_native_donors", "tahoe_extensions_donors",
	"tahoe_driverkit_donors", "tahoe_boot_donors", "tahoe_recovery_donors"}

// Config is what the rows are made from.
type Config struct {
	Top   string            // the hao tree: its recipe, and the records of cut libraries checked with developer tools
	Store artifact.RowStore // its rows: where each goes and what it must be

	Package    string // Apple's InstallAssistant.pkg, whole
	PackagePin apple27.Pin
	// Image is SharedSupport.dmg, the part of the package that is read, where the caller keeps it. With it there and right, the
	// package is not needed. Empty: it is taken out of the package and deleted as soon as it has been read.
	Image    string
	ImagePin apple27.Pin
	Taken    func() error // called when Image has been made: the package may be deleted

	Images  string // the folder with macOS 27's filesystem.dmg and rosetta.dmg: attached read-only, a few seconds each
	KDK     string // the Kernel Debug Kit's disk image, which must be of the same Tahoe build
	Tool    string // the ipsw tool's release archive (input row ipsw_tool)
	ToolPin apple27.Pin
	Work    string // a folder of this user's on the rows' volume; about 40 GB are used for a short time
	Commit  string // hao's commit, for the rows' records

	tool     tool                       // a test gives its own
	staged   func([]artifact.RowHandle) // and looks at the rows before they are checked
	cutter   func(ctx context.Context, dir, arch, image string) ([]byte, *dsc.Report, error)
	sign     func(ctx context.Context, file string) error
	checkCut func(ctx context.Context, file string, r *dsc.Report) (*dsc.Checked, error)
}

// tool is the ipsw program.
type tool interface {
	Command(ctx context.Context, args ...string) *exec.Cmd
}

// maker is one run of the step. Everything it makes is in dir until it is checked.
type maker struct {
	Config
	rep      *work.Report
	stageDir string // non-empty in pure StageTo mode: move the 8 rows into stageDir/<row>
	recipe   *recipe
	rows     []artifact.RowHandle // as Rows (empty in StageTo mode)
	right    map[string]bool      // the rows an earlier run left in place
	dir      string

	choices []choice
	links   []link
	need    paths
	apple   map[string]meta // what Apple's list says about the unpacked files
	members map[string]*zip.File
	named   map[rule][]string // the files of Apple's zip a layout rule names
	caches  caches
	cuts    []madeCut // the libraries cut out of the shared cache
	kdk     string    // the KDK's build
}

// StageTo runs Tahoe donor extraction and stages the 8 output rows under stageDir/<rowName>
// without touching any external RowStore.
func StageTo(ctx context.Context, rep *work.Report, c Config, stageDir string) (err error) {
	if c.Work == "" {
		c.Work = filepath.Dir(stageDir)
	}
	m := &maker{Config: c, rep: rep, stageDir: stageDir}
	return m.run(ctx)
}

// Make makes the rows, or keeps them when an earlier run did. A row takes its place only when all of them are right.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	m := &maker{Config: c, rep: rep}
	defer m.wrapErr(ctx, &err)
	for _, name := range Rows {
		row, ok := c.Store.Find(name)
		if !ok || row.SHA256() == "-" {
			return fmt.Errorf("hao's files have no checksum for %s", name)
		}
		m.rows = append(m.rows, row)
	}
	if ok, err := m.kept(ctx); ok || err != nil {
		return err
	}
	if err := m.run(ctx); err != nil {
		return err
	}
	rep.Note(fmt.Sprintf("%d parts, checked", len(m.rows)))
	return nil
}

func (m *maker) wrapErr(ctx context.Context, errp *error) {
	var s *work.Stop
	switch {
	case *errp == nil:
	case ctx.Err() != nil:
		*errp = context.Cause(ctx)
	case !errors.As(*errp, &s):
		*errp = apple27.Failed("macOS Tahoe's Intel files could not be made", *errp)
	}
}

func (m *maker) run(ctx context.Context) (err error) {
	defer m.wrapErr(ctx, &err)
	if m.recipe, err = readRecipe(m.Top); err != nil {
		return err
	}
	if m.dir, err = os.MkdirTemp(m.Work, "tahoe-"); err != nil {
		return err
	}
	if m.dir, err = filepath.Abs(m.dir); err != nil {
		return err
	}
	// Undo again at the job's end: after a fault in hao, or when something still held a file now. It says what failed.
	m.rep.Undo("remove "+m.dir, func(context.Context) error { return removeAll(m.dir) })
	defer func() { _ = removeAll(m.dir) }()
	for _, d := range []string{"tree", "zip", "out", "driverkit", "os-cache", "rows", "old"} {
		if err := os.Mkdir(m.path(d), 0o755); err != nil {
			return err
		}
	}
	if m.tool == nil {
		if m.tool, err = apple27.OpenTool(ctx, m.Tool, m.ToolPin, m.dir); err != nil {
			return err
		}
	}
	m.rep.Phases(3)
	if err := m.compare(ctx); err != nil {
		return err
	}
	if err := m.unpack(ctx); err != nil {
		return err
	}
	return m.putTogether(ctx)
}

func (m *maker) path(parts ...string) string {
	return filepath.Join(append([]string{m.dir}, parts...)...)
}

// kept reports rows of an earlier run that are all there and right. It remembers the ones that are.
func (m *maker) kept(ctx context.Context) (bool, error) {
	there := slices.DeleteFunc(slices.Clone(m.rows), func(r artifact.RowHandle) bool { _, err := os.Stat(r.Path()); return err != nil })
	if len(there) == 0 {
		return false, nil
	}
	total, err := sizes(there)
	if err != nil {
		return false, err
	}
	m.rep.Phase("checking", total)
	m.right = map[string]bool{}
	for _, r := range there {
		m.right[r.Name()] = r.Check(ctx, m.rep.Add) == nil
		if ctx.Err() != nil {
			return false, context.Cause(ctx)
		}
	}
	for _, r := range m.rows {
		if !m.right[r.Name()] {
			return false, nil
		}
	}
	m.rep.Keep()
	return true, nil
}

// sizes is how many bytes checking ROWS reads.
func sizes(rows []artifact.RowHandle) (n int64, err error) {
	for _, r := range rows {
		one, err := size(r.Path())
		if err != nil {
			return 0, err
		}
		n += one
	}
	return n, nil
}

// check refuses ROWS unless each is what hao's files say.
func (m *maker) check(ctx context.Context, rows []artifact.RowHandle) error {
	g, ctx := errgroup.WithContext(ctx)
	for _, r := range rows {
		g.Go(func() error { return r.Check(ctx, m.rep.Add) })
	}
	return g.Wait()
}

// compare asks macOS 27's images which of the recipe's folders it has Intel code for. They are not attached for longer: an
// image can be attached only once at a time, and other steps read them too.
func (m *maker) compare(ctx context.Context) error {
	m.rep.Item("what macOS 27 has")
	var images []string
	err := apple27.Mounted(ctx, m.rep, m.dir, filepath.Join(m.Images, "rosetta.dmg"), func(root *os.Root) (err error) {
		images, err = rosettaImages(root)
		return err
	})
	if err != nil {
		return err
	}
	// with its owners: a file only root may read counts the same on every Mac
	return apple27.Mounted(ctx, m.rep, m.dir, filepath.Join(m.Images, "filesystem.dmg"), func(root *os.Root) (err error) {
		m.choices, err = m.recipe.choose(ctx, root.FS(), images)
		return err
	}, "-owners", "on")
}

const imageName = "SharedSupport.dmg"

// open gives the image with Apple's files: the caller's, or one taken out of the package. TEMPORARY: it is ours to delete.
func (m *maker) open(ctx context.Context) (image string, temporary bool, err error) {
	if st, err := os.Stat(m.Image); m.Image != "" && err == nil && st.Mode().IsRegular() {
		m.rep.Phase("opening", st.Size())
		m.rep.Item(filepath.Base(m.Image))
		if sum, err := work.HashFile(ctx, nil, m.Image, m.rep.Add); err != nil || sum == m.ImagePin.SHA256 {
			return m.Image, false, err
		}
	}
	bad := func(why string, err error) error {
		return &work.Stop{What: "Apple's macOS Tahoe file cannot be used", Why: why, Left: "nothing was made from it",
			Do: []string{"Start again: hao downloads the file again when it is not the right one."}, Err: err}
	}
	check := func(file string, pin apple27.Pin) error {
		m.rep.Item(filepath.Base(file))
		sum, err := work.HashFile(ctx, nil, file, m.rep.Add)
		if err != nil {
			return bad("it could not be read", err)
		}
		if sum != pin.SHA256 {
			return bad("it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", file, sum, pin.SHA256))
		}
		return nil
	}
	st, err := os.Stat(m.Package)
	if err != nil {
		return "", false, bad("it could not be opened", err)
	}
	list, err := apple27.Command(ctx, "/usr/bin/xar", "-tvf", m.Package).Output()
	found := regexp.MustCompile(`(?m)\s(\d{1,18}) \S+ \S+ ` + regexp.QuoteMeta(imageName) + `$`).FindSubmatch(list)
	if err != nil || found == nil {
		return "", false, bad("it is not an installer hao knows", errors.Join(err, fmt.Errorf("%s has no %s", m.Package, imageName)))
	}
	size, _ := strconv.ParseInt(string(found[1]), 10, 64)
	total := st.Size() + size
	if m.Image != "" {
		total += size // it is read once more
	}
	m.rep.Phase("opening", total)
	if err := check(m.Package, m.PackagePin); err != nil {
		return "", false, err
	}
	m.rep.Item(imageName)
	cmd := apple27.Command(ctx, "/usr/bin/xar", "-xf", m.Package, imageName)
	cmd.Dir = m.dir
	image = m.path(imageName)
	if err := m.watch(cmd, image, size, size); err != nil || m.Image == "" {
		return image, true, err
	}
	if err := check(image, m.ImagePin); err != nil {
		return "", false, err
	}
	if err := os.Rename(image, m.Image); err != nil {
		return "", false, err
	}
	if m.Taken != nil {
		err = m.Taken()
	}
	return m.Image, false, err
}

// kdkBuild is the Tahoe build the Kernel Debug Kit is for. Its kernel extensions go over Tahoe's.
func (m *maker) kdkBuild(ctx context.Context) error {
	return m.mounted(ctx, m.KDK, func(root *os.Root) error {
		names, err := filepath.Glob(filepath.Join(root.Name(), "*.pkg"))
		if err != nil || len(names) == 0 {
			return errors.Join(err, errors.New("the Kernel Debug Kit holds no package"))
		}
		dir := m.path("kdk")
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
		cmd := apple27.Command(ctx, "/usr/bin/xar", "-xf", names[0], "Distribution")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("xar: %w: %s", err, out)
		}
		text, err := os.ReadFile(filepath.Join(dir, "Distribution"))
		if err != nil {
			return err
		}
		if b := regexp.MustCompile(`com\.apple\.pkg\.KDK\.(\w+)`).FindSubmatch(text); b != nil {
			m.kdk = string(b[1])
			return nil
		}
		return errors.New("the Kernel Debug Kit does not name its build")
	})
}

// mounted attaches IMAGE, one of Tahoe's, with its owners.
func (m *maker) mounted(ctx context.Context, image string, fn func(*os.Root) error) error {
	opened := false
	err := apple27.Mounted(ctx, m.rep, m.dir, image, func(root *os.Root) error { opened = true; return fn(root) }, "-owners", "on")
	if err != nil && !opened && ctx.Err() == nil {
		return apple27.Failed("an image of macOS Tahoe could not be opened", errors.Unwrap(err))
	}
	return err
}

// missing is a Tahoe installer without something hao needs.
func missing(what []string) error {
	return &work.Stop{What: "Apple's macOS Tahoe installer lacks something hao needs", Why: strings.Join(what, "; "), Left: "nothing was put in place",
		Do: []string{"Send a report: this release of hao and this macOS Tahoe do not go together."}}
}
