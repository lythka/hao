package recipe

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// Config is what the overlays of a set are made from.
type Config struct {
	Tree   *Tree
	Set    string // the set file or profile (Tree.SetPath)
	Target string // the target file (Tree.TargetPath)
	Donor  string // the Tahoe donor build, whose rows are read
	// Golden is the macOS 27 build: only its rows are read and each recipe's "requires" is checked against it. Empty, as
	// for a Recovery: the rows of every macOS 27 build are read, and a recipe that requires one is refused.
	Golden string
	Out    string // the folder the overlays go into, made when it is not there
	// System is the macOS 27 System (the row golden_gate_userspace's filesystem.dmg, mounted by the caller): the bytes an
	// edit of one of its files starts from. Only read.
	System string
	// BaseRoot is the volume the overlays go onto when that is a Recovery's BaseSystem (mounted by the caller): the bytes
	// of every file a recipe edits or moves. Only read.
	BaseRoot string
	Packs    []string          // the selected packs; nil: those the target detects
	Only     []string          // make only these declared paths
	Builds   map[string]string // recipe: its make.sh output folder, when the build staged it; else make.sh runs here, once
	Checked  map[string]string // rows already copied and checked in this private staging job
	Expanded map[string]string // row: a folder made from it already and checked by the caller (the KDK's kexts)
	Edits    Edits             // what applies edit specs (work/patch)
}

// Result is what Make made.
type Result struct {
	Report []Outcome      // every declared path, in path order: report.json
	Counts map[string]int // how many paths of each outcome
	Ledger *Ledger
	Packs  []string // the overlays that were written, Out/<pack>
}

// Refused is the first path that is neither made nor left to the target, as a failure; nil when there is none.
func (r *Result) Refused(what string) error {
	for _, o := range r.Report {
		if o.Outcome != "made" && o.Outcome != "deferred" {
			return &work.Stop{What: what, Why: o.Path + ": " + o.Reason, Left: "the overlays are not complete and must not be installed", Err: errors.New(o.Outcome)}
		}
	}
	return nil
}

// Make writes the overlays of a set for a target, as pipeline/materialize.py does: Out/<pack>/files/<path> for every file
// the set's recipes declare and that can be made on this Mac, Out/<pack>/manifest.json with each file's sha256, mode, owner
// and flags, Out/report.json with every path's outcome, and Out/deferred.json with the paths only the target can make, in
// an order it can make them in. A path whose source is missing is reported "unresolved", never guessed; Make fails only
// for what stops everything: a recipe that does not fit the target, a row that is not what its sha256 says, the end of CTX.
// It does not run Lint: materialize.py does not either, and the Recovery's set has entries ledger.py refuses.
func Make(ctx context.Context, rep *work.Report, c Config) (res *Result, err error) {
	defer func() {
		if err != nil {
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			} else {
				err = refuse("the files of hao's recipes could not be made", err)
			}
		}
	}()
	t := c.Tree
	packs, err := t.Packs()
	if err != nil {
		return nil, err
	}
	selected := c.Packs
	if selected == nil {
		if selected, err = t.DetectPacks(c.Target); err != nil {
			return nil, err
		}
	}
	build := c.Donor
	if c.Golden != "" {
		build = c.Golden + "/" + c.Donor
	}
	ledger, err := t.ledger(ctx, c.Set, c.Target, build)
	if err != nil {
		return nil, err
	}
	target, err := readObject(c.Target)
	if err != nil {
		return nil, err
	}
	platform := pyjson.Object{}
	if target.Has("platform_data") {
		var ok bool
		if platform, ok = get(target, "platform_data").(pyjson.Object); !ok {
			return nil, errors.New("platform data must be a JSON object")
		}
	}
	if err := os.MkdirAll(c.Out, 0o777); err != nil {
		return nil, err
	}
	private, err := privateDir(ctx, c.Out) // the run's checked row copies, removed when it is done
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(private)
	all, err := t.repoRows(c.Donor, c.Golden)
	if err != nil {
		return nil, err
	}
	if rep != nil {
		rep.Phase("", 0)
	}
	copies := map[string]string{}
	maps.Copy(copies, c.Checked)
	rows := &checkedRows{ctx: ctx, top: t.Top, rows: all, folder: private, copies: copies, expanded: c.Expanded,
		count: func(n int64) { add(rep, n) }}
	built := map[string]string{}
	for k, v := range c.Builds {
		built[k] = v
	}
	builds := func(recipe string) (string, error) {
		if dir, ok := built[recipe]; ok {
			return dir, nil
		}
		script := filepath.Join(t.Patches, recipe, "make.sh")
		if !isFile(script) {
			return "", nil
		}
		dest := filepath.Join(private, recipe, "build")
		if err := os.MkdirAll(filepath.Dir(dest), 0o777); err != nil {
			return "", err
		}
		if out, err := apple27.Command(ctx, "/bin/sh", script, dest).CombinedOutput(); err != nil {
			return "", fmt.Errorf("%s: its make.sh failed: %w: %s", recipe, err, strings.TrimSpace(string(out)))
		}
		built[recipe] = dest
		return dest, nil
	}
	src, err := newSources(rows, c.System, c.BaseRoot, builds)
	if err != nil {
		return nil, err
	}
	defer src.close()
	packOf := func(recipe string) (string, bool) {
		pack := ""
		for _, p := range packs {
			if slices.Contains(p.Recipes, recipe) { // a recipe in two packs counts for the last, as a dict does
				pack = p.Name
			}
		}
		return pack, pack != "" && slices.Contains(selected, pack)
	}
	phaseOf := func(pack string) any {
		for _, p := range packs {
			if p.Name == pack {
				return p.Phase()
			}
		}
		return nil
	}
	comp := &composer{ctx: ctx, tree: t, src: src, edits: c.Edits, platform: platform}
	report, err := comp.materialise(ledger, c.Out, packOf, phaseOf, c.Only, rep)
	if err != nil {
		return nil, err
	}
	res = &Result{Report: report, Counts: map[string]int{}, Ledger: ledger}
	for _, o := range report {
		res.Counts[o.Outcome]++
		if o.Outcome == "made" && !slices.Contains(res.Packs, o.Pack) {
			res.Packs = append(res.Packs, o.Pack)
		}
	}
	slices.Sort(res.Packs)
	if rep != nil {
		rep.Note(fmt.Sprintf("%d files made, %d left to the Mac they are for", res.Counts["made"], res.Counts["deferred"]))
	}
	return res, nil
}
