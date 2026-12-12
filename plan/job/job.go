package installer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/program"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/disk/dmg"
	diskimg "github.com/lythka/hao/disk/image"
	"github.com/lythka/hao/disk/priv"
	"github.com/lythka/hao/plan/recipe"
	"github.com/lythka/hao/plan/kit"
	"github.com/lythka/hao/plan/place"
	"github.com/lythka/hao/disk/usb"
	"github.com/lythka/hao/plan/fetch"
	"github.com/lythka/hao/plan/jobs"
)

const userspace = "golden_gate_userspace" // the row of macOS 27's images, the one that is made on the drive

// bootMB is the size of the volume the installer starts from. The drive is laid out before its Recovery and its OpenCore are
// made, so it is for the largest there can be: stick.py's boot_mb of BASESYSTEM_MAX_BYTES and OPENCORE_MAX_BYTES.
const bootMB = 1600*102/100 + 64 + 256

const (
	erased  = "the USB drive is erased and holds no installer"
	tryMake = "Make the installer again. The downloads and the parts that are made are kept."
)

// job is one installer being made.
type job struct {
	*Order
	run    *jobs.Run
	target jobs.Target
	dir    string // everything that is not kept: removed when the job ends
	tree   *place.Tree
	root   jobs.Privileged
	drive  *write.Drive
	images  *write.Images // macOS 27's images, in their place on the drive
	row     write.Row     // what they must be
	ipsw    string
	ipswPin artifact.Pin
	toolBin string
	toolPin artifact.Pin
	rows    []string // rows that wait for files this Mac makes
	kdk     string   // Apple's Kernel Debug Kit, expanded: the two tools that read it are told
}

// Make is the job for T, the drive the person confirmed. With T.Image set the installer goes into that new file, T.Expect.Size
// bytes long, and no drive is touched.
func (o *Order) Make(t jobs.Target) func(*jobs.Run) error {
	return func(run *jobs.Run) error { return (&job{Order: o, run: run, target: t}).make() }
}

func (j *job) make() error {
	j.keepLog()
	if err := j.prepare(); err != nil {
		return err
	}
	if err := fetch.All(j.run, j.set, j.Fetch); err != nil { // nothing is erased before every file is here
		return err
	}
	type step struct {
		id work.StepID
		fn func(context.Context, *work.Report) error
	}
	steps := []step{{jobs.StepErase, j.erase}, {jobs.StepPlace, j.place}}
	for _, p := range jobs.Parts(j.Release.Made(), j.Data) {
		steps = append(steps, step{p.ID, j.part(p.Rows)})
	}
	steps = append(steps, step{jobs.StepKit, j.kit}, step{jobs.StepRecovery, j.recovery}, step{jobs.StepBoot, j.boot},
		step{jobs.StepWrite, j.write}, step{jobs.StepVerify, j.verify})
	for _, s := range steps {
		if err := j.run.Step(s.id, s.fn); err != nil {
			return err
		}
	}
	return nil
}

// keepLog keeps the job's log for a report. Without it the installer is made all the same.
func (j *job) keepLog() {
	if j.Logs == "" {
		return
	}
	head := map[string]any{"release": j.Release.Version, "commit": j.record.HaoCommit, "app": true}
	l, err := jobs.NewLogFile(j.Logs, "create-installer", []string{j.record.Model, j.target.Disk + j.target.Image}, head)
	if err != nil {
		j.run.Log(work.Warn, "no log is kept: "+err.Error())
		return
	}
	j.run.Keep(l)
}

// prepare is everything that can be refused before the downloads: the password is asked while the person is there.
func (j *job) prepare() error {
	tmp := filepath.Join(j.Top, "store", "tmp")
	err := os.MkdirAll(tmp, 0o755)
	if err == nil {
		j.dir, err = os.MkdirTemp(tmp, "installer-") // on the rows' volume: what is made there is moved into place
	}
	if err != nil {
		return &work.Stop{What: "hao has no folder to work in", Why: err.Error(), Left: untouched, Err: err, Do: []string{"check the folder hao is in, then try again"}}
	}
	j.run.Undo("removing hao's work files", func(ctx context.Context) error { return errors.Join(detach(ctx, j.dir), removeAll(j.dir)) })
	j.awake()
	j.root, err = j.admin(j.run, "hao erases the drive and prepares its startup files")
	return err
}

// awake keeps this Mac from sleeping while the job runs. The display may sleep.
func (j *job) awake() {
	cmd := exec.Command("/usr/bin/caffeinate", "-ims", "-w", strconv.Itoa(os.Getpid()))
	if cmd.Start() == nil {
		j.run.Undo("letting this Mac sleep again", func(context.Context) error {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil
		})
	}
}

func (j *job) erase(ctx context.Context, rep *work.Report) (err error) {
	if image := j.target.Image; image != "" {
		minimum := j.target.Minimum
		if j.target, err = root.AttachImage(j.run, image, j.target.Expect.Size); err != nil {
			return err
		}
		j.target.Minimum = minimum
	}
	vols, err := j.root.Erase(ctx, j.target, bootMB)
	if err != nil {
		return err
	}
	if j.drive, err = write.Open(ctx, j.Host, j.target.Disk, vols); err != nil {
		return err
	}
	// Before an unfinished image file is detached, and when a fault ends the job: Close twice is nothing.
	j.run.Undo("letting go of the USB drive", func(context.Context) error { _ = j.drive.Close(); return nil })
	return nil
}

func (j *job) place(ctx context.Context, rep *work.Report) (err error) {
	rep.Phases(4) // Unpack has two, and All
	if err := fetch.Unpack(ctx, rep, j.set, j.Fetch); err != nil {
		return err
	}
	got, err := place.All(ctx, rep, j.Top, j.view, j.Fetch.Cache)
	if err != nil {
		return err
	}
	j.rows = got.Waiting
	if j.tree, err = place.OpenTree(j.Top, j.Release.Assembly); err != nil {
		return broken("hao's list of parts could not be read", err)
	}
	if j.row, err = write.ReadRow(filepath.Join(j.Top, "release/inputs/golden", j.record.GoldenBuild, userspace)); err != nil {
		return broken("hao's list of parts could not be read", err)
	}
	j.ipsw, j.ipswPin, err = j.input("ipsw_27_0")
	if err != nil {
		return err
	}
	j.toolBin, j.toolPin, err = j.input("ipsw_tool")
	if err != nil {
		return err
	}
	return nil
}

// input is where row NAME is, or will be, and what it must be.
func (j *job) input(name string) (string, artifact.Pin, error) {
	row, ok := j.tree.Find(name)
	if !ok || len(row.SHA256) != 64 {
		return "", artifact.Pin{}, broken("a part of the installer is not known", fmt.Errorf("hao has no checksum for %s", name))
	}
	pin := artifact.Pin{SHA256: row.SHA256}
	for _, m := range j.Release.MadeOnMac {
		if m.Row == name {
			pin.Size = m.Size
		}
	}
	for _, d := range j.Release.Downloads {
		if d.Row == name {
			pin.Size = d.Size
		}
	}
	return row.Path, pin, nil
}

func (j *job) runApple27Userspace(ctx context.Context, rep *work.Report, dir string, pin artifact.Pin) error {
	if row, ok := j.tree.RowStore().Find(userspace); ok {
		if _, err := os.Stat(filepath.Join(dir, "userspace.json")); err == nil && row.At(dir).Check(ctx, rep.Add) == nil {
			rep.Keep()
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(dir), ".apple27-userspace-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	ipswView, err := diskimg.OpenReadOnlyView("ipsw", filepath.Dir(j.ipsw))
	if err != nil {
		return err
	}
	defer ipswView.Close()
	toolView, err := diskimg.OpenReadOnlyView("tool", filepath.Dir(j.toolBin))
	if err != nil {
		return err
	}
	defer toolView.Close()
	if _, err := producer.Default().Run(ctx, producer.OpDonorApple27, producer.Request{
		Report:   rep,
		Views:    map[string]artifact.View{"ipsw": ipswView, "tool": toolView},
		StageDir: stageDir,
		Settings: producer.Apple27Settings{
			Action:   "userspace",
			IPSWFile: filepath.Base(j.ipsw),
			IPSWPin:  j.ipswPin,
			ToolFile: filepath.Base(j.toolBin),
			ToolPin:  j.toolPin,
			Commit:   j.record.HaoCommit,
			Pin:      pin,
		},
	}); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(stageDir, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

func (j *job) runApple27File(ctx context.Context, rep *work.Report, rowName, action, dmgPath, out string, pin artifact.Pin) error {
	if row, ok := j.tree.RowStore().Find(rowName); ok {
		if st, err := os.Lstat(out); err == nil && st.Mode().IsRegular() && row.At(out).Check(ctx, rep.Add) == nil {
			rep.Keep()
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(out), ".apple27-"+action+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	outFile := filepath.Base(out)
	settings := producer.Apple27Settings{
		Action:   action,
		IPSWFile: filepath.Base(j.ipsw),
		IPSWPin:  j.ipswPin,
		ToolFile: filepath.Base(j.toolBin),
		ToolPin:  j.toolPin,
		Commit:   j.record.HaoCommit,
		OutFile:  outFile,
		Pin:      pin,
	}
	if dmgPath != "" {
		err = dmg.Mounted(ctx, rep, j.dir, dmgPath, func(root *os.Root) error {
			_, rerr := producer.Default().Run(ctx, producer.OpDonorApple27, producer.Request{
				Report:   rep,
				Views:    map[string]artifact.View{"dmg": artifact.WrapRoot("dmg", root)},
				StageDir: stageDir,
				Settings: settings,
			})
			return rerr
		})
	} else {
		ipswView, ierr := diskimg.OpenReadOnlyView("ipsw", filepath.Dir(j.ipsw))
		if ierr != nil {
			return ierr
		}
		defer ipswView.Close()
		toolView, terr := diskimg.OpenReadOnlyView("tool", filepath.Dir(j.toolBin))
		if terr != nil {
			return terr
		}
		defer toolView.Close()
		_, err = producer.Default().Run(ctx, producer.OpDonorApple27, producer.Request{
			Report:   rep,
			Views:    map[string]artifact.View{"ipsw": ipswView, "tool": toolView},
			StageDir: stageDir,
			Settings: settings,
		})
	}
	if err != nil {
		return err
	}
	return os.Rename(filepath.Join(stageDir, outFile), out)
}

// part is the step that makes ROWS.
func (j *job) part(rows []string) func(context.Context, *work.Report) error {
	made := func(fn func(ctx context.Context, rep *work.Report, out string, pin artifact.Pin) error) func(context.Context, *work.Report) error {
		return func(ctx context.Context, rep *work.Report) error {
			out, pin, err := j.input(rows[0])
			if err != nil {
				return err
			}
			return fn(ctx, rep, out, pin)
		}
	}
	switch {
	case rows[0] == userspace:
		return made(j.userspace)
	case rows[0] == "golden_gate_basesystem":
		return made(func(ctx context.Context, rep *work.Report, out string, pin artifact.Pin) error {
			return j.runApple27File(ctx, rep, "golden_gate_basesystem", "basesystem", "", out, pin)
		})
	case rows[0] == "golden_gate_installer_art":
		return made(func(ctx context.Context, rep *work.Report, out string, pin artifact.Pin) error {
			base, _, err := j.input("golden_gate_basesystem")
			if err != nil {
				return err
			}
			return j.runApple27File(ctx, rep, "golden_gate_installer_art", "installer_art", base, out, pin)
		})
	case rows[0] == "darwin27_kernel":
		return made(func(ctx context.Context, rep *work.Report, out string, pin artifact.Pin) error {
			return j.runApple27File(ctx, rep, "darwin27_kernel", "kernel", filepath.Join(j.images.Dir, "filesystem.dmg"), out, pin)
		})
	case slices.ContainsFunc(rows, place.RuntimeRow):
		return func(ctx context.Context, rep *work.Report) error {
			return j.runtime(ctx, rep, rows)
		}
	}
	if op, ok := producer.Default().RowOp(rows[0]); ok {
		switch op {
		case producer.OpDonorOCLP:
			return j.oclp
		case producer.OpDonorTahoe:
			return j.tahoe
		case producer.OpDonorKCBuilder:
			return j.kcbuilder
		case producer.OpMetalMetallib:
			return func(ctx context.Context, rep *work.Report) error {
				store := j.tree.RowStore()
				var need []artifact.RowHandle
				var needNames []string
				for _, name := range rows {
					row, ok := store.Find(name)
					if !ok || len(row.SHA256()) != 64 {
						return fmt.Errorf("hao's files have no checksum for %s", name)
					}
					if _, err := os.Lstat(row.Path()); err == nil {
						if cerr := row.Check(ctx, rep.Add); cerr == nil {
							continue
						}
						return &work.Stop{What: "the repaired Metal libraries that are there are not the ones this release names", Why: "a checksum is different",
							Left: "they were not overwritten", Do: []string{"Move " + row.Path() + " away and start again: hao makes them again."}}
					}
					need = append(need, row)
					needNames = append(needNames, name)
				}
				if len(need) == 0 {
					rep.Keep()
					return nil
				}
				w, ok := store.Find("shader_repair")
				if !ok || len(w.SHA256()) != 64 {
					return errors.New("hao's files have no checksum for shader_repair")
				}
				images, _, err := j.input(userspace)
				if err != nil {
					return err
				}
				repoView, err := diskimg.OpenReadOnlyView("repo", j.Top)
				if err != nil {
					return err
				}
				defer repoView.Close()
				workerView, err := diskimg.OpenReadOnlyView("worker", filepath.Dir(w.Path()))
				if err != nil {
					return err
				}
				defer workerView.Close()
				stageDir, err := os.MkdirTemp(j.dir, "metallib-stage-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(stageDir)
				if err := dmg.Mounted(ctx, rep, j.dir, filepath.Join(images, "filesystem.dmg"), func(sys *os.Root) error {
					_, rerr := producer.Default().Run(ctx, producer.OpMetalMetallib, producer.Request{
						Report: rep,
						Views: map[string]artifact.View{
							"repo":   repoView,
							"system": artifact.WrapRoot("system", sys),
							"worker": workerView,
						},
						StageDir: stageDir,
						Settings: producer.MetalMetallibSettings{
							Rows:         needNames,
							WorkerFile:   filepath.Base(w.Path()),
							WorkerSHA256: w.SHA256(),
							Commit:       j.record.HaoCommit,
						},
					})
					return rerr
				}); err != nil {
					return err
				}
				for _, row := range need {
					rowStage := filepath.Join(stageDir, row.Name())
					if err := row.At(rowStage).Check(ctx, rep.Add); err != nil {
						return &work.Stop{What: "the repaired Metal libraries did not come out as this release expects", Why: "a checksum is different", Left: "they were removed",
							Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
					}
					if err := os.MkdirAll(filepath.Dir(row.Path()), 0o755); err != nil {
						return err
					}
					if err := unix.RenamexNp(rowStage, row.Path(), unix.RENAME_EXCL); err != nil {
						return err
					}
				}
				rep.Note("libraries repaired and checked")
				return nil
			}
		case producer.OpDonorLiveText:
			return func(ctx context.Context, rep *work.Report) error {
				store := j.tree.RowStore()
				row, ok := store.Find("live_text_framework")
				if !ok {
					return errors.New("hao's files have no row live_text_framework")
				}
				if row.Check(ctx, nil) == nil {
					rep.Keep()
					return nil
				}
				w, ok := store.Find("shader_repair")
				if !ok || len(w.SHA256()) != 64 {
					return errors.New("hao's files have no checksum for shader_repair")
				}
				images, _, err := j.input(userspace)
				if err != nil {
					return err
				}
				rowView, err := diskimg.OpenReadOnlyView("row", row.Path())
				if err != nil {
					return err
				}
				defer rowView.Close()
				workerView, err := diskimg.OpenReadOnlyView("worker", filepath.Dir(w.Path()))
				if err != nil {
					return err
				}
				defer workerView.Close()
				stageDir, err := os.MkdirTemp(j.dir, "livetext-stage-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(stageDir)
				if err := dmg.Mounted(ctx, rep, j.dir, filepath.Join(images, "filesystem.dmg"), func(sys *os.Root) error {
					_, rerr := producer.Default().Run(ctx, producer.OpDonorLiveText, producer.Request{
						Report: rep,
						Views: map[string]artifact.View{
							"row":    rowView,
							"system": artifact.WrapRoot("system", sys),
							"worker": workerView,
						},
						StageDir: stageDir,
						Settings: producer.LiveTextSettings{WorkerFile: filepath.Base(w.Path()), WorkerSHA256: w.SHA256()},
					})
					return rerr
				}); err != nil {
					return err
				}
				for _, rel := range []string{"runtime/MPSNDArray.metallib", "runtime/detector"} {
					if err := row.Complete(rel, filepath.Join(stageDir, filepath.FromSlash(rel))); err != nil {
						return err
					}
				}
				rep.Note("repaired, rewritten and checked")
				return nil
			}
		case producer.OpMetalQuad:
			return func(ctx context.Context, rep *work.Report) error {
				store := j.tree.RowStore()
				row, ok := store.Find("metal_quad_runtime_golden_gate")
				if !ok {
					return errors.New("hao's files have no row metal_quad_runtime_golden_gate")
				}
				if row.Check(ctx, nil) == nil {
					rep.Keep()
					return nil
				}
				w, ok := store.Find("quad_runtime")
				if !ok || len(w.SHA256()) != 64 {
					return errors.New("hao's files have no checksum for quad_runtime")
				}
				hardware, _, err := j.input("oclp_hardware")
				if err != nil {
					return err
				}
				oclpView, err := diskimg.OpenReadOnlyView("oclp", hardware)
				if err != nil {
					return err
				}
				defer oclpView.Close()
				workerView, err := diskimg.OpenReadOnlyView("worker", filepath.Dir(w.Path()))
				if err != nil {
					return err
				}
				defer workerView.Close()
				stageDir, err := os.MkdirTemp(j.dir, "quad-stage-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(stageDir)
				if _, err := producer.Default().Run(ctx, producer.OpMetalQuad, producer.Request{
					Report:   rep,
					Views:    map[string]artifact.View{"oclp": oclpView, "worker": workerView},
					StageDir: stageDir,
					Settings: producer.MetalQuadSettings{WorkerFile: filepath.Base(w.Path()), WorkerSHA256: w.SHA256()},
				}); err != nil {
					return err
				}
				if err := row.At(stageDir).Check(ctx, nil); err != nil {
					return &work.Stop{What: "the HD 4000's GPU runtime did not come out as this release expects", Why: "a checksum is different", Left: "nothing was put in place",
						Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
				}
				if err := errors.Join(os.RemoveAll(row.Path()), os.MkdirAll(filepath.Dir(row.Path()), 0o755)); err != nil {
					return err
				}
				if err := os.Rename(stageDir, row.Path()); err != nil {
					return err
				}
				rep.Note("assembled, repaired, signed and checked")
				return nil
			}
		case producer.OpDonorCompilerService:
			return func(ctx context.Context, rep *work.Report) error {
				store := j.tree.RowStore()
				row, ok := store.Find("metal_compiler_compat")
				if !ok {
					return errors.New("hao's files have no row metal_compiler_compat")
				}
				if row.Check(ctx, nil) == nil {
					rep.Keep()
					return nil
				}
				hardware, _, err := j.input("oclp_hardware")
				if err != nil {
					return err
				}
				rowView, err := diskimg.OpenReadOnlyView("row", row.Path())
				if err != nil {
					return err
				}
				defer rowView.Close()
				oclpView, err := diskimg.OpenReadOnlyView("oclp", hardware)
				if err != nil {
					return err
				}
				defer oclpView.Close()
				stageDir, err := os.MkdirTemp(j.dir, "compilerservice-stage-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(stageDir)
				res, err := producer.Default().Run(ctx, producer.OpDonorCompilerService, producer.Request{
					Report:   rep,
					Views:    map[string]artifact.View{"row": rowView, "oclp": oclpView},
					StageDir: stageDir,
				})
				if err != nil {
					return err
				}
				rs, ok := res.Output.(producer.RowStageResult)
				if !ok || rs.RelPath == "" {
					return errors.New("donor.compilerservice returned no staged path")
				}
				if err := row.Complete(filepath.FromSlash(rs.RelPath), filepath.Join(stageDir, filepath.FromSlash(rs.RelPath))); err != nil {
					return err
				}
				rep.Note("made, signed and checked")
				return nil
			}
		case producer.OpDonorMetal27:
			return func(ctx context.Context, rep *work.Report) error {
				store := j.tree.RowStore()
				row, ok := store.Find("metal27_runtime")
				if !ok {
					return errors.New("hao's files have no row metal27_runtime")
				}
				if row.Check(ctx, nil) == nil {
					rep.Keep()
					return nil
				}
				images, _, err := j.input(userspace)
				if err != nil {
					return err
				}
				repoView, err := diskimg.OpenReadOnlyView("repo", j.Top)
				if err != nil {
					return err
				}
				defer repoView.Close()
				stageDir, err := os.MkdirTemp(j.dir, "metal27-stage-")
				if err != nil {
					return err
				}
				defer os.RemoveAll(stageDir)
				var staged []string
				if err := dmg.Mounted(ctx, rep, j.dir, filepath.Join(images, "rosetta.dmg"), func(root *os.Root) error {
					res, rerr := producer.Default().Run(ctx, producer.OpDonorMetal27, producer.Request{
						Report: rep,
						Views: map[string]artifact.View{
							"repo":    repoView,
							"rosetta": artifact.WrapRoot("rosetta", root),
						},
						StageDir: stageDir,
					})
					if rerr != nil {
						return rerr
					}
					for _, a := range res.Artifacts {
						staged = append(staged, a.Path)
					}
					return nil
				}); err != nil {
					return err
				}
				for _, rel := range staged {
					if err := row.Complete(filepath.FromSlash(rel), filepath.Join(stageDir, filepath.FromSlash(rel))); err != nil {
						return err
					}
				}
				rep.Note("cut, signed and checked")
				return nil
			}
		case producer.OpEFIQEMUReference:
			return made(func(ctx context.Context, rep *work.Report, out string, _ artifact.Pin) error {
				oc, _, err := j.input("opencore_release")
				if err != nil {
					return err
				}
				oclpSrc, _, err := j.input("oclp_source")
				if err != nil {
					return err
				}
				hfs, _, err := j.input("ocbinarydata_hfsplus")
				if err != nil {
					return err
				}
				vsmc, _, err := j.input("virtualsmc_release")
				if err != nil {
					return err
				}
				cfgPath := filepath.Join(j.Top, "release", "unpack", "qemu-reference.plist")
				views := map[string]artifact.View{}
				var closers []func() error
				defer func() {
					for _, fn := range closers {
						_ = fn()
					}
				}()
				for k, p := range map[string]string{
					"opencore":    oc,
					"oclp_source": oclpSrc,
					"hfsplus":     hfs,
					"virtualsmc":  vsmc,
					"config":      cfgPath,
				} {
					v, verr := diskimg.OpenReadOnlyView(k, filepath.Dir(p))
					if verr != nil {
						return verr
					}
					views[k] = v
					closers = append(closers, v.Close)
				}
				_, err = producer.Default().Run(ctx, producer.OpEFIQEMUReference, producer.Request{
					Report:   rep,
					Views:    views,
					StageDir: out,
					Settings: producer.EFIQEMUSettings{
						OpenCoreFile:   filepath.Base(oc),
						OCLPSourceFile: filepath.Base(oclpSrc),
						HFSPlusFile:    filepath.Base(hfs),
						VirtualSMCFile: filepath.Base(vsmc),
						ConfigFile:     filepath.Base(cfgPath),
					},
				})
				return err
			})
		}
	}
	return func(ctx context.Context, rep *work.Report) error { return j.makeOnMac(ctx, rep, rows) }
}

// The public runtime archive is placed and checked by place.All. A complete
// row needs no external producer. Earlier archives still carry their own
// producer for the files that must be made locally.
func (j *job) runtime(ctx context.Context, rep *work.Report, rows []string) error {
	var pending []string
	for _, name := range rows {
		if place.RuntimeRow(name) {
			row, ok := j.tree.Find(name)
			if !ok || len(row.SHA256) != 64 {
				return failed(ctx, "the runtime payload could not be checked", fmt.Errorf("no checksum for %s", name))
			}
			rep.Item(name)
			if err := row.Check(ctx, rep.Add); err == nil {
				rep.Log(work.Info, name+": the complete runtime matches its checksum")
				continue
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
		}
		pending = append(pending, name)
	}
	var others []string
	for _, name := range pending {
		if !place.RuntimeRow(name) {
			others = append(others, name)
		} else if err := j.makeRuntime(ctx, rep, name); err != nil {
			return err
		}
	}
	if len(others) == 0 {
		return nil
	}
	return j.makeOnMac(ctx, rep, others)
}

// makeRuntime makes the launchers and dyld of the runtime row NAME in the placed archive from macOS 27's images.
func (j *job) makeRuntime(ctx context.Context, rep *work.Report, name string) error {
	payload, _, err := j.input(name)
	if err != nil {
		return err
	}
	images, _, err := j.input(userspace)
	if err != nil {
		return err
	}
	return failed(ctx, "the runtime's launchers could not be made", makeRuntime(ctx, rep, j.dir, images, payload))
}

// makeRuntime completes the runtime PAYLOAD (work/runtime, in place of the archive's tools/hao-runtime-on-mac) from the
// System image and the OS, App and Rosetta cryptexes in IMAGES, each attached in a new folder in DIR. They are attached
// without owners: a set-ID program is readable by root alone, and this runs as an ordinary user.
func makeRuntime(ctx context.Context, rep *work.Report, dir, images, payload string) error {
	mount := func(image string, fn func(*os.Root) error) error {
		return dmg.Mounted(ctx, rep, dir, filepath.Join(images, image), fn, "-owners", "off")
	}
	return mount("filesystem.dmg", func(sys *os.Root) error {
		return mount("os.dmg", func(osCryptex *os.Root) error {
			return mount("app.dmg", func(app *os.Root) error {
				return mount("rosetta.dmg", func(rosetta *os.Root) error {
					archView, err := diskimg.OpenReadOnlyView("archive", filepath.Dir(payload))
					if err != nil {
						return err
					}
					defer archView.Close()
					x86View, err := diskimg.OpenReadOnlyView("x86", filepath.Join(rosetta.Name(), "System/Library/dyld"))
					if err != nil {
						return err
					}
					defer x86View.Close()
					stageDir, err := os.MkdirTemp(dir, "runtime-archive-stage-")
					if err != nil {
						return err
					}
					defer os.RemoveAll(stageDir)
					res, err := producer.Default().Run(ctx, producer.OpRuntimeArchive, producer.Request{
						Report: rep,
						Views: map[string]artifact.View{
							"archive":     archView,
							"system":      artifact.WrapRoot("system", sys),
							"x86":         x86View,
							"cryptex_os":  artifact.WrapRoot("cryptex_os", osCryptex),
							"cryptex_app": artifact.WrapRoot("cryptex_app", app),
						},
						StageDir: stageDir,
					})
					for _, line := range res.Lines {
						rep.Log(work.Info, line)
					}
					if err != nil {
						return err
					}
					return diskimg.ApplyDelta(ctx, stageDir, payload, res.Delta, nil, "hao-runtime-archive")
				})
			})
		})
	})
}

// userspace writes macOS 27's images to their place on the drive, where everything that reads them finds them.
func (j *job) userspace(ctx context.Context, rep *work.Report, row string, pin artifact.Pin) error {
	tree, err := recipe.Open(j.Top)
	if err != nil {
		return failed(ctx, "the installer's parts could not be listed", err)
	}
	inputs := filepath.Join(j.Top, "release/inputs")
	plan, err := tree.Plan(ctx, j.recipes, j.mac, j.record.GoldenBuild+"/"+j.record.DonorBuild, recipe.PlanOptions{Skip: j.skip,
		Locks: []string{filepath.Join(inputs, "golden", j.record.GoldenBuild), filepath.Join(inputs, j.record.DonorBuild), filepath.Join(inputs, "common")}})
	if err != nil {
		return failed(ctx, "the installer's parts could not be listed", err)
	}
	if j.images, err = j.drive.Images(ctx, []byte(plan.Text()), userspace); err != nil {
		return err
	}
	if err := j.runApple27Userspace(ctx, rep, j.images.Dir, pin); err != nil {
		return err
	}
	if err := j.images.Flush(ctx); err != nil {
		return err
	}
	if err := j.images.LinkFrom(row); err != nil {
		return failed(ctx, "the macOS 27 images could not be used", err)
	}
	return nil
}

func (j *job) tahoe(ctx context.Context, rep *work.Report) error {
	p, ok := producer.Default().Get(producer.OpDonorTahoe)
	if !ok {
		return errors.New("donor.tahoe producer is not registered")
	}
	store := j.tree.RowStore()
	rowNames := p.Spec().Rows
	rows := make([]artifact.RowHandle, 0, len(rowNames))
	right := map[string]bool{}
	allRight := true
	for _, name := range rowNames {
		row, ok := store.Find(name)
		if !ok || row.SHA256() == "-" {
			return fmt.Errorf("hao's files have no checksum for %s", name)
		}
		rows = append(rows, row)
		if _, err := os.Stat(row.Path()); err == nil {
			if row.Check(ctx, rep.Add) == nil {
				right[name] = true
				continue
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
		}
		allRight = false
	}
	if allRight {
		rep.Keep()
		return nil
	}
	pkg, pkgPin, err := j.input("installer")
	if err != nil {
		return err
	}
	kdkPath, _, err := j.input("kdk")
	if err != nil {
		return err
	}
	tool, toolPin, err := j.input("ipsw_tool")
	if err != nil {
		return err
	}
	repoView, err := diskimg.OpenReadOnlyView("repo", j.Top)
	if err != nil {
		return err
	}
	defer repoView.Close()
	pkgView, err := diskimg.OpenReadOnlyView("package", filepath.Dir(pkg))
	if err != nil {
		return err
	}
	defer pkgView.Close()
	imgView, err := diskimg.OpenReadOnlyView("images", j.images.Dir)
	if err != nil {
		return err
	}
	defer imgView.Close()
	kdkView, err := diskimg.OpenReadOnlyView("kdk", filepath.Dir(kdkPath))
	if err != nil {
		return err
	}
	defer kdkView.Close()
	toolView, err := diskimg.OpenReadOnlyView("tool", filepath.Dir(tool))
	if err != nil {
		return err
	}
	defer toolView.Close()
	stageDir, err := os.MkdirTemp(j.dir, "tahoe-stage-")
	if err != nil {
		return err
	}
	defer func() { _ = removeAll(stageDir) }()
	if _, err := producer.Default().Run(ctx, producer.OpDonorTahoe, producer.Request{
		Report: rep,
		Views: map[string]artifact.View{
			"repo":    repoView,
			"package": pkgView,
			"images":  imgView,
			"kdk":     kdkView,
			"tool":    toolView,
		},
		StageDir: stageDir,
		Settings: producer.DonorTahoeSettings{
			PackageFile: filepath.Base(pkg),
			PackagePin:  pkgPin,
			KDKFile:     filepath.Base(kdkPath),
			ToolFile:    filepath.Base(tool),
			ToolPin:     toolPin,
			Commit:      j.record.HaoCommit,
		},
	}); err != nil {
		return err
	}
	for _, r := range rows {
		stagedPath := filepath.Join(stageDir, r.Name())
		if r.Name() == "tahoe_os_cache_x86_64h" {
			stagedPath = filepath.Join(stagedPath, filepath.Base(r.Path()))
		}
		if err := r.At(stagedPath).Check(ctx, rep.Add); err != nil {
			if ctx.Err() != nil {
				return err
			}
			return &work.Stop{What: "macOS Tahoe's Intel files did not come out as this release expects", Why: "a checksum is different",
				Left: "they were removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
		}
	}
	oldDir := filepath.Join(stageDir, ".old")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		return err
	}
	for i, r := range rows {
		if right[r.Name()] {
			continue
		}
		to := r.Path()
		if r.Name() == "tahoe_os_cache_x86_64h" {
			to = filepath.Dir(to)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		err := os.Rename(to, filepath.Join(oldDir, fmt.Sprint(i)))
		if err == nil || errors.Is(err, os.ErrNotExist) {
			err = os.Rename(filepath.Join(stageDir, r.Name()), to)
		}
		if err != nil {
			return err
		}
	}
	rep.Note(fmt.Sprintf("%d parts, checked", len(rows)))
	return nil
}

// kcbuilder comes after the Tahoe step, which makes the cache it reads.
func (j *job) kcbuilder(ctx context.Context, rep *work.Report) error {
	store := j.tree.RowStore()
	row, ok := store.Find("tahoe_kc_builder")
	if !ok || len(row.SHA256()) != 64 {
		return errors.New("hao's files have no checksum for tahoe_kc_builder")
	}
	placeDir := filepath.Dir(row.Path())
	if _, err := os.Lstat(placeDir); err == nil {
		if cerr := row.Check(ctx, rep.Add); cerr == nil {
			rep.Keep()
			return nil
		}
		return &work.Stop{What: "macOS Tahoe's kernel collection builder cannot be put in place", Why: "what is at its place is not what this release expects", Left: "nothing was changed", Do: []string{"Move " + placeDir + " away and start again."}}
	}
	cache, cachePin, err := j.input("tahoe_os_cache_x86_64h")
	if err != nil {
		return err
	}
	repoView, err := diskimg.OpenReadOnlyView("repo", j.Top)
	if err != nil {
		return err
	}
	defer repoView.Close()
	cacheView, err := diskimg.OpenReadOnlyView("cache", filepath.Dir(cache))
	if err != nil {
		return err
	}
	defer cacheView.Close()
	stageDir, err := os.MkdirTemp(j.dir, "kcbuilder-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	if _, err := producer.Default().Run(ctx, producer.OpDonorKCBuilder, producer.Request{
		Report:   rep,
		Views:    map[string]artifact.View{"repo": repoView, "cache": cacheView},
		StageDir: stageDir,
		Settings: producer.KCBuilderSettings{
			CacheFile: filepath.Base(cache),
			CachePin:  cachePin,
			RowSHA256: row.SHA256(),
			Commit:    j.record.HaoCommit,
		},
	}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(placeDir), 0o755); err != nil {
		return err
	}
	if err := os.Rename(stageDir, placeDir); err != nil {
		return err
	}
	rep.Note("cut, signed and checked")
	return nil
}

func (j *job) oclp(ctx context.Context, rep *work.Report) error {
	store := j.tree.RowStore()
	row, ok := store.Find("oclp_hardware")
	if !ok || len(row.SHA256()) != 64 {
		return errors.New("hao's files have no checksum for oclp_hardware")
	}
	if _, err := os.Lstat(row.Path()); err == nil {
		if cerr := row.Check(ctx, rep.Add); cerr == nil {
			rep.Keep()
			return nil
		}
		return &work.Stop{What: "the files for this Mac's older hardware are in the way", Why: "what is at their place is not what this release expects",
			Left: "nothing was changed", Do: []string{"Move " + row.Path() + " away and start again."}}
	}
	image, imagePin, err := j.input("psp_2.0.5")
	if err != nil {
		return err
	}
	source, sourcePin, err := j.input("oclp_source")
	if err != nil {
		return err
	}
	imgSum, err := work.HashFile(ctx, nil, image, rep.Add)
	if err != nil {
		return err
	}
	if imgSum != imagePin.SHA256 {
		return fmt.Errorf("%s: sha256 %s, want %s", image, imgSum, imagePin.SHA256)
	}
	repoView, err := diskimg.OpenReadOnlyView("repo", j.Top)
	if err != nil {
		return err
	}
	defer repoView.Close()
	srcView, err := diskimg.OpenReadOnlyView("source", filepath.Dir(source))
	if err != nil {
		return err
	}
	defer srcView.Close()
	stageDir, err := os.MkdirTemp(j.dir, "oclp-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageDir)
	if err := dmg.Mounted(ctx, rep, j.dir, image, func(pspRoot *os.Root) error {
		_, rerr := producer.Default().Run(ctx, producer.OpDonorOCLP, producer.Request{
			Report: rep,
			Views: map[string]artifact.View{
				"repo":   repoView,
				"psp":    artifact.WrapRoot("psp", pspRoot),
				"source": srcView,
			},
			StageDir: stageDir,
			Settings: producer.DonorOCLPSettings{
				SourceFile: filepath.Base(source),
				SourcePin:  sourcePin,
				ImagePath:  image,
				ImageSHA:   imgSum,
				Commit:     j.record.HaoCommit,
			},
		})
		return rerr
	}, "-owners", "on", "-passphrase", "password"); err != nil {
		return err
	}
	if err := row.At(stageDir).Check(ctx, rep.Add); err != nil {
		return &work.Stop{What: "the files for this Mac's older hardware did not come out as this release expects", Why: "a checksum is different",
			Left: "they were removed", Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}, Err: err}
	}
	if err := os.MkdirAll(filepath.Dir(row.Path()), 0o755); err != nil {
		return err
	}
	return os.Rename(stageDir, row.Path())
}

// makeOnMac makes ROWS with the Python that still does.
func (j *job) makeOnMac(ctx context.Context, rep *work.Report, rows []string) error {
	release := filepath.Join(j.dir, "release.json")
	if err := os.WriteFile(release, j.view, 0o600); err != nil {
		return failed(ctx, "a part could not be made", err)
	}
	dir := filepath.Join(j.dir, "make-"+rows[0])
	argv := []string{"release/make-on-mac", release, "--cache", j.Fetch.Cache, "--work", dir}
	for _, r := range rows {
		argv = append(argv, "--only", r)
	}
	err := j.tool(ctx, rep, "a part could not be made: "+strings.ReplaceAll(rows[0], "_", " "), argv...)
	return errors.Join(err, removeAll(dir))
}

// tool runs one of hao's Python tools, its path in the hao folder first. WHAT is what failed, when it does not say so itself.
func (j *job) tool(ctx context.Context, rep *work.Report, what string, argv ...string) error {
	env := []string{"PATH=" + filepath.Dir(j.Python) + ":" + os.Getenv("PATH"), // the shell scripts' python3 is this one
		"HAO_DISK_FLOOR_GB=" + cmp.Or(os.Getenv("HAO_DISK_FLOOR_GB"), "1")} // the space was checked; the floor is for a developer's Mac
	if j.images != nil {
		env = append(env, "KIT_IN_PLACE="+j.images.Dir)
	}
	if j.kdk != "" {
		env = append(env, "KDK_EXPANDED="+j.kdk)
	}
	argv = append([]string{j.Python, "-I", "-B", filepath.Join(j.Top, argv[0])}, argv[1:]...)
	return failed(ctx, what, program.Run(ctx, rep, program.Command{Argv: argv, Dir: j.Top, Env: env}))
}

// kit puts the installation files together. The images are links to the drive in it.
func (j *job) kit(ctx context.Context, rep *work.Report) error {
	rep.Phases(4) // Finish has one, Expand two
	if err := place.Finish(ctx, rep, j.tree, j.rows); err != nil {
		return err
	}
	if c, ready := j.goKit(); ready {
		if _, err := j.signedEdits(ctx); err != nil {
			return failed(ctx, "The signed recipe files could not be read", err)
		}
		if err := os.MkdirAll(filepath.Dir(c.Out), 0700); err != nil {
			return failed(ctx, "The staging folder could not be made", err)
		}
		if err := kit.Make(ctx, rep, c); err != nil {
			return failed(ctx, "The installation files could not be put together", err)
		}
		kdks, err := os.ReadDir(filepath.Join(j.share(), "kdk"))
		if err != nil {
			return err
		}
		if len(kdks) != 1 {
			return errors.New("the staged kit does not have exactly one Kernel Debug Kit")
		}
		j.kdk = filepath.Join(j.share(), "kdk", kdks[0].Name())
		return nil
	}
	image, pin, err := j.input("kdk")
	if err != nil {
		return err
	}
	out := filepath.Join(j.dir, "kdk")
	partDir, err := os.MkdirTemp(j.dir, ".kdk-")
	if err != nil {
		return failed(ctx, "the Kernel Debug Kit could not be used", err)
	}
	defer os.RemoveAll(partDir)
	treeDir := filepath.Join(partDir, "kdk")
	if err := dmg.MountedChecked(ctx, rep, j.dir, image, pin.SHA256, func(root *os.Root) error {
		_, rerr := producer.Default().Run(ctx, producer.OpDonorKDKExpand, producer.Request{
			Report:   rep,
			Views:    map[string]artifact.View{"dmg": artifact.WrapRoot("dmg", root)},
			StageDir: treeDir,
		})
		return rerr
	}); err != nil {
		return failed(ctx, "the Kernel Debug Kit could not be used", err)
	}
	if err := os.Rename(treeDir, out); err != nil {
		return failed(ctx, "the Kernel Debug Kit could not be used", err)
	}
	j.kdk = out
	rep.Phase("collecting", 0)
	return j.tool(ctx, rep, "the installation files could not be put together", "release/golden-run", j.assembly, "--stage-kit", "--link-on-target",
		"--no-cryptex-cache", "--work", filepath.Join(j.dir, "stage"), "--record", filepath.Join(j.dir, "record"))
}

func (j *job) signedEdits(ctx context.Context) (*recipe.SpecEdits, error) {
	if j.set == nil || j.set.SourceKit == nil {
		return nil, errors.New("missing source kit pin")
	}
	s := j.set.SourceKit
	return recipe.OpenSpecEdits(ctx, fetch.Path(j.Fetch.Cache, s.SHA256), s.Size, s.SHA256, j.record.HaoCommit)
}

// Older releases use their original stager. A release with the OpenCore
// record uses native staging and the edits in its authenticated bootstrap kit.
func (j *job) goKit() (kit.Config, bool) {
	c := kit.Config{Top: j.Top, Assembly: j.assembly, Out: j.share(), Rows: j.tree}
	if filepath.IsAbs(j.record.Assembly) {
		return c, false
	}
	for _, asset := range j.Release.Assets {
		if asset.Row == "efi_record" {
			c.Digests = map[string]string{}
			for name, digest := range j.Release.Recipes {
				c.Digests[name] = string(digest)
			}
			if j.images != nil {
				c.InPlace = j.images.Dir
			}
			return c, true
		}
	}
	return c, false
}

func (j *job) share() string { return filepath.Join(j.dir, "stage", "share") }

// extras is what the Recovery gets besides Apple's files (tools/hao/src/recovery.py).
type extras struct {
	Overlays []string
	Kexts    string
	Order    []string
}

func (j *job) extras() (x extras, err error) {
	b, err := os.ReadFile(filepath.Join(j.dir, "recovery", "recovery.json"))
	if err == nil {
		err = json.Unmarshal(b, &x)
	}
	return x, err
}

func (j *job) prepared() string { return filepath.Join(j.dir, "BaseSystem.dmg") }

func (j *job) recovery(ctx context.Context, rep *work.Report) error {
	const what = "the installer's Recovery could not be prepared"
	base, x, err := j.recoveryFiles(ctx, rep)
	if err != nil {
		return failed(ctx, what, err)
	}
	return j.root.Recovery(ctx, jobs.RecoveryRequest{BaseSystem: base, Overlays: x.Overlays, Out: j.prepared()}, rep)
}

func (j *job) boot(ctx context.Context, rep *work.Report) error {
	startup, _, err := j.input("installer_boot")
	if err != nil {
		return err
	}
	x, err := j.extras()
	if err != nil {
		return failed(ctx, "the startup files could not be written to the USB drive", err)
	}
	b := write.Boot{OpenCore: filepath.Join(j.share(), "assembly-source", "esp"), Recovery: j.prepared(), Startup: startup}
	if x.Kexts != "" {
		b.Kexts = &write.Kexts{Overlay: x.Kexts, Order: x.Order}
	}
	return j.drive.WriteBoot(ctx, rep, b)
}

func (j *job) write(ctx context.Context, rep *work.Report) error {
	startup, _, err := j.input("installer_boot")
	if err != nil {
		return err
	}
	base, _, err := j.input("tahoe_basesystem")
	if err != nil {
		return err
	}
	appBin := j.appBinary()
	r := j.record
	r.Created, r.BaseSystem = time.Now().Format("2006-01-02T15:04:05"), filepath.Base(base)
	return j.drive.WriteKit(ctx, rep, write.Kit{Staged: j.share(), Rows: []write.Row{j.row}, Hao: j.Top, App: appBin, Release: j.Signed.Path, Startup: startup, Record: r})
}

func (j *job) appBinary() string {
	if j.tree != nil {
		if row, ok := j.tree.Find("hao_app"); ok {
			if st, err := os.Stat(row.Path); err == nil && st.Mode().IsRegular() {
				return row.Path
			}
		}
	}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() && !strings.HasSuffix(exe, ".test") {
			return exe
		}
	}
	return ""
}

func (j *job) verify(ctx context.Context, rep *work.Report) error {
	if err := j.drive.Verify(ctx, rep); err != nil {
		return err
	}
	if err := j.drive.Close(); err != nil {
		return failed(ctx, "the USB drive could not be closed", err)
	}
	err := j.root.Eject(ctx, j.target)
	if err != nil && j.target.Image == "" && ctx.Err() == nil { // the installer is whole and checked: the person can do this
		rep.Log(work.Warn, err.Error())
		rep.Note("checked; eject it in the Finder before you unplug it")
		return nil
	}
	return err
}

// failed is ERR as a person sees it, after the drive was erased: the job's own end, a Stop as it is, or WHAT.
func failed(ctx context.Context, what string, err error) error {
	var s *work.Stop
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.As(err, &s):
		if s.Left == "" || strings.Contains(s.Left, "was not touched") { // hao's tools do not know that it was erased before them
			s.Left = erased
		}
		if len(s.Do) == 0 {
			s.Do = []string{tryMake}
		}
		return err
	}
	why := err.Error()
	var f *program.Failed
	if errors.As(err, &f) && f.Line != "" {
		why = f.Line
	}
	return &work.Stop{What: what, Why: why, Left: erased, Do: []string{tryMake}, Err: err}
}

// detach lets go of the disk images that are mounted in DIR: a tool that was killed could not do it.
func detach(ctx context.Context, dir string) error {
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return err
	}
	all := make([]unix.Statfs_t, n+8)
	if n, err = unix.Getfsstat(all, unix.MNT_NOWAIT); err != nil {
		return err
	}
	var errs []error
	for _, v := range all[:n] {
		if at := unix.ByteSliceToString(v.Mntonname[:]); strings.HasPrefix(at, dir+"/") {
			if out, err := exec.CommandContext(ctx, "/usr/bin/hdiutil", "detach", "-force", at).CombinedOutput(); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w: %s", at, err, out))
			}
		}
	}
	return errors.Join(errs...)
}

// removeAll removes DIR, also folders its tools made read-only.
func removeAll(dir string) error {
	return place.RemovePrivate(dir)
}
