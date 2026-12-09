package place

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
)

// Result is where the rows of a release are.
type Result struct {
	Placed  []string // put in place now, and right
	Kept    []string // there already, and right
	Waiting []string // in place, waiting for files this Mac makes: run All again after those
	Missing []string // made on this Mac, not there yet
}

// item is one file of the release.
type item struct {
	Row    string `json:"row"`
	Format string `json:"format"`
	Role   string `json:"role"`
	Size   *int64 `json:"size"`
	SHA256 string `json:"sha256"`
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (i item) check() error {
	switch {
	case !plain(i.Row):
		return fmt.Errorf("row %q is not a plain name", i.Row)
	case !hex64.MatchString(i.SHA256):
		return fmt.Errorf("%s: sha256 %q is not 64 lower-case hex digits", i.Row, i.SHA256)
	case i.Size == nil || *i.Size < 0:
		return fmt.Errorf("%s: it has no size", i.Row)
	}
	return nil
}

// All puts every file of RELEASE (the bytes of a checked release.json) from the CACHE work/fetch filled at its row's path
// in the hao tree at TOP, as a clone or unpacked, and checks every row. What is there and right is left alone; what is
// there and not right is refused, never overwritten. It has two counted phases.
//
// Each cached file is cloned into a private folder beside the row and checked there: what is used is what was checked,
// whoever can write the cache. It moves to the row's path in one step, so a stopped run leaves no half row.
func All(ctx context.Context, rep *work.Report, top string, release []byte, cache string) (*Result, error) {
	var r struct {
		Assembly  string `json:"assembly"`
		Downloads []item `json:"downloads"`
		Assets    []item `json:"assets"`
		Made      []struct {
			Row string `json:"row"`
		} `json:"made_on_mac"`
		Harvested []any `json:"harvested"`
	}
	if err := json.Unmarshal(release, &r); err != nil {
		return nil, failed([]error{fmt.Errorf("release.json is damaged: %w", err)})
	}
	t, err := OpenTree(top, r.Assembly)
	if err != nil {
		return nil, failed([]error{err})
	}
	for i := range r.Downloads {
		r.Downloads[i].Format = "file"
	}
	out := &Result{}
	var problems []error
	problem := func(err error) {
		problems = append(problems, err)
		rep.Log(work.Error, err.Error())
	}
	type job struct {
		item
		row Row
	}
	var move, test []job // to put in place; to check afterwards
	var total int64
	moved := map[string]bool{}
	for _, i := range append(r.Downloads, r.Assets...) {
		if i.Role == "bootstrap" || i.Role == "builder-kit" {
			continue // what started hao: not an input row
		}
		if err := i.check(); err != nil {
			problem(err)
			continue
		}
		row, ok := t.Find(i.Row)
		if !ok {
			problem(fmt.Errorf("%s: no input row of that name", i.Row))
			continue
		}
		if st, err := os.Lstat(fetch.Path(cache, i.SHA256)); err != nil || !st.Mode().IsRegular() {
			problem(fmt.Errorf("%s: it was not downloaded (%s is not a file)", i.Row, fetch.Path(cache, i.SHA256)))
			continue
		}
		_, existing := os.Lstat(row.Path)
		if pin := t.classes[i.Row].SourceSHA256; pin != "" && pin != i.SHA256 && (existing != nil || RuntimeRow(i.Row)) {
			problem(fmt.Errorf("%s: the release names %s, not the archive this hao pins (%s); not placed", i.Row, i.SHA256, pin))
			continue
		}
		if existing == nil {
			test = append(test, job{i, row})
			continue
		}
		move = append(move, job{i, row})
		total += 2 * *i.Size // checked, then unpacked or moved
	}
	rep.Phase("putting in place", total)
	for _, j := range move {
		rep.Item(j.Row)
		if err := t.put(ctx, rep, j.item, j.row, fetch.Path(cache, j.SHA256)); err != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			problem(fmt.Errorf("%s: %w; not placed", j.Row, err))
			continue
		}
		moved[j.Row] = true
		if j.row.SHA256 == j.SHA256 && len(j.row.checks) == 0 && j.row.err == nil {
			out.Placed = append(out.Placed, j.Row) // the file that was just checked is the row
			continue
		}
		test = append(test, j)
	}
	total = 0
	for _, j := range test {
		total += j.row.size()
	}
	rep.Phase("checking", total)
	for _, j := range test {
		rep.Item(j.Row)
		made := t.classes[j.Row].Made
		err := j.row.Check(ctx, rep.Add)
		var copying error
		if err != nil && ctx.Err() == nil && len(made) > 0 {
			var n int
			if n, copying = t.copyMade(ctx, made, j.row); n > 0 {
				err = j.row.Check(ctx, func(int64) {})
			}
		}
		switch {
		case ctx.Err() != nil:
			return nil, context.Cause(ctx)
		case copying != nil:
			problem(fmt.Errorf("%s: %w", j.Row, copying))
		case err == nil && moved[j.Row]:
			out.Placed = append(out.Placed, j.Row)
		case err == nil:
			out.Kept = append(out.Kept, j.Row)
		case len(made) > 0:
			if RuntimeRow(j.Row) {
				if err := j.row.runtimeArchive(ctx, made, rep.Add); err != nil {
					problem(fmt.Errorf("%s: %w", j.Row, err))
					continue
				}
			}
			out.Waiting = append(out.Waiting, j.Row)
			rep.Log(work.Info, fmt.Sprintf("%s: in place; waits for %d files made on this Mac (%s)", j.Row, len(made), labels(made)))
		case moved[j.Row]:
			problem(fmt.Errorf("%s: placed, but the row check fails: %w", j.Row, err))
		default:
			problem(fmt.Errorf("%s: %s is there and is not the row's bytes; not overwritten: %w", j.Row, j.row.Path, err))
		}
	}
	for _, m := range r.Made {
		out.Missing = append(out.Missing, m.Row)
	}
	for _, h := range r.Harvested {
		if m, ok := h.(map[string]any); ok {
			h = m["row"]
		}
		if s, ok := h.(string); ok {
			out.Missing = append(out.Missing, s)
		}
	}
	out.Missing = slices.DeleteFunc(out.Missing, func(name string) bool {
		row, ok := t.Find(name)
		_, err := os.Stat(row.Path)
		return ok && err == nil
	})
	rep.Item("")
	rep.Note(fmt.Sprintf("%d put in place, %d there already", len(out.Placed)+len(out.Waiting), len(out.Kept)))
	return out, failed(problems)
}

// Finish completes the rows that were WAITING when All ran, now that this Mac has made what they waited for: the files that
// are plain copies out of other rows are put in, and every row is checked. It has one counted phase.
func Finish(ctx context.Context, rep *work.Report, t *Tree, waiting []string) error {
	var rows []Row
	var total int64
	for _, name := range waiting {
		row, ok := t.Find(name)
		if !ok {
			return failed([]error{fmt.Errorf("%s: no input row of that name", name)})
		}
		rows = append(rows, row)
		total += row.size()
	}
	if len(rows) == 0 {
		return nil
	}
	rep.Phase("completing", total)
	var problems []error
	for _, row := range rows {
		rep.Item(row.Name)
		err := row.Check(ctx, rep.Add)
		if err != nil && ctx.Err() == nil {
			var n int
			if n, err = t.copyMade(ctx, t.classes[row.Name].Made, row); err == nil {
				err = row.Check(ctx, func(int64) {})
			}
			if err != nil && n == 0 {
				err = fmt.Errorf("%w; nothing on this Mac completes it", err)
			}
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			rep.Log(work.Error, err.Error())
			problems = append(problems, fmt.Errorf("%s: %w", row.Name, err))
		}
	}
	rep.Item("")
	return failed(problems)
}

func labels(made []madeFile) string {
	var out []string
	for _, m := range made {
		if !slices.Contains(out, m.label()) {
			out = append(out, m.label())
		}
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

// failed is the Stop for what could not be placed; nil when there is nothing.
func failed(problems []error) error {
	if len(problems) == 0 {
		return nil
	}
	why := problems[0].Error()
	if n := len(problems) - 1; n > 0 {
		why += fmt.Sprintf(" (and %d more in the log)", n)
	}
	return &work.Stop{What: "hao's parts could not all be put in place", Why: why, Left: "the parts that are in place are right; nothing was overwritten",
		Do: []string{"try again; if the same part fails, move it away first"}, Err: errors.Join(problems...)}
}

// put makes ROW from the cached file SRC.
func (t *Tree) put(ctx context.Context, rep *work.Report, i item, row Row, src string) (err error) {
	parent := filepath.Dir(row.Path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".place-") // only this user can open it
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	copied := filepath.Join(stage, "file")
	if err := clone(ctx, src, copied); err != nil {
		return err
	}
	f, err := os.OpenFile(copied, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() || st.Size() != *i.Size {
		return fmt.Errorf("%s is not a file of the %d bytes the release pins", src, *i.Size)
	}
	got, err := hash(ctx, f, rep.Add)
	if err != nil {
		return err
	}
	if got != i.SHA256 {
		return fmt.Errorf("%s has sha256 %s; the release pins %s", src, got, i.SHA256)
	}
	how := t.classes[i.Row].Unpack
	if how == nil && i.Format != "tar" {
		rep.Add(*i.Size)
		return expose(copied, row.Path)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	tree := filepath.Join(stage, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer root.Close()
	strip := 0
	if how != nil {
		strip = how.Strip
	}
	in := &reader{ctx, f, rep.Add}
	if err := unpack(ctx, root, in, strip); err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, in); err != nil { // what follows the archive's end counts too
		return err
	}
	if err := os.Chmod(tree, 0o755); err != nil {
		return err
	}
	if how == nil || how.Into != "parent" {
		return expose(tree, row.Path)
	}
	return beside(ctx, tree, row.Path)
}

// beside moves what is in TREE next to PATH, which is one of them and goes last: its being there says the others are.
func beside(ctx context.Context, tree, path string) error {
	names, err := os.ReadDir(tree)
	if err != nil {
		return err
	}
	row := filepath.Base(path)
	if !slices.ContainsFunc(names, func(n fs.DirEntry) bool { return n.Name() == row }) {
		return fmt.Errorf("the archive has no %s", row)
	}
	for _, n := range names {
		from, to := filepath.Join(tree, n.Name()), filepath.Join(filepath.Dir(path), n.Name())
		if n.Name() == row {
			continue
		}
		if err := expose(from, to); errors.Is(err, fs.ErrExist) {
			// An earlier run that stopped between two moves left it: the same is fine, anything else is not ours.
			a, err := Row{}.hashRow(ctx, from, func(int64) {})
			if err != nil {
				return err
			}
			if b, err := (Row{}).hashRow(ctx, to, func(int64) {}); err != nil || a != b {
				return fmt.Errorf("%s is there already and is another one", to)
			}
		} else if err != nil {
			return err
		}
	}
	return expose(filepath.Join(tree, row), path)
}

// expose moves FROM to TO, which must not be there.
func expose(from, to string) error {
	if err := unix.RenamexNp(from, to, unix.RENAME_EXCL); err != nil {
		return &fs.PathError{Op: "move", Path: to, Err: err}
	}
	return nil
}

// machO are the first bytes of programs and libraries, for one processor or several.
var machO = []string{"\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf", "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe"}

// clone makes DST from the file SRC, never through a link: 0755 for a program or library, as the producers leave them,
// 0644 for anything else. The cache keeps every file 0644.
func clone(ctx context.Context, src, dst string) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW|unix.CLONE_NOOWNERCOPY)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) {
		err = duplicate(ctx, src, dst) // another volume, or one that cannot clone
	}
	if err != nil {
		return &fs.PathError{Op: "copy", Path: src, Err: err}
	}
	if st, err := os.Lstat(dst); err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a file", src)
	}
	f, err := os.Open(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 4)
	_, _ = io.ReadFull(f, head)
	mode := fs.FileMode(0o644)
	if slices.Contains(machO, string(head)) {
		mode = 0o755
	}
	return f.Chmod(mode)
}

func duplicate(ctx context.Context, src, dst string) error {
	in, err := os.OpenFile(src, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return errors.Join(err, errors.New("not a file"))
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, &reader{ctx, in, func(int64) {}})
	return errors.Join(err, out.Close())
}

// copyMade puts the files of MADE that are plain copies out of other rows into ROW, once those rows are in place and
// right, and says how many. The ones a producer makes are the producer's.
func (t *Tree) copyMade(ctx context.Context, made []madeFile, row Row) (copied int, err error) {
	if st, err := os.Stat(row.Path); err != nil || !st.IsDir() {
		return 0, err
	}
	checked := map[string]error{}
	for _, m := range made {
		if m.Producer != "" || m.PathInRow == "" {
			continue
		}
		from, ok := t.Find(m.FromRow)
		if _, err := os.Stat(from.Path); !ok || err != nil {
			continue // not there yet: the row waits
		}
		if _, ok := checked[m.FromRow]; !ok {
			checked[m.FromRow] = from.Check(ctx, func(int64) {})
		}
		if checked[m.FromRow] != nil {
			continue
		}
		src, dst := filepath.Join(from.Path, m.PathInRow), filepath.Join(row.Path, m.Path)
		if !filepath.IsLocal(m.Path) || !filepath.IsLocal(m.PathInRow) {
			return copied, fmt.Errorf("%s: %s is not a path inside its row", row.Name, m.Path)
		}
		if err := owned(src, os.Geteuid()); err != nil {
			return copied, err
		}
		if err := replace(ctx, src, dst); err != nil {
			return copied, err
		}
		copied++
	}
	return copied, nil
}

// replace puts a clone of SRC at DST in one step.
func replace(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dst), ".place-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "file")
	if err := clone(ctx, src, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
