package cryptex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

// The store of sealed image pairs between builds (cryptex_cache.py). Building and sealing the two images is most of
// the userspace step's time and depends only on the rows it reads, the code that builds them and the builder's tools.
// A key over all of them names one pair. The host writes its part of the key and the entries that match it into the
// store's folder; the builder adds its own lines. A pair that is reused is byte for byte the one stored: a sealed
// image is not reproducible, each build has its own volume UUID and seal.

const (
	storeSchema = 1
	// BuilderLine names the program that builds the images here. The store keys a pair on the code that made it; the
	// host's lines name the recipe's Python, so a pair this program built is not taken for one Python built, nor the
	// other way round. Raise the number with any change here that changes the images.
	BuilderLine = "builder step go 1"
	chunk       = 1 << 20
	seekData    = 4
	seekHole    = 3
)

// appleApp is the record of an App cryptex that is Apple's image as it is.
const appleApp = "Apple's app.dmg"

// Store is the folder of a build's share: key.json from the host, in/KEY/ the entry it staged, out/ for a new one.
type Store struct {
	Folder string
	Lines  []string
	Key    string
	say    func(string, ...any)
	now    func() time.Time
}

func fileSHA256(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, contextReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(b []byte) (int, error) {
	if err := context.Cause(c.ctx); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// TargetLines are the key lines of the target the images are made for: its model and the part of its platform data
// they depend on, the model gates.
func TargetLines(target cachefix.Target) ([]string, error) {
	model, gates := target.Model, "none"
	if model == "" {
		model = "none"
	}
	if target.Data != nil {
		v, err := pyjson.Decode(target.Data)
		if err != nil {
			return nil, fmt.Errorf("the target's platform data: %w", err)
		}
		if o, ok := v.(*pyjson.Object); ok && o.Get("model_gates") != nil {
			sum := sha256.Sum256(pyjson.Dumps(o.Get("model_gates"), -1, true))
			gates = hex.EncodeToString(sum[:])
		}
	}
	return []string{"target model " + model, "target model_gates " + gates}, nil
}

// builderLines are the key lines of the builder's tools that format, fill and seal the images, and of the target.
func (t *Tools) builderLines(ctx context.Context, target cachefix.Target) ([]string, error) {
	build, err := t.apple()(ctx, "/usr/bin/sw_vers", "-buildVersion")
	if err != nil {
		return nil, err
	}
	if t.Kit == nil || t.Python == "" {
		return nil, errors.New("the kit's Python is not known")
	}
	python, err := t.Kit(ctx, t.Python, "-I", "-c", "import sys; print(sys.version.split()[0])")
	if err != nil {
		return nil, err
	}
	lines := []string{"builder macOS " + strings.TrimSpace(string(build)), "builder python " + strings.TrimSpace(string(python))}
	for _, tool := range []string{"newfs_apfs", "apfs_prepare_cryptex"} {
		sum, err := fileSHA256(ctx, filepath.Join(apfsTools, tool))
		if err != nil {
			return nil, err
		}
		lines = append(lines, "builder "+tool+" "+sum)
	}
	more, err := TargetLines(target)
	return append(append(lines, more...), BuilderLine), err
}

// OpenStore reads the host's part of the key from FOLDER and completes it with the builder's lines.
func OpenStore(folder string, builder []string) (*Store, error) {
	data, err := os.ReadFile(filepath.Join(folder, "key.json"))
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(folder, "key.json"), err)
	}
	o, ok := v.(*pyjson.Object)
	if !ok || o.List("host_lines") == nil {
		return nil, fmt.Errorf("%s has no host_lines", filepath.Join(folder, "key.json"))
	}
	s := &Store{Folder: folder, now: time.Now, say: func(string, ...any) {}}
	for _, l := range o.List("host_lines") {
		line, ok := l.(string)
		if !ok {
			return nil, fmt.Errorf("%s: a key line is no text", filepath.Join(folder, "key.json"))
		}
		s.Lines = append(s.Lines, line)
	}
	s.Lines = append(s.Lines, builder...)
	sum := sha256.Sum256([]byte(strings.Join(s.Lines, "\n") + "\n"))
	s.Key = hex.EncodeToString(sum[:])[:24]
	return s, nil
}

// result writes the outcome to result.json, for the host, and to the log. It is not part of the image.
func (s *Store) result(outcome string, details *pyjson.Object) error {
	record := pyjson.New().Set("key", s.Key).Set("outcome", outcome)
	text := ""
	if details != nil {
		for _, k := range details.Keys() {
			record.Set(k, details.Get(k))
		}
		text = string(pyjson.Dumps(details, -1, false))
	}
	s.say("cryptex cache: %s %s %s", outcome, s.Key, text)
	return writeNew(filepath.Join(s.Folder, "result.json"), append(pyjson.Dumps(record, 2, false), '\n'), 0o644)
}

// writeNew puts DATA at PATH through a new file beside it.
func writeNew(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".new"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// seconds is a duration as the records keep it: seconds with one decimal.
func seconds(d time.Duration) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(d.Seconds(), 'f', 1, 64), 64)
	return v
}

// fileRecord is {sha256, size} of a copied file.
func fileRecord(sum string, size int64) *pyjson.Object {
	return pyjson.New().Set("sha256", sum).Set("size", json.Number(strconv.FormatInt(size, 10)))
}

func sameFile(got *pyjson.Object, want any) bool { return pyjson.Equal(got, want) }

// Restore copies the stored pair for this key to OSWORK and APPWORK, both new files, and checks each against the
// sha256 its entry records. It returns the entry's counts and App record. Nil with no error is a miss, or a stored
// image that is not the one recorded: then nothing is left at OSWORK and APPWORK, and the images are built.
func (s *Store) Restore(ctx context.Context, rep *work.Report, osWork, appWork, payload string) (counts, app *pyjson.Object, err error) {
	dir := filepath.Join(s.Folder, "in", s.Key)
	if st, err := os.Stat(filepath.Join(dir, "entry.json")); err != nil || !st.Mode().IsRegular() {
		return nil, nil, s.result("miss", nil)
	}
	data, err := os.ReadFile(filepath.Join(dir, "entry.json"))
	if err != nil {
		return nil, nil, err
	}
	started := s.now()
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", filepath.Join(dir, "entry.json"), err)
	}
	entry, _ := v.(*pyjson.Object)
	lines := make([]any, len(s.Lines))
	for i, l := range s.Lines {
		lines[i] = l
	}
	if entry == nil {
		entry = pyjson.New()
	}
	if schema, ok := entry.Int("schema"); !ok || schema != storeSchema || entry.Str("key") != s.Key || !pyjson.Equal(entry.Get("lines"), lines) {
		return nil, nil, s.result("miss", pyjson.New().Set("reason", "entry does not match the key lines"))
	}
	files, counts, app := entry.Obj("files"), entry.Obj("counts"), entry.Obj("app")
	fromPayload, isBool := entry.Get("app_from_payload").(bool)
	if files == nil || counts == nil || app == nil || !isBool {
		return nil, nil, fmt.Errorf("%s: the entry is incomplete", filepath.Join(dir, "entry.json"))
	}
	discard := func() error { return errors.Join(removeFile(osWork), removeFile(appWork)) }
	targets := [][2]string{{"os.dmg", osWork}}
	if fromPayload {
		if err := copyPlain(ctx, rep, filepath.Join(payload, "app.dmg"), appWork); err != nil {
			return nil, nil, errors.Join(err, discard())
		}
	} else {
		targets = append(targets, [2]string{"app.dmg", appWork})
	}
	for _, t := range targets {
		sum, size, err := copyAllocated(ctx, rep, filepath.Join(dir, t[0]), t[1])
		if err != nil {
			return nil, nil, errors.Join(err, discard())
		}
		if got := fileRecord(sum, size); !sameFile(got, files.Get(t[0])) {
			if err := discard(); err != nil {
				return nil, nil, err
			}
			return nil, nil, s.result("corrupt", pyjson.New().Set("file", t[0]).Set("want", files.Get(t[0])).Set("got", got))
		}
	}
	if err := s.result("hit", pyjson.New().Set("seconds", seconds(s.now().Sub(started))).Set("files", files)); err != nil {
		return nil, nil, errors.Join(err, discard())
	}
	return counts, app, nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Keep puts the pair just built into out/KEY/ with its record; the host moves it into its store. The entry appears
// under its key only when it is complete.
func (s *Store) Keep(ctx context.Context, rep *work.Report, osWork, appWork string, counts, app *pyjson.Object) (err error) {
	started := s.now()
	out := filepath.Join(s.Folder, "out")
	if err := os.Mkdir(out, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	partial := filepath.Join(out, ".partial-"+s.Key)
	if err := os.Mkdir(partial, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(partial))
		}
	}()
	fromPayload := app.Str("image") == appleApp
	files := pyjson.New()
	sum, size, err := copyAllocated(ctx, rep, osWork, filepath.Join(partial, "os.dmg"))
	if err != nil {
		return err
	}
	files.Set("os.dmg", fileRecord(sum, size))
	if !fromPayload {
		if sum, size, err = copyAllocated(ctx, rep, appWork, filepath.Join(partial, "app.dmg")); err != nil {
			return err
		}
		files.Set("app.dmg", fileRecord(sum, size))
	}
	lines := make([]any, len(s.Lines))
	for i, l := range s.Lines {
		lines[i] = l
	}
	entry := pyjson.New().Set("schema", storeSchema).Set("key", s.Key).Set("lines", lines).Set("files", files).
		Set("app_from_payload", fromPayload).Set("counts", pyjson.Clone(counts)).Set("app", pyjson.Clone(app))
	if err = writeNew(filepath.Join(partial, "entry.json"), append(pyjson.Dumps(entry, 2, false), '\n'), 0o644); err != nil {
		return err
	}
	if err = os.Rename(partial, filepath.Join(out, s.Key)); err != nil {
		return err
	}
	return s.result("stored", pyjson.New().Set("seconds", seconds(s.now().Sub(started))).Set("files", files))
}

// copyPlain copies SOURCE to the new file TARGET.
func copyPlain(ctx context.Context, rep *work.Report, source, target string) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(counting(rep, out), contextReader{ctx, in})
	return errors.Join(err, out.Close())
}

func counting(rep *work.Report, w io.Writer) io.Writer {
	if rep == nil {
		return w
	}
	return rep.Writer(w)
}

// dataAt is the next offset with data at or after AT: SIZE when only a hole is left, AT when the file system cannot
// say.
func dataAt(f *os.File, at, size int64) int64 {
	n, err := f.Seek(at, seekData)
	if err != nil {
		if errors.Is(err, syscall.ENXIO) {
			return size
		}
		return at
	}
	return n
}

func holeAt(f *os.File, at, size int64) int64 {
	n, err := f.Seek(at, seekHole)
	if err != nil {
		return size
	}
	return min(n, size)
}

// holeMap is the holes of F as [start, end), in order; none when the file system cannot report them.
func holeMap(f *os.File) ([][2]int64, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var holes [][2]int64
	for at, size := int64(0), st.Size(); at < size; {
		start := holeAt(f, at, size)
		if start >= size {
			break
		}
		end := dataAt(f, start, size)
		if end == start {
			return nil, nil
		}
		holes = append(holes, [2]int64{start, end})
		at = end
	}
	return holes, nil
}

var zeros = make([]byte, chunk)

// Allocate writes zeros over every hole of the file at PATH and returns the bytes filled. The boot grafts the
// cryptex images from Preboot, and the APFS graft cannot map a hole ("_graft_dev_read: blockmap lut lookup failed",
// then SIGBUS in the shared cache), although a hole reads as zeros everywhere else: the sha256 and a sealed volume's
// root hash stay. It refuses before the first write when the volume has less free space than the holes and 1 GiB.
func Allocate(ctx context.Context, rep *work.Report, path string) (int64, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	holes, err := holeMap(f)
	if err != nil {
		return 0, err
	}
	var need int64
	for _, h := range holes {
		need += h[1] - h[0]
	}
	if need > 0 {
		var st syscall.Statfs_t
		if err := syscall.Fstatfs(int(f.Fd()), &st); err != nil {
			return 0, err
		}
		if free := int64(st.Bavail) * int64(st.Bsize); free < need+1<<30 {
			return 0, fmt.Errorf("%s: %d bytes of holes to fill (#90), %d bytes free; nothing was written", path, need, free)
		}
	}
	for _, h := range holes {
		for at := h[0]; at < h[1]; {
			if err := context.Cause(ctx); err != nil {
				return 0, err
			}
			n, err := f.WriteAt(zeros[:min(chunk, h[1]-at)], at)
			if err != nil {
				return 0, err
			}
			at += int64(n)
			if rep != nil {
				rep.Add(int64(n))
			}
		}
	}
	if err := f.Sync(); err != nil {
		return 0, err
	}
	left, err := holeMap(f)
	if err != nil {
		return 0, err
	}
	if len(left) > 0 {
		return 0, fmt.Errorf("%s: %d holes left after allocating (%v)", path, len(left), left[:min(3, len(left))])
	}
	return need, f.Close()
}

// copyAllocated copies SOURCE to the new file TARGET, fully allocated: a hole of the source is written as zeros. It
// returns the sha256 and size of the bytes read, holes hashed as zeros. A failed copy leaves no file.
func copyAllocated(ctx context.Context, rep *work.Report, source, target string) (sum string, size int64, err error) {
	src, err := os.Open(source)
	if err != nil {
		return "", 0, err
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return "", 0, err
	}
	size = st.Size()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", 0, err
	}
	defer func() {
		if err = errors.Join(err, dst.Close()); err != nil {
			err = errors.Join(err, os.Remove(target))
		}
	}()
	h := sha256.New()
	buffer := make([]byte, chunk)
	write := func(b []byte, at int64) error {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		h.Write(b)
		if _, err := dst.WriteAt(b, at); err != nil {
			return err
		}
		if rep != nil {
			rep.Add(int64(len(b)))
		}
		return nil
	}
	for at := int64(0); at < size; {
		data := dataAt(src, at, size)
		for at < data { // a hole of the source
			n := min(chunk, data-at)
			if err := write(zeros[:n], at); err != nil {
				return "", 0, err
			}
			at += n
		}
		if at >= size {
			break
		}
		end := holeAt(src, at, size)
		for at < end {
			n, err := src.ReadAt(buffer[:min(chunk, end-at)], at)
			if n == 0 {
				return "", 0, fmt.Errorf("%s: short read at %d of %d: %w", source, at, size, err)
			}
			if err := write(buffer[:n], at); err != nil {
				return "", 0, err
			}
			at += int64(n)
		}
	}
	if err := dst.Truncate(size); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), size, nil
}

// readObject reads the JSON object in the file at PATH, its keys in their order.
func readObject(path string) (*pyjson.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	o, ok := v.(*pyjson.Object)
	if err != nil || !ok {
		return nil, fmt.Errorf("%s is no JSON object", path)
	}
	return o, nil
}
