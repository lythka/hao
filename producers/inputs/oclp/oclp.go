// Package oclp makes the row oclp_hardware: the files OpenCore Legacy Patcher selects for a Mac's older graphics, Wi-Fi and
// audio, taken out of its PatcherSupportPkg image, with the map that says where each goes and the program that installs
// them. macOS's ditto copies the files; hao's part is to say which, and to write down what they are.
package oclp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/producers/inputs/apple27"
)

// Row is the row the step makes, work.MakeStep(Row) among the steps.
const Row = "oclp_hardware"

// unit is where the hao tree keeps the map and the program that installs the files.
const unit = "release/host-tools/oclp-hardware"

// passphrase opens PatcherSupportPkg's image. It is no secret: OpenCore Legacy Patcher's public source attaches the image
// with it.
const passphrase = "password"

// Config is what the row is made from.
type Config struct {
	Top   string            // the hao tree: the hardware map and the program the row carries
	Store artifact.RowStore // its rows: where the row goes and what it must be

	Image     string // PatcherSupportPkg's Universal-Binaries.dmg (input row psp_2.0.5); it must not be attached elsewhere
	ImagePin  apple27.Pin
	Source    string // OpenCore Legacy Patcher's source archive (input row oclp_source)
	SourcePin apple27.Pin
	Work      string // a folder of this user's on the row's volume; the row's size is used there until it is checked
	Commit    string // hao's commit, for the row's record
	Profile   string // hardware profile name under release/host-tools/oclp-hardware/profiles/<Profile>.json (defaults to "mbp92")

	mounted func(ctx context.Context, rep *work.Report, dir, image string, fn func(*os.Root) error, options ...string) error // a test gives a folder
	staged  func(artifact.RowHandle)                                                                                         // and looks at the row before it is checked
}

// maker is one run of the step. Everything it makes is in dir until it is checked.
type maker struct {
	Config
	rep     *work.Report
	row     artifact.RowHandle
	profile *profile
	dir     string
	out     string // the row in dir
	signed  bool   // PatcherSupportPkg says its files carry OpenCore Legacy Patcher's signature
	inputs  map[string]any
}

// Make makes the row, or keeps it when an earlier run did. It takes its place only when it is what hao's rows say.
func Make(ctx context.Context, rep *work.Report, c Config) (err error) {
	m := &maker{Config: c, rep: rep, inputs: map[string]any{}}
	if m.mounted == nil {
		m.mounted = apple27.Mounted
	}
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = apple27.Failed("the files for this Mac's older hardware could not be made", err)
		}
	}()
	var ok bool
	if m.row, ok = c.Store.Find(Row); !ok || len(m.row.SHA256()) != 64 {
		return fmt.Errorf("hao's files have no checksum for %s", Row)
	}
	if ok, err := m.kept(ctx); ok || err != nil {
		return err
	}
	profileName := c.Profile
	if profileName == "" {
		profileName = "mbp92"
	}
	if strings.ContainsAny(profileName, "/\\") || profileName == "." || profileName == ".." {
		return fmt.Errorf("invalid OCLP hardware profile name %q", profileName)
	}
	if m.profile, err = readProfile(filepath.Join(c.Top, unit, "profiles", profileName+".json")); err != nil {
		return err
	}
	if m.dir, err = os.MkdirTemp(c.Work, "oclp-"); err != nil {
		return err
	}
	if m.dir, err = filepath.Abs(m.dir); err != nil {
		return err
	}
	// Undo again at the job's end: after a fault in hao, or when something still held a file now. It says what failed.
	rep.Undo("remove "+m.dir, func(context.Context) error { return os.RemoveAll(m.dir) })
	defer func() { _ = os.RemoveAll(m.dir) }()
	m.out = filepath.Join(m.dir, "row")

	rep.Phases(3)
	if err := m.open(ctx); err != nil {
		return err
	}
	if err := m.copy(ctx); err != nil {
		return err
	}
	if err := m.finish(ctx); err != nil {
		return err
	}
	rep.Note(fmt.Sprintf("%d parts, checked", len(m.profile.selected())))
	return nil
}

// StageFromMount extracts the selected OCLP hardware payload from an already-mounted read-only
// PatcherSupportPkg DMG root, the verified OCLP source tarball, and the checkout's hardware profile
// strictly into stageDir without mutating any row store.
func StageFromMount(
	ctx context.Context,
	rep *work.Report,
	repoDir string,
	pspRoot *os.Root,
	sourcePath string,
	sourcePin apple27.Pin,
	imagePath, imageSHA, profileName, commit, stageDir string,
) (err error) {
	m := &maker{
		Config: Config{
			Top:       repoDir,
			Image:     imagePath,
			Source:    sourcePath,
			SourcePin: sourcePin,
			Commit:    commit,
			Profile:   profileName,
		},
		rep:    rep,
		out:    stageDir,
		inputs: map[string]any{},
	}
	defer func() {
		var s *work.Stop
		switch {
		case err == nil:
		case ctx.Err() != nil:
			err = context.Cause(ctx)
		case !errors.As(err, &s):
			err = apple27.Failed("the files for this Mac's older hardware could not be made", err)
		}
	}()
	if profileName == "" {
		profileName = "mbp92"
	}
	if strings.ContainsAny(profileName, "/\\") || profileName == "." || profileName == ".." {
		return fmt.Errorf("invalid OCLP hardware profile name %q", profileName)
	}
	if m.profile, err = readProfile(filepath.Join(repoDir, unit, "profiles", profileName+".json")); err != nil {
		return err
	}
	if imageSHA != m.profile.Image {
		return unusable("PatcherSupportPkg's image", "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", imagePath, imageSHA, m.profile.Image))
	}
	m.inputs["psp_archive"] = map[string]string{"path": resolved(imagePath), "sha256": imageSHA}
	if err := os.MkdirAll(filepath.Join(stageDir, "payload"), 0o755); err != nil {
		return err
	}
	if rep != nil {
		rep.Item(filepath.Base(sourcePath))
	}
	sum, got, err := m.takeRepair(ctx, filepath.Join(stageDir, "payload", filepath.Base(repair)))
	if err != nil {
		return unusable("OpenCore Legacy Patcher's source", "it could not be read", err)
	}
	if sum != sourcePin.SHA256 {
		return unusable("OpenCore Legacy Patcher's source", "it is not the file this release names", fmt.Errorf("%s: sha256 %s, want %s", sourcePath, sum, sourcePin.SHA256))
	}
	m.inputs["rsr_repair"] = map[string]string{"path": resolved(sourcePath) + ":" + repair, "sha256": got}
	if err := m.take(ctx, pspRoot.Name()); err != nil {
		return err
	}
	if err := m.tools(); err != nil {
		return err
	}
	_, err = m.record(ctx)
	return err
}

// kept reports the row of an earlier run that is there and right. Anything else at its place is refused: it is not this
// step's to delete, and the row is never made over it.
func (m *maker) kept(ctx context.Context) (bool, error) {
	if _, err := os.Lstat(m.row.Path()); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	total, err := size(m.row.Path())
	if err != nil {
		return false, err
	}
	m.rep.Phase("checking", total)
	err = m.row.Check(ctx, m.rep.Add)
	if ctx.Err() != nil {
		return false, context.Cause(ctx)
	}
	if err != nil {
		return false, &work.Stop{What: "the files for this Mac's older hardware are in the way", Why: "what is at their place is not what this release expects",
			Left: "nothing was changed", Do: []string{"Move " + m.row.Path() + " away and start again."}, Err: err}
	}
	m.rep.Keep()
	return true, nil
}

// finish writes the row's record, checks the row and gives it its place.
func (m *maker) finish(ctx context.Context) error {
	total, err := size(m.out)
	if err != nil {
		return err
	}
	m.rep.Phase("checking", total)
	m.rep.Item(Row)
	known, err := m.record(ctx)
	if err != nil {
		return err
	}
	staged := m.row.At(m.out)
	if m.staged != nil {
		m.staged(staged)
	}
	got, err := staged.HashKnown(ctx, m.out, known, nil)
	if err == nil && got != staged.SHA256() {
		err = fmt.Errorf("%s: %s, want %s", staged.Name(), got, staged.SHA256())
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return &work.Stop{What: "the files for this Mac's older hardware did not come out as this release expects", Why: "a checksum is different",
			Left: "they were removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
	}
	if err := os.MkdirAll(filepath.Dir(m.row.Path()), 0o755); err != nil {
		return apple27.Failed("the files for this Mac's older hardware could not be put in place", err)
	}
	if err := os.Rename(m.out, m.row.Path()); err != nil {
		return apple27.Failed("the files for this Mac's older hardware could not be put in place", err)
	}
	return nil
}

// size is how many bytes the files at P hold.
func size(p string) (n int64, err error) {
	err = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		st, err := d.Info()
		if err == nil {
			n += st.Size()
		}
		return err
	})
	return n, err
}

// unusable is an input that is not what the release names.
func unusable(what, why string, err error) error {
	return &work.Stop{What: what + " cannot be used", Why: why, Left: "nothing was made from it",
		Do: []string{"Start again: hao downloads the file again when it is not the right one."}, Err: err}
}
