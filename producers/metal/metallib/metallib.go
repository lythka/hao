// Package metallib makes the rows hello_metallib_golden_gate and metallib_repairs_golden_gate: Golden Gate's own Metal
// libraries repaired for the HD 4000's compiler. They are read from macOS 27's System image, attached read-only. Which
// libraries each row has, and how each is repaired, is in the hao tree (src/cache/metallib/profiles). One run of hao's
// shader-repair worker (work/worker/shaderrepair) repairs them all; this package adds each row's SOURCES (the System
// library each repair replaces) and SHA256SUMS, and puts a row in its place only when it is what hao's rows say.
package metallib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
	"github.com/lythka/hao/producers/metal/repair"
)

// Rows are the rows the step makes, in the order of their step.
var Rows = []string{"hello_metallib_golden_gate", "metallib_repairs_golden_gate"}

const (
	profiles = "metal/shaders/metallib/profiles"
	what     = "the repaired Metal libraries"
	again    = "Start again. If it happens again, send a report: it is a fault in hao."
)

// profile is the file in profiles that lists each row's libraries, one "RECIPE PATH" a line.
var profile = map[string]string{
	"hello_metallib_golden_gate":   "hello-golden-gate.txt",
	"metallib_repairs_golden_gate": "metallib-repairs-golden-gate.txt",
}

// recipes are the worker's profile for each recipe a line names: rewrite is the suite Setup Assistant's library is
// repaired with, golden-gate the one for the frameworks.
var recipes = map[string]string{"rewrite": "hello", "golden-gate": "golden-gate"}

// Config is what the rows are made from.
type Config struct {
	Top     string            // the hao tree: the lists of libraries
	Store   artifact.RowStore // its rows: where each goes and what it must be
	Repair  worker.Worker     // the shader-repair worker: shaderrepair.New
	Rows    []string          // the rows to make, of Rows
	Image   string            // macOS 27's System image: filesystem.dmg of the row golden_gate_userspace
	Work    string            // a folder of this user's on the rows' volume; about 100 MB are used until the rows are in place
	Commit  string            // hao's commit, for the rows' records
	Threads int               // modules repaired at once, 1 to 16; 0: this Mac's processors

	mount func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error // tests
	run   func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error)
}

func wrapErr(ctx context.Context, errp *error) {
	var s *work.Stop
	switch {
	case *errp == nil:
	case ctx.Err() != nil:
		*errp = context.Cause(ctx)
	case !errors.As(*errp, &s):
		*errp = work.StopFailed(what+" could not be made", *errp)
	}
}

// Make makes the rows of C.Rows that are not there yet, and keeps those an earlier run made. A row takes its place only
// when it is what hao's rows say.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer wrapErr(ctx, &err)
	if c.mount == nil {
		return fmt.Errorf("metallib: mount callback is required")
	}
	var need []artifact.RowHandle
	var needNames []string
	for _, name := range c.Rows {
		row, ok := c.Store.Find(name)
		if !ok || len(row.SHA256()) != 64 || profile[name] == "" {
			return fmt.Errorf("hao's files have no checksum or list of libraries for %s", name)
		}
		if ok, err := kept(ctx, rep, row); ok || err != nil {
			if err != nil {
				return err
			}
			continue
		}
		need = append(need, row)
		needNames = append(needNames, name)
	}
	if len(need) == 0 {
		rep.Keep()
		return nil
	}
	dir, err := os.MkdirTemp(c.Work, "metallib-") // only this user can open it
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	rep.Undo("remove "+dir, func(context.Context) error { return os.RemoveAll(dir) })
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "rows")
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	var knownByRow map[string]map[string]string
	var countByRow map[string]int
	err = c.mount(ctx, rep, dir, c.Image, func(sys *os.Root) (merr error) {
		knownByRow, countByRow, merr = stageFromSystemWith(ctx, rep, c.Top, sys, c.Repair, c.run, needNames, c.Commit, c.Threads, out, false)
		return merr
	})
	if err != nil {
		return err
	}
	for _, row := range need {
		rep.Item(row.Name())
		rowDir := filepath.Join(out, row.Name())
		known := knownByRow[row.Name()]
		got, err := row.HashKnown(ctx, rowDir, known, rep.Add)
		if err != nil {
			return err
		}
		if got != row.SHA256() {
			for _, name := range slices.Sorted(maps.Keys(known)) {
				rep.Log(work.Error, fmt.Sprintf("%s: %s  %s", row.Name(), known[name], name))
			}
			return &work.Stop{What: what + " did not come out as this release expects", Why: "a checksum is different", Left: "they were removed",
				Do: []string{again}, Err: fmt.Errorf("%s: %s, want %s", row.Name(), got, row.SHA256())}
		}
		if err := writeBuildRecord(ctx, rowDir, row.Name(), c.Commit, c.Repair.SHA256, countByRow[row.Name()], got); err != nil {
			return err
		}
	}
	n := 0
	for _, row := range need {
		if err := put(filepath.Join(out, row.Name()), row.Path()); err != nil {
			return work.StopFailed(what+" could not be put in place", err)
		}
		n += countByRow[row.Name()]
	}
	rep.Item("")
	rep.Note(fmt.Sprintf("%d libraries repaired and checked", n))
	return nil
}

// StageFromSystem repairs the requested metallib rows from a read-only repo root and mounted System root
// strictly into stageDir/<rowName>/..., writing SHA256SUMS, SOURCES, and build.json for each row.
func StageFromSystem(
	ctx context.Context,
	rep *work.Report,
	repoDir string,
	sys *os.Root,
	w worker.Worker,
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
	rows []string,
	commit string,
	stageDir string,
) error {
	_, _, err := stageFromSystemWith(ctx, rep, repoDir, sys, w, runWorker, rows, commit, 0, stageDir, true)
	return err
}

func stageFromSystemWith(
	ctx context.Context,
	rep *work.Report,
	repoDir string,
	sys *os.Root,
	w worker.Worker,
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
	rows []string,
	commit string,
	threads int,
	stageDir string,
	writeBuild bool,
) (knownByRow map[string]map[string]string, countByRow map[string]int, err error) {
	defer wrapErr(ctx, &err)
	if runWorker == nil {
		runWorker = func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error) {
			return w.Run(ctx, rep, req, out)
		}
	}
	type stagedPart struct {
		name string
		libs []shaderrepair.Library
	}
	var parts []stagedPart
	for _, name := range rows {
		if profile[name] == "" {
			return nil, nil, fmt.Errorf("hao's files have no list of libraries for %s", name)
		}
		libs, err := read(filepath.Join(repoDir, profiles, profile[name]), name)
		if err != nil {
			return nil, nil, &work.Stop{What: what + " cannot be made", Why: "hao's list of them cannot be used", Left: "nothing was put in place",
				Do: []string{"Send a report: it is a fault in this release of hao."}, Err: err}
		}
		parts = append(parts, stagedPart{name: name, libs: libs})
	}
	if len(parts) == 0 {
		return map[string]map[string]string{}, map[string]int{}, nil
	}
	if threads <= 0 {
		threads = min(runtime.NumCPU(), 16)
	}
	req := shaderrepair.Request{Threads: threads}
	for _, p := range parts {
		for _, l := range p.libs {
			req.Libraries = append(req.Libraries, shaderrepair.Library{Source: filepath.Join(sys.Name(), l.Path), Path: p.name + "/" + l.Path, Profile: l.Profile})
		}
	}
	res, err := runWorker(ctx, rep, w, req, stageDir)
	if err != nil {
		return nil, nil, err
	}
	sums := map[string]string{}
	for _, f := range res.Files {
		sums[f.Path] = f.SHA256
	}
	var add func(int64)
	if rep != nil {
		rep.Phase("checking", 0)
		add = rep.Add
	}
	sources := map[string]string{}
	for _, p := range parts {
		for _, l := range p.libs {
			sum, err := work.HashFile(ctx, sys, l.Path, add)
			if err != nil {
				return nil, nil, failed("a library of macOS 27 could not be read", err)
			}
			sources[l.Path] = sum
		}
	}
	knownByRow = map[string]map[string]string{}
	countByRow = map[string]int{}
	for _, p := range parts {
		dir := filepath.Join(stageDir, p.name)
		var sumBuf, srcBuf strings.Builder
		known := map[string]string{}
		for _, l := range p.libs {
			got, ok := sums[p.name+"/"+l.Path]
			if !ok {
				return nil, nil, failed(what+" are not all there", fmt.Errorf("the worker made no %s for %s", l.Path, p.name))
			}
			known[l.Path] = got
			fmt.Fprintf(&sumBuf, "%s  %s\n", got, l.Path)
			fmt.Fprintf(&srcBuf, "%s  %s\n", sources[l.Path], l.Path)
		}
		for name, text := range map[string]string{"SHA256SUMS": sumBuf.String(), "SOURCES": srcBuf.String()} {
			sum, err := writeRecord(ctx, filepath.Join(dir, name), text)
			if err != nil {
				return nil, nil, err
			}
			known[name] = sum
		}
		if writeBuild {
			if err := writeBuildRecord(ctx, dir, p.name, commit, w.SHA256, len(p.libs), ""); err != nil {
				return nil, nil, err
			}
		}
		knownByRow[p.name] = known
		countByRow[p.name] = len(p.libs)
	}
	return knownByRow, countByRow, nil
}

func writeRecord(ctx context.Context, file, text string) (sum string, err error) {
	if sum, _, err = work.NewFile(ctx, nil, file, 0o644, strings.NewReader(text), nil); err == nil {
		err = os.Chmod(file, 0o644)
	}
	return sum, err
}

func writeBuildRecord(ctx context.Context, dir, rowName, commit, workerSHA string, nLibs int, contentSHA string) error {
	rec := map[string]any{
		"unit":          "src/installer/hao-tui/work/metallib",
		"commit":        commit,
		"worker_sha256": workerSHA,
		"profile":       filepath.Join(profiles, profile[rowName]),
		"libraries":     nLibs,
	}
	if contentSHA != "" {
		rec["content_sha256"] = contentSHA
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	_, err = writeRecord(ctx, filepath.Join(dir, "build.json"), string(b)+"\n")
	return err
}

// read is the list of libraries FILE gives the row ROW: "RECIPE PATH" lines, # for a comment.
func read(file, row string) ([]shaderrepair.Library, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var out []shaderrepair.Library
	for i, line := range strings.Split(string(b), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		recipe, path, _ := strings.Cut(line, " ")
		path = strings.TrimSpace(path)
		if recipes[recipe] == "" || !filepath.IsLocal(path) || path != filepath.Clean(path) {
			return nil, fmt.Errorf("%s:%d: not a recipe the worker knows and a path in the System: %q", file, i+1, line)
		}
		out = append(out, shaderrepair.Library{Path: path, Profile: recipes[recipe]})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s names no library for %s", file, row)
	}
	return out, nil
}

// kept reports a row of an earlier run that is there and right. One that is there and not right is refused: it is not
// made over.
func kept(ctx context.Context, rep *work.Report, row artifact.RowHandle) (bool, error) {
	if _, err := os.Lstat(row.Path()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	rep.Phase("checking", 0) // how much there is to read is not known before it is read
	rep.Item(row.Name())
	err := row.Check(ctx, rep.Add)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	if err != nil {
		return false, &work.Stop{What: what + " that are there are not the ones this release names", Why: "a checksum is different",
			Left: "they were not overwritten", Do: []string{"Move " + row.Path() + " away and start again: hao makes them again."}, Err: err}
	}
	return true, nil
}

// put moves the checked row DIR to its place PATH, never over something that came since.
func put(dir, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := unix.RenamexNp(dir, path, unix.RENAME_EXCL); err != nil {
		return &fs.PathError{Op: "move", Path: path, Err: err}
	}
	return nil
}

// failed is ERR while making the rows, in a person's words.
func failed(why string, err error) error {
	return &work.Stop{What: what + " could not be made", Why: why, Left: "nothing was put in place", Do: []string{again}, Err: err}
}
