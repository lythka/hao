// Package metal27 makes the two files of the row metal27_installed that a release publishes without them, from macOS
// 27's own x86_64 shared cache in its Rosetta image on this Mac: Metal27, macOS 27's Metal cut out of the cache
// (work/dsc) with a command that re-exports hao's Metal shim, signed ad hoc by codesign; and the cut's report. The
// hao tree's src/metal/adapter/inputs.json pins the cache, the cut and both files (src/metal/adapter/on-mac metal).
package metal27

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/edit/codesig"
	"github.com/lythka/hao/producers/inputs/apple27"
	"github.com/lythka/hao/producers/inputs/dsc"
)

// Row is the row the step completes.
const Row = "metal27_installed"

const (
	metal  = "root/System/Library/Frameworks/Metal.framework/Versions/A/Metal"
	report = "work/Metal27.report.json"
	pins   = "metal/adapter/inputs.json"
	// shim is where hao's Metal shim is installed; the cut's header padding has room for a command naming this path.
	shim = "/usr/lib/libHaoMetalShim.dylib"
	what = "macOS 27's Metal for the HD 4000"
	redo = "Start again. If it happens again, send a report: it is a fault in hao."
)

// Config is what the row is completed from.
type Config struct {
	Top     string            // the hao tree: its pins file says what is cut and made
	Store   artifact.RowStore // where the row is and what it must be
	Rosetta string            // macOS 27's Rosetta image: rosetta.dmg of golden_gate_userspace
	Work    string            // a folder of this user's on the row's volume

	mount func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error // tests
	cut   func(ctx context.Context, dir, image string) (uuid string, data []byte, r *dsc.Report, err error)
}

// Make completes the row, or keeps it when it is whole. Each file takes its place only when it is what the pins say.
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
	if c.cut == nil {
		c.cut = cut
	}
	row, ok := c.Store.Find(Row)
	if !ok {
		return fmt.Errorf("hao's files have no row %s", Row)
	}
	if row.Check(ctx, nil) == nil {
		rep.Keep()
		return nil
	}
	var in struct {
		Cache struct {
			UUID string `json:"uuid"`
		} `json:"x86_64_cache"`
		Metal27 struct {
			Image     string            `json:"image"`
			Cut       string            `json:"cut_sha256"`
			Installed map[string]string `json:"installed"`
		} `json:"metal27"`
	}
	b, err := os.ReadFile(filepath.Join(c.Top, pins))
	if err == nil {
		err = json.Unmarshal(b, &in)
	}
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(c.Work, "metal27-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	rep.Item(filepath.Base(metal))
	var data []byte
	var r *dsc.Report
	err = c.mount(ctx, rep, c.Work, c.Rosetta, func(root *os.Root) error { // beside DIR: removing DIR never reaches into it
		uuid, cut, cr, err := c.cut(ctx, filepath.Join(root.Name(), "System/Library/dyld"), in.Metal27.Image)
		if uuid != "" && uuid != in.Cache.UUID {
			return &work.Stop{What: what + " cannot be made from this Rosetta image", Why: "its shared cache is not the one this release was made for",
				Left: "nothing was put in place", Do: []string{"Start again: hao makes the macOS 27 images again when they are not the right ones."},
				Err: fmt.Errorf("cache %s, the pins name %s", uuid, in.Cache.UUID)}
		}
		data, r = cut, cr
		return err
	})
	if err != nil {
		return err
	}
	differs := func(name, got, want string) error {
		return &work.Stop{What: what + " did not come out as this release expects", Why: "the checksum of " + filepath.Base(name) + " is different",
			Left: "nothing was put in place", Do: []string{redo}, Err: fmt.Errorf("%s: made %s, the pins name %q", name, got, want)}
	}
	if got := work.SHA256(data); got != in.Metal27.Cut {
		return differs("the cut", got, in.Metal27.Cut)
	}
	r.Cache.Directory = "cache" // the cache by its role, not where this Mac attached it
	text, err := r.JSON(2)
	if err != nil {
		return err
	}
	if got := work.SHA256(text); got != in.Metal27.Installed[report] {
		return differs(report, got, in.Metal27.Installed[report])
	}
	if data, err = codesig.AddDylib(data, codesig.LCReexportDylib, shim, 0x10000, 0x10000, 16); err != nil {
		return err
	}
	file := filepath.Join(dir, filepath.Base(metal)) // codesign names the signature after the file
	if err := write(file, data); err != nil {
		return err
	}
	if err := codesig.Codesign(ctx, "-f", "-s", "-", file); err != nil {
		return err
	}
	if data, err = os.ReadFile(file); err == nil {
		data, err = codesig.Reserve(data)
	}
	if err != nil {
		return err
	}
	if got := work.SHA256(data); got != in.Metal27.Installed[metal] {
		return differs(metal, got, in.Metal27.Installed[metal])
	}
	if err := errors.Join(write(file, data), write(filepath.Join(dir, "report"), text)); err != nil {
		return err
	}
	for _, f := range [][2]string{{report, filepath.Join(dir, "report")}, {metal, file}} {
		if err := row.Complete(f[0], f[1]); err != nil {
			return err
		}
	}
	rep.Note("cut, signed and checked")
	return nil
}

// StageFromRosetta cuts, signs, pins, and stages Metal27 and its extraction report from a
// read-only repo root and mounted Rosetta root strictly into stageDir.
func StageFromRosetta(ctx context.Context, rep *work.Report, repoDir string, rosettaRoot *os.Root, stageDir string) (err error) {
	defer func() {
		var s *work.Stop
		if err != nil && ctx.Err() != nil {
			err = context.Cause(ctx)
		} else if err != nil && !errors.As(err, &s) {
			err = apple27.Failed(what+" could not be made", err)
		}
	}()
	var in struct {
		Cache struct {
			UUID string `json:"uuid"`
		} `json:"x86_64_cache"`
		Metal27 struct {
			Image     string            `json:"image"`
			Cut       string            `json:"cut_sha256"`
			Installed map[string]string `json:"installed"`
		} `json:"metal27"`
	}
	b, err := os.ReadFile(filepath.Join(repoDir, pins))
	if err == nil {
		err = json.Unmarshal(b, &in)
	}
	if err != nil {
		return err
	}
	if rep != nil {
		rep.Item(filepath.Base(metal))
	}
	uuid, data, r, err := cut(ctx, filepath.Join(rosettaRoot.Name(), "System/Library/dyld"), in.Metal27.Image)
	if uuid != "" && uuid != in.Cache.UUID {
		return &work.Stop{What: what + " cannot be made from this Rosetta image", Why: "its shared cache is not the one this release was made for",
			Left: "nothing was put in place", Do: []string{"Start again: hao makes the macOS 27 images again when they are not the right ones."},
			Err: fmt.Errorf("cache %s, the pins name %s", uuid, in.Cache.UUID)}
	}
	if err != nil {
		return err
	}
	differs := func(name, got, want string) error {
		return &work.Stop{What: what + " did not come out as this release expects", Why: "the checksum of " + filepath.Base(name) + " is different",
			Left: "nothing was put in place", Do: []string{redo}, Err: fmt.Errorf("%s: made %s, the pins name %q", name, got, want)}
	}
	if got := work.SHA256(data); got != in.Metal27.Cut {
		return differs("the cut", got, in.Metal27.Cut)
	}
	r.Cache.Directory = "cache"
	text, err := r.JSON(2)
	if err != nil {
		return err
	}
	if got := work.SHA256(text); got != in.Metal27.Installed[report] {
		return differs(report, got, in.Metal27.Installed[report])
	}
	if data, err = codesig.AddDylib(data, codesig.LCReexportDylib, shim, 0x10000, 0x10000, 16); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(stageDir), "metal27-sign-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	file := filepath.Join(tmpDir, filepath.Base(metal))
	if err := write(file, data); err != nil {
		return err
	}
	if err := codesig.Codesign(ctx, "-f", "-s", "-", file); err != nil {
		return err
	}
	if data, err = os.ReadFile(file); err == nil {
		data, err = codesig.Reserve(data)
	}
	if err != nil {
		return err
	}
	if got := work.SHA256(data); got != in.Metal27.Installed[metal] {
		return differs(metal, got, in.Metal27.Installed[metal])
	}
	for _, dst := range []struct {
		rel  string
		body []byte
	}{{report, text}, {metal, data}} {
		p := filepath.Join(stageDir, filepath.FromSlash(dst.rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := write(p, dst.body); err != nil {
			return err
		}
	}
	return nil
}

// cut is macOS 27's Metal cut out of the cache family in DIR as the pinned cut was made, and the cache's UUID, also
// when the cut fails.
func cut(ctx context.Context, dir, image string) (string, []byte, *dsc.Report, error) {
	c, err := dsc.Open(dir, "x86_64")
	if err != nil {
		return "", nil, nil, err
	}
	defer c.Close()
	data, r, err := c.Cut(ctx, image, dsc.Options{Form: dsc.AsRevision9})
	return hex.EncodeToString(c.UUID[:]), data, r, err
}

// write makes FILE with B, 0644 whatever the person's umask, as the row's sha256 records it.
func write(file string, b []byte) error {
	return errors.Join(os.WriteFile(file, b, 0o644), os.Chmod(file, 0o644))
}
