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
	Threads   int // modules repaired at once, 1 to 16; 0: this Mac's processors
	Mount     func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error
	RunWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error)

	mount func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error // tests
	run   func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error)
}

// part is one row to make and its libraries: their paths in the System and the worker's profile for each.
type part struct {
	row  artifact.RowHandle
	libs []shaderrepair.Library
}

// Make makes the rows of C.Rows that are not there yet, and keeps those an earlier run made. A row takes its place only
// when it is what hao's rows say.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = work.StopFailed(what+" could not be made", err)
		}
	}()
	if c.mount == nil {
		if c.Mount != nil {
			c.mount = c.Mount
		} else {
			return fmt.Errorf("metallib: Mount callback is required")
		}
	}
	if c.run == nil {
		if c.RunWorker != nil {
			c.run = c.RunWorker
		} else {
			c.run = func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error) {
				return w.Run(ctx, rep, req, out)
			}
		}
	}
	var parts []part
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
		libs, err := read(filepath.Join(c.Top, profiles, profile[name]), name)
		if err != nil {
			return &work.Stop{What: what + " cannot be made", Why: "hao's list of them cannot be used", Left: "nothing was put in place",
				Do: []string{"Send a report: it is a fault in this release of hao."}, Err: err}
		}
		parts = append(parts, part{row, libs})
	}
	if len(parts) == 0 {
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
	// Undo again at the job's end: after a fault in hao, or when something still held a file now.
	rep.Undo("remove "+dir, func(context.Context) error { return os.RemoveAll(dir) })
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "rows")
	if err := os.Mkdir(out, 0o755); err != nil {
		return err
	}
	threads := c.Threads
	if threads <= 0 {
		threads = min(runtime.NumCPU(), 16)
	}
	var sums map[string]string // path below OUT: sha256 of the repairs, read back
	var sources map[string]string
	err = c.mount(ctx, rep, dir, c.Image, func(sys *os.Root) error {
		req := shaderrepair.Request{Threads: threads}
		for _, p := range parts {
			for _, l := range p.libs {
				req.Libraries = append(req.Libraries, shaderrepair.Library{Source: filepath.Join(sys.Name(), l.Path), Path: p.row.Name() + "/" + l.Path, Profile: l.Profile})
			}
		}
		res, err := c.run(ctx, rep, c.Repair, req, out)
		if err != nil {
			return err
		}
		sums = map[string]string{}
		for _, f := range res.Files {
			sums[f.Path] = f.SHA256
		}
		// The System's own libraries, for SOURCES: just read by the worker, so read from memory.
		sources, err = hashSources(ctx, rep, sys, parts)
		return err
	})
	if err != nil {
		return err
	}
	for _, p := range parts {
		if err := finish(ctx, rep, c, p, filepath.Join(out, p.row.Name()), sums, sources); err != nil {
			return err
		}
	}
	n := 0
	for _, p := range parts {
		if err := put(filepath.Join(out, p.row.Name()), p.row.Path()); err != nil {
			return work.StopFailed(what+" could not be put in place", err)
		}
		n += len(p.libs)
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
) (err error) {
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = work.StopFailed(what+" could not be made", err)
		}
	}()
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
			return fmt.Errorf("hao's files have no list of libraries for %s", name)
		}
		libs, err := read(filepath.Join(repoDir, profiles, profile[name]), name)
		if err != nil {
			return &work.Stop{What: what + " cannot be made", Why: "hao's list of them cannot be used", Left: "nothing was put in place",
				Do: []string{"Send a report: it is a fault in this release of hao."}, Err: err}
		}
		parts = append(parts, stagedPart{name: name, libs: libs})
	}
	if len(parts) == 0 {
		return nil
	}
	threads := min(runtime.NumCPU(), 16)
	req := shaderrepair.Request{Threads: threads}
	for _, p := range parts {
		for _, l := range p.libs {
			req.Libraries = append(req.Libraries, shaderrepair.Library{Source: filepath.Join(sys.Name(), l.Path), Path: p.name + "/" + l.Path, Profile: l.Profile})
		}
	}
	res, err := runWorker(ctx, rep, w, req, stageDir)
	if err != nil {
		return err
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
				return failed("a library of macOS 27 could not be read", err)
			}
			sources[l.Path] = sum
		}
	}
	for _, p := range parts {
		dir := filepath.Join(stageDir, p.name)
		var sumBuf, srcBuf strings.Builder
		for _, l := range p.libs {
			got, ok := sums[p.name+"/"+l.Path]
			if !ok {
				return failed(what+" are not all there", fmt.Errorf("the worker made no %s for %s", l.Path, p.name))
			}
			fmt.Fprintf(&sumBuf, "%s  %s\n", got, l.Path)
			fmt.Fprintf(&srcBuf, "%s  %s\n", sources[l.Path], l.Path)
		}
		writeRec := func(name, text string) error {
			file := filepath.Join(dir, name)
			if _, _, err := work.NewFile(ctx, nil, file, 0o644, strings.NewReader(text), nil); err != nil {
				return err
			}
			return os.Chmod(file, 0o644)
		}
		for name, text := range map[string]string{"SHA256SUMS": sumBuf.String(), "SOURCES": srcBuf.String()} {
			if err := writeRec(name, text); err != nil {
				return err
			}
		}
		b, err := json.MarshalIndent(map[string]any{
			"unit":          "src/installer/hao-tui/work/metallib",
			"commit":        commit,
			"worker_sha256": w.SHA256,
			"profile":       filepath.Join(profiles, profile[p.name]),
			"libraries":     len(p.libs),
		}, "", "  ")
		if err != nil {
			return err
		}
		if err := writeRec("build.json", string(b)+"\n"); err != nil {
			return err
		}
	}
	return nil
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

// hashSources is the sha256 of each System library the parts repair, by its path in the System.
func hashSources(ctx context.Context, rep *work.Report, sys *os.Root, parts []part) (map[string]string, error) {
	rep.Phase("checking", 0)
	out := map[string]string{}
	for _, p := range parts {
		for _, l := range p.libs {
			sum, err := work.HashFile(ctx, sys, l.Path, rep.Add)
			if err != nil {
				return nil, failed("a library of macOS 27 could not be read", err)
			}
			out[l.Path] = sum
		}
	}
	return out, nil
}

// finish writes the records of the row P at DIR, the worker's repairs below it, and checks it: it is what its row says.
func finish(ctx context.Context, rep *work.Report, c Config, p part, dir string, sums, sources map[string]string) (err error) {
	rep.Item(p.row.Name())
	var sum, src strings.Builder
	known := map[string]string{}
	for _, l := range p.libs {
		got, ok := sums[p.row.Name()+"/"+l.Path]
		if !ok {
			return failed(what+" are not all there", fmt.Errorf("the worker made no %s for %s", l.Path, p.row.Name()))
		}
		known[l.Path] = got
		fmt.Fprintf(&sum, "%s  %s\n", got, l.Path)
		fmt.Fprintf(&src, "%s  %s\n", sources[l.Path], l.Path)
	}
	// A new file, 0644 whatever the person's umask is.
	record := func(name, text string) (sum string, err error) {
		file := filepath.Join(dir, name)
		if sum, _, err = work.NewFile(ctx, nil, file, 0o644, strings.NewReader(text), nil); err == nil {
			err = os.Chmod(file, 0o644)
		}
		return sum, err
	}
	for name, text := range map[string]string{"SHA256SUMS": sum.String(), "SOURCES": src.String()} {
		if known[name], err = record(name, text); err != nil {
			return err
		}
	}
	got, err := p.row.HashKnown(ctx, dir, known, rep.Add)
	if err != nil {
		return err
	}
	if got != p.row.SHA256() {
		for _, name := range slices.Sorted(maps.Keys(known)) {
			rep.Log(work.Error, fmt.Sprintf("%s: %s  %s", p.row.Name(), known[name], name))
		}
		return &work.Stop{What: what + " did not come out as this release expects", Why: "a checksum is different", Left: "they were removed",
			Do: []string{again}, Err: fmt.Errorf("%s: %s, want %s", p.row.Name(), got, p.row.SHA256())}
	}
	// What made the row: not in its sha256.
	b, err := json.MarshalIndent(map[string]any{"unit": "src/installer/hao-tui/work/metallib", "commit": c.Commit,
		"worker_sha256": c.Repair.SHA256, "profile": filepath.Join(profiles, profile[p.row.Name()]), "libraries": len(p.libs),
		"content_sha256": got}, "", "  ")
	if err == nil {
		_, err = record("build.json", string(b)+"\n")
	}
	return err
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
