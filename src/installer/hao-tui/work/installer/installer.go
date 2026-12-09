// Package installer makes a USB installer: it finds out what one for a chosen Mac takes, and joins the parts of work into the
// one job that makes it. What is not Go yet runs as a hidden program (work/program), one part of the job each.
package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/detect"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/fetch"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/root"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/trust"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/write"
)

// Hao is the hao this program belongs to: an unpacked release.
type Hao struct {
	Top    string         // the folder with tools/, pipeline/ and store/
	Signed *trust.Release // its release, checked; the installer carries it
	Python string         // the Python that runs hao's tools
	Fetch  fetch.Options  // where downloads are kept and where they come from
	Logs   string         // the folder hao's commands keep their logs in; empty: none is kept
	Host   engine.Host
}

// Order is an installer for one Mac, ready to be made.
type Order struct {
	Hao
	Release *engine.Release // the release as this Mac's image sees it: only the files that image uses
	Data    engine.Data

	view     []byte // Release's bytes, for the parts that read them
	set      *fetch.Set
	assembly string // the files that say how the image is put together
	mac      string // its Mac's, from pipeline/targets
	recipes  string
	skip     []string
	record   write.Record
	chosen   *detect.Chosen

	admin func(*work.Run, string, root.Files) (work.Privileged, error) // root.Start; a test has no administrator
}

const untouched = "nothing was downloaded or erased"

// Order finds out what an installer for C takes. It downloads and changes nothing; a Mac hao cannot make one for is a Stop.
func (h Hao) Order(ctx context.Context, c engine.Choice) (*Order, error) {
	if err := h.own(); err != nil {
		return nil, err
	}
	tree, err := detect.Open(h.Top)
	if err != nil {
		return nil, broken("what this Mac needs could not be found out", err)
	}
	got, err := tree.Choose(ctx, h.Host, h.Signed.Path, c.Kind, c.Model)
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if err != nil {
		return nil, err // a Stop: the Mac hao cannot make an installer for, and why
	}
	o := &Order{Hao: h, Data: engine.LoadData(h.Top), admin: root.Start}
	if err := o.read(got); err != nil {
		return nil, broken("what this Mac needs could not be read", err)
	}
	if o.set, err = fetch.Read(o.view, ""); err != nil {
		return nil, err
	}
	o.Fetch.CheckGiven(ctx, o.set)
	return o, context.Cause(ctx)
}

// own refuses a store that is not this hao's: a developer's checkout may share one, and the job puts links and files in it.
func (h Hao) own() error {
	store := filepath.Join(h.Top, "store")
	to, err := os.Readlink(store)
	if err == nil && to != "../store" { // pipeline/bootstrap.sh keeps a release's store beside its folder
		return &work.Stop{What: "this hao shares its files with others", Why: store + " leads to " + to, Left: untouched,
			Do: []string{"Make the installer with a release's hao: pipeline/release-test makes a local one."}}
	}
	return nil
}

func (o *Order) read(a *detect.Chosen) error {
	o.Release = &engine.Release{}
	if err := json.Unmarshal(a.Release, o.Release); err != nil {
		return err
	}
	r := a.Record
	for _, need := range []string{a.Assembly, a.Target, a.Set, r.Model, r.GoldenBuild, r.DonorBuild} {
		if need == "" {
			return errors.New("the answer is not complete")
		}
	}
	o.Release.SigFile, o.view = o.Signed.Unsigned == "", a.Release
	o.assembly, o.mac, o.recipes, o.skip = a.Assembly, a.Target, a.Set, a.Skip
	o.record = write.Record{Model: r.Model, Target: r.Target, Assembly: r.Assembly, GoldenBuild: r.GoldenBuild, DonorBuild: r.DonorBuild,
		HaoCommit: r.HaoCommit, Profile: r.Profile, Unproven: r.Unproven}
	o.chosen = a
	return nil
}

// Chosen is what was found out about the Mac: its profile, its composed target and what it goes without.
func (o *Order) Chosen() *detect.Chosen { return o.chosen }

// Model is the Mac the installer is for, by its Model Identifier.
func (o *Order) Model() string { return o.record.Model }

// Unproven is why hao has not proven the installer on that Mac; empty when it has.
func (o *Order) Unproven() []string { return o.record.Unproven }

// Plan is the job's plan.
func (o *Order) Plan() work.Plan {
	r := *o.Release
	// Every standalone release asset is fetched as an individual get step.
	// A bundled member has no separate download step.
	if o.set != nil {
		rows := map[string]string{}
		for _, asset := range r.Assets {
			rows[asset.File] = asset.Row
		}
		if o.set.SourceKit != nil {
			rows[o.set.SourceKit.Name] = "hao_builder_kit"
		}
		seen := map[string]bool{}
		for _, download := range r.Downloads {
			seen[download.Name] = true
		}
		r.Downloads = slices.Clone(r.Downloads)
		for _, f := range o.set.Files {
			if seen[f.Name] {
				continue
			}
			r.Downloads = append(r.Downloads, engine.Download{Row: rows[f.Name], Name: f.Name, URL: f.URLs[0], Size: f.Size, SHA256: f.SHA256})
		}
	}
	return work.InstallerPlan(&r, o.Data, o.Fetch.Given == "")
}

// Missing is what has to be downloaded yet.
func (o *Order) Missing() (files int, bytes int64) {
	for _, f := range o.set.Files {
		if !o.here(f) {
			files, bytes = files+1, bytes+f.Size
		}
	}
	if a := o.set.Archive; a != nil && o.Fetch.Given == "" && !o.here(*a) {
		for _, f := range o.set.Members {
			if !o.here(f) {
				return files + 1, bytes + a.Size
			}
		}
	}
	return files, bytes
}

// here reports F in the cache at its size. The job reads it and checks the rest.
func (o *Order) here(f fetch.File) bool {
	st, err := os.Lstat(fetch.Path(o.Fetch.Cache, f.SHA256))
	return err == nil && st.Mode().IsRegular() && st.Size() == f.Size
}

// Sources are the folders the job reads from and works in: a drive that holds one of them is not erased.
func (h Hao) Sources() []string {
	var out []string
	for _, p := range []string{h.Top, filepath.Join(h.Top, "store"), h.Fetch.Cache} {
		for ; ; p = filepath.Dir(p) { // not made yet: what will hold it
			if real, err := filepath.EvalSymlinks(p); err == nil {
				out = append(out, real)
				break
			}
			if p == filepath.Dir(p) {
				break
			}
		}
	}
	return out
}

// Space is the room the job needs where hao's files are, the room there is, and what is wrong with any volume it writes to.
func (o *Order) Space() (need, free int64, problems []engine.Check) {
	store := filepath.Join(o.Top, "store")
	if need = engine.Peak(o.Release, o.Fetch.Cache, o.Top); need == 0 {
		return 0, engine.FreeBytes(store), []engine.Check{{Name: "disk", State: engine.Fail, Detail: "how much space hao needs is not known", Fix: "run the install command again: it puts hao's files back in place"}}
	}
	short := func(where string, need, free int64) {
		if free < need {
			problems = append(problems, engine.Check{Name: "disk", State: engine.Fail, Detail: fmt.Sprintf("%s free %s; %s needed", engine.HumanSize(free), where, engine.HumanSize(need)),
				Fix: fmt.Sprintf("free about %s, then check again", engine.HumanSize(need-free))})
		}
	}
	free = engine.FreeBytes(store)
	_, rest := o.Missing()
	if volume(store) == volume(o.Fetch.Cache) { // what is downloaded takes its room already
		for _, f := range append(o.set.Files, o.set.Members...) {
			if o.here(f) {
				need -= f.Size
			}
		}
	} else {
		short("where the downloads go", rest, engine.FreeBytes(o.Fetch.Cache))
	}
	short("on this Mac", need, free)
	return need, free, problems
}

// volume is the volume PATH is on, or will be.
func volume(path string) int32 {
	var st unix.Stat_t
	for ; unix.Stat(path, &st) != nil && path != filepath.Dir(path); path = filepath.Dir(path) {
	}
	return st.Dev
}

// python is the archive of the Python that the root helper runs: the one the release has for this Mac.
func (o *Order) python() (string, error) {
	row := map[string]string{"arm64": "python_arm64", "amd64": "python_x86_64"}[runtime.GOARCH]
	for _, d := range o.Release.Downloads {
		if d.Row == row {
			return fetch.Path(o.Fetch.Cache, d.SHA256), nil
		}
	}
	return "", broken("the administrator helper cannot be used", fmt.Errorf("the release has no %s", row))
}

// broken is a fault in hao's own files.
func broken(what string, err error) error {
	return &work.Stop{What: what, Why: err.Error(), Left: untouched, Err: err,
		Do: []string{"run the install command again: it puts hao's files back in place"}}
}
