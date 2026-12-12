// Package livetext makes the two parts of the row live_text_framework that a release publishes without them, from macOS
// 27's System image on this Mac: runtime/MPSNDArray.metallib, Apple's MPSNDArray shader library with only its barrier
// and atomic calls repaired for the HD 4000's compiler (the shader-repair worker, profile legacy-sync), and
// runtime/detector, TextRecognition's text detector with its input binding rewritten. The row's runtime/build.json
// pins what they are made from and what they must be (src/metal/live-text/on-mac runtime).
package livetext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Row is the row the step completes.
const Row = "live_text_framework"

const (
	library  = "System/Library/Frameworks/MetalPerformanceShaders.framework/Versions/A/Frameworks/MPSNDArray.framework/Versions/A/Resources/default.metallib"
	detector = "System/Library/PrivateFrameworks/TextRecognition.framework/Versions/A/Resources/cr_td_model_v3_e5.mlmodelc.bundle"
	what     = "Live Text's runtime"
	redo     = "Start again. If it happens again, send a report: it is a fault in hao."
)

// The detector takes a 480x480 BGRA pixel_buffer, which does not bind on the HD 4000. Its copy takes the same bytes as a
// uint8 tensor_buffer and transposes them to the tensor the rest of the model uses; nothing else of the model changes.
var rewrites = [][2]string{
	{"pixel_buffer<FMT_32BGRA, shape=[480, 480]> img_input",
		"tensor_buffer<uint8, shape=[480, 480, 4], strides=[1920, 4, 1], interleave_factors=[1, 1, 1]> img_input"},
	{"tensor<uint8, [4, 480, 480]> img_input_tensor_raw = pixel_buffer_to_tensor(input=img_input);",
		`tensor<uint8, [480, 480, 4]> diagnostic_bgra_hwc = tensor_buffer_to_tensor(input=img_input);
        tensor<int32, [3]> diagnostic_bgra_perm = const()[name=string("diagnostic_bgra_perm"), val=tensor<int32, [3]>([2, 0, 1])];
        tensor<uint8, [4, 480, 480]> img_input_tensor_raw = transpose(x=diagnostic_bgra_hwc, perm=diagnostic_bgra_perm);`},
}

// Config is what the row is completed from.
type Config struct {
	Store  artifact.RowStore // where the row is and what it must be
	System string            // macOS 27's System image: filesystem.dmg of golden_gate_userspace
	Repair worker.Worker     // the shader-repair worker: shaderrepair.New; what it must make is set here
	Work      string // a folder of this user's on the row's volume
	RunWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error)

	mount  func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error // tests
	repair func(ctx context.Context, rep *work.Report, source, out, want string) error
}

// Make completes the row, or keeps it when it is whole. Each part takes its place only when it is what the row pins.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	defer func() {
		var s *work.Stop
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if err != nil && !errors.As(err, &s) {
			err = apple27.Failed(what+" could not be made", err)
		}
	}()
	if c.mount == nil {
		c.mount = apple27.Mounted
	}
	if c.repair == nil {
		c.repair = c.run
	}
	row, ok := c.Store.Find(Row)
	if !ok {
		return fmt.Errorf("hao's files have no row %s", Row)
	}
	if row.Check(ctx, nil) == nil {
		rep.Keep()
		return nil
	}
	var record struct {
		Files  map[string]string `json:"files"`
		Inputs struct {
			Library struct {
				Source string `json:"source_sha256"`
			} `json:"MPSNDArray.metallib"`
		} `json:"inputs"`
	}
	b, err := os.ReadFile(filepath.Join(row.Path(), "runtime", "build.json"))
	if err == nil {
		err = json.Unmarshal(b, &record)
	}
	if err != nil {
		return err
	}
	wanted := map[string]string{}
	for k, v := range record.Files {
		if rel, ok := strings.CutPrefix(k, "detector/"); ok {
			wanted[rel] = v
		}
	}
	dir, err := os.MkdirTemp(c.Work, "live-text-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	made, repaired := filepath.Join(dir, "detector"), filepath.Join(dir, "repair")
	err = c.mount(ctx, rep, c.Work, c.System, func(sys *os.Root) error { // beside DIR: removing DIR never reaches into it
		rep.Item(filepath.Base(detector))
		sum, err := work.HashFile(ctx, sys, library, nil)
		if err != nil {
			return err
		}
		if sum != record.Inputs.Library.Source {
			return &work.Stop{What: what + " cannot be made from this System", Why: "its MPSNDArray library is not the one this release was made from",
				Left: "nothing was put in place", Do: []string{"Start again: hao makes the macOS 27 images again when they are not the right ones."},
				Err: fmt.Errorf("%s: sha256 %s, the row records %s", library, sum, record.Inputs.Library.Source)}
		}
		got, err := copyDetector(sys, made)
		if err != nil {
			return err
		}
		if !maps.Equal(got, wanted) {
			return &work.Stop{What: what + " did not come out as this release expects", Why: "the text detector is different",
				Left: "nothing was put in place", Do: []string{redo}, Err: fmt.Errorf("made %v, the row records %v", got, wanted)}
		}
		if err := os.Mkdir(repaired, 0o700); err != nil {
			return err
		}
		return c.repair(ctx, rep, filepath.Join(sys.Name(), library), repaired, record.Files["MPSNDArray.metallib"])
	})
	if err != nil {
		return err
	}
	lib := filepath.Join(repaired, "MPSNDArray.metallib")
	if err := os.Chmod(lib, 0o644); err != nil { // the mode the row's sha256 records
		return err
	}
	for _, f := range [][2]string{{"runtime/MPSNDArray.metallib", lib}, {"runtime/detector", made}} {
		if err := row.Complete(f[0], f[1]); err != nil {
			return err
		}
	}
	rep.Note("repaired, rewritten and checked")
	return nil
}

// StageFromSystem repairs MPSNDArray.metallib and rewrites the TextRecognition detector from a
// read-only mounted System root and partial rowDir strictly into stageDir.
func StageFromSystem(
	ctx context.Context,
	rep *work.Report,
	rowDir string,
	sys *os.Root,
	w worker.Worker,
	runWorker func(ctx context.Context, rep *work.Report, w worker.Worker, req any, out string) (*worker.Result, error),
	stageDir string,
) (err error) {
	defer func() {
		var s *work.Stop
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if err != nil && !errors.As(err, &s) {
			err = apple27.Failed(what+" could not be made", err)
		}
	}()
	var record struct {
		Files  map[string]string `json:"files"`
		Inputs struct {
			Library struct {
				Source string `json:"source_sha256"`
			} `json:"MPSNDArray.metallib"`
		} `json:"inputs"`
	}
	b, err := os.ReadFile(filepath.Join(rowDir, "runtime", "build.json"))
	if err == nil {
		err = json.Unmarshal(b, &record)
	}
	if err != nil {
		return err
	}
	wanted := map[string]string{}
	for k, v := range record.Files {
		if rel, ok := strings.CutPrefix(k, "detector/"); ok {
			wanted[rel] = v
		}
	}
	if rep != nil {
		rep.Item(filepath.Base(detector))
	}
	sum, err := work.HashFile(ctx, sys, library, nil)
	if err != nil {
		return err
	}
	if sum != record.Inputs.Library.Source {
		return &work.Stop{What: what + " cannot be made from this System", Why: "its MPSNDArray library is not the one this release was made from",
			Left: "nothing was put in place", Do: []string{"Start again: hao makes the macOS 27 images again when they are not the right ones."},
			Err: fmt.Errorf("%s: sha256 %s, the row records %s", library, sum, record.Inputs.Library.Source)}
	}
	rtDir := filepath.Join(stageDir, "runtime")
	if err := os.MkdirAll(rtDir, 0o755); err != nil {
		return err
	}
	detDir := filepath.Join(rtDir, "detector")
	got, err := copyDetector(sys, detDir)
	if err != nil {
		return err
	}
	if !maps.Equal(got, wanted) {
		return &work.Stop{What: what + " did not come out as this release expects", Why: "the text detector is different",
			Left: "nothing was put in place", Do: []string{redo}, Err: fmt.Errorf("made %v, the row records %v", got, wanted)}
	}
	repaired, err := os.MkdirTemp(filepath.Dir(stageDir), "livetext-repair-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(repaired)
	c := Config{Repair: w, RunWorker: runWorker}
	if err := c.run(ctx, rep, filepath.Join(sys.Name(), library), repaired, record.Files["MPSNDArray.metallib"]); err != nil {
		return err
	}
	libSrc := filepath.Join(repaired, "MPSNDArray.metallib")
	if err := os.Chmod(libSrc, 0o644); err != nil {
		return err
	}
	return os.Rename(libSrc, filepath.Join(rtDir, "MPSNDArray.metallib"))
}

// run has the shader-repair worker repair SOURCE's legacy synchronization into OUT/MPSNDArray.metallib, which must be WANT.
func (c Config) run(ctx context.Context, rep *work.Report, source, out, want string) error {
	type repairLibrary struct {
		Source  string `json:"source"`
		Path    string `json:"path"`
		Profile string `json:"profile"`
	}
	type repairRequest struct {
		Libraries []repairLibrary `json:"libraries"`
	}
	w := c.Repair
	w.Want = map[string]string{"MPSNDArray.metallib": want}
	lib := repairLibrary{Source: source, Path: "MPSNDArray.metallib", Profile: "legacy-sync"}
	req := repairRequest{Libraries: []repairLibrary{lib}}
	if c.RunWorker != nil {
		_, err := c.RunWorker(ctx, rep, w, req, out)
		return err
	}
	_, err := w.Run(ctx, rep, req, out)
	return err
}

// copyDetector copies the System's text detector to OUT, folders 0755 and files 0644 as the row records them, with its
// input binding rewritten, and gives the sha256 of each file by its path in OUT. A link in it is refused.
func copyDetector(sys *os.Root, out string) (map[string]string, error) {
	src, err := sys.OpenRoot(detector)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	files := map[string]string{}
	err = fs.WalkDir(src.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		to := filepath.Join(out, rel)
		switch {
		case err != nil:
			return err
		case d.Type()&fs.ModeSymlink != 0:
			return fmt.Errorf("a link in the text detector: %s", rel)
		case d.IsDir():
			return errors.Join(os.Mkdir(to, 0o755), os.Chmod(to, 0o755))
		}
		b, err := fs.ReadFile(src.FS(), rel)
		if err == nil && rel == "model.mil" {
			for _, r := range rewrites {
				if n := bytes.Count(b, []byte(r[0])); n != 1 {
					return fmt.Errorf("the text detector's model.mil has %d of %q, not one", n, r[0])
				}
				b = bytes.Replace(b, []byte(r[0]), []byte(r[1]), 1)
			}
		}
		if err == nil {
			files[rel] = work.SHA256(b)
			err = errors.Join(os.WriteFile(to, b, 0o644), os.Chmod(to, 0o644))
		}
		return err
	})
	return files, err
}
