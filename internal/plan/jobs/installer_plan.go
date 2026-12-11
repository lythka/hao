package jobs

import (
	"cmp"
	neturl "net/url"
	"slices"
	"strings"

	"github.com/lythka/hao/internal/core/work"
	"github.com/lythka/hao/internal/plan/sys"
)

// The layers of the image a USB installer carries, bottom first, and two that are no part of it: the drive, which is
// erased and written, and the tools hao uses on this Mac. The IDs are the install page's (tools/hao/data/image-layers.json),
// which says the same about each layer as the app.
const (
	LayerDrive      work.LayerID = "drive" // the USB drive: what is done to it, under the image
	LayerTools      work.LayerID = "tools" // Python and ipsw: used to make the installer, no part of macOS 27
	LayerRecovery   work.LayerID = "disk"  // the disk's layout and its Recovery
	LayerOpenCore   work.LayerID = "oc"
	LayerKernel     work.LayerID = "xnu"
	LayerDrivers    work.LayerID = "drv"
	LayerGraphics   work.LayerID = "gfx" // OCLP's libraries, with hao's Metal and Live Text part in it
	LayerFrameworks work.LayerID = "fw"
	LayerRuntime    work.LayerID = "rt"
	LayerApps       work.LayerID = "apps"
	LayerCaches     work.LayerID = "seed" // the first-start caches
)

// InstallerLayers are the drive, the tools, then the image's layers bottom first, by their names in the stack. What each
// holds is layerOf and the steps below. The words a person reads about them are in image-layers.json; these are what is
// said where a model has none there.
var InstallerLayers = []work.Layer{
	{ID: LayerDrive, Name: "USB drive", Source: work.Tools, About: "Everything on it is removed. It gets a volume to start from and one for the installation files."},
	{ID: LayerTools, Name: "Tools", Source: work.Tools, About: "Programs hao uses to make the installer. They are no part of macOS 27."},
	{ID: LayerRecovery, Name: "Recovery", Source: work.Tahoe, About: "System, Data, Preboot and Recovery, as on any Mac"},
	{ID: LayerOpenCore, Name: "OpenCore", Source: work.OCLP, About: "starts the Mac and adds hao's kernel parts"},
	{ID: LayerKernel, Name: "Darwin 27 kernel", Source: work.GoldenGate, About: "Apple's own Intel kernel from macOS 27, file unchanged"},
	{ID: LayerDrivers, Name: "Intel drivers", Source: work.Tahoe, About: "the kernel extensions and system parts macOS 27 dropped"},
	{ID: LayerGraphics, Name: "Graphics, Wi-Fi, audio", Source: work.OCLP, About: "OCLP's libraries for hardware macOS no longer supports"},
	{ID: LayerFrameworks, Name: "Intel frameworks", Source: work.GoldenGate, About: "Intel code Apple ships in Golden Gate for Rosetta, run directly by the CPU"},
	{ID: LayerRuntime, Name: "hao-runtime", Source: work.Hao, About: "runs ARM64 code on the Intel CPU"},
	{ID: LayerApps, Name: "Programs, apps and data", Source: work.GoldenGate, About: "ARM-only code from Apple, down to launchd, the first program to start"},
	{ID: LayerCaches, Name: "First-start caches", Source: work.Hao, About: "icons, shaders and fonts prepared in advance"},
}

// MadeOnTarget is the layers of R's image that hao install makes on the Mac the installer is for, not this job: the
// Intel frameworks' shared cache when the release rebuilds it there (docs/commands.md, "hao install builds this Mac's
// shared cache before the first start-up"; patches/golden-gate-shared-cache-install).
func MadeOnTarget(r *engine.Release) []work.LayerID {
	if r != nil && r.CacheRebuild != nil {
		return []work.LayerID{LayerFrameworks}
	}
	return nil
}

// The steps that are not one file or one made part.
const (
	StepErase    work.StepID = "erase"      // the drive erased, laid out and mounted
	StepPlace    work.StepID = "place"      // downloads where the parts read them
	StepKit      work.StepID = "kit"        // the installation files put together
	StepRecovery work.StepID = "recovery"   // the installer's Recovery prepared
	StepBoot     work.StepID = "write-boot" // OpenCore and the Recovery on the drive
	StepWrite    work.StepID = "write-kit"  // hao and the installation files on the drive
	StepVerify   work.StepID = "verify"     // everything on the drive read back
	getPrefix                = "get:"       // get:FILE, one download
	makePrefix               = "make:"      // make:ROW, one made part, by its first row
)

// GetStep is the step that downloads the file NAME; MakeStep the one that makes the part with first row ROW.
func GetStep(name string) work.StepID { return work.StepID(getPrefix + name) }

// MakeStep is the step that makes the part whose first row is ROW.
func MakeStep(row string) work.StepID { return work.StepID(makePrefix + row) }

// rowLayers says which layer a made part belongs to, by any of its rows. A part not named here is one of hao's fixes: Metal,
// Live Text and the Wi-Fi shims, inside the graphics layer.
var rowLayers = map[string]work.LayerID{
	"golden_gate_userspace": LayerApps, "golden_gate_basesystem": LayerRecovery, "golden_gate_installer_art": LayerRecovery,
	"python_site": LayerRecovery, "darwin27_kernel": LayerKernel, "tahoe_kc_builder": LayerKernel, "tahoe_kmutil": LayerDrivers,
	"oclp_hardware": LayerGraphics, "qemu_reference_efi": LayerOpenCore,
	"hao_runtime": LayerRuntime, "hao_runtime_fold": LayerRuntime, "hao_runtime_fold_catalog": LayerRuntime,
}

func layerOf(rows []string) work.LayerID {
	for _, r := range rows {
		if l, ok := rowLayers[r]; ok {
			return l
		}
	}
	return LayerGraphics
}

// describe is a download in a person's words: its name, which is its source's when it is the source's own (the app sets
// the version behind it), and what it is and what it is for. Files with the same name are one thing to a person, such as
// Python and its packages.
func describe(row string) (name, about string) {
	switch {
	case strings.HasPrefix(row, "ipsw_2"):
		return "Golden Gate", "Apple's restore image of macOS 27 for Apple silicon Macs. The system comes out of it."
	case row == "installer":
		return "Tahoe", "Apple's installer of the last macOS for Intel Macs. The Intel drivers come out of it."
	case row == "kdk":
		return "Kernel Debug Kit", "Apple's kit for Tahoe. It has the Intel builds of the drivers."
	case strings.HasPrefix(row, "psp_"):
		return "OCLP", "OpenCore Legacy Patcher's drivers for the graphics, Wi-Fi and audio of older Macs."
	case strings.HasPrefix(row, "opencore"):
		return "OpenCore", "Starts macOS 27 on a Mac that Apple does not support."
	case strings.HasPrefix(row, "python"):
		return "Python", "Parts of hao are written in it. It runs on this Mac and in the installer."
	case row == "ipsw_tool":
		return "ipsw", "The tool that opens Golden Gate's restore image."
	}
	return "", ""
}

// downloadLayer is the layer a download is first of all: the restore image is the programs and apps. Plan.Becomes says
// the rest.
func downloadLayer(row string) work.LayerID {
	switch engine.OriginOf(row) {
	case engine.OriginGoldenGate:
		return LayerApps
	case engine.OriginTahoe:
		return LayerDrivers
	case engine.OriginOCLP:
		if strings.HasPrefix(row, "psp_") {
			return LayerGraphics
		}
		return LayerOpenCore
	case engine.OriginHao:
		return LayerRuntime
	}
	return LayerTools // Python, the ipsw tool and the installer's packages
}

// DownloadsAtOnce is how many files arrive side by side: the two large ones of Apple's, begun first, and two places for the
// others to pass through.
const DownloadsAtOnce = 4

// nominalRate turns a download's size into a weight in minutes: 100 Mbit/s. The time left comes from the run's own pace.
const nominalRate = 12.5e6 * 60

// InstallerPlan is the plan for a USB installer made from release R: every download, the erase, every part this Mac
// makes, the installation files, the Recovery and the writing. ARCHIVE is false when the install command has the
// release's own archive already. Downloads come first: nothing is erased before every file is here.
func InstallerPlan(r *engine.Release, d engine.Data, archive bool) work.Plan {
	p := work.Plan{Title: "Making the installer", Layers: InstallerLayers}
	get := func(name, file, url, about string, layer work.LayerID, size int64) {
		st := work.Step{ID: GetStep(file), Layer: layer, Name: cmp.Or(name, file), Doing: "downloading", About: about, File: file, Size: size, Weight: float64(size) / nominalRate}
		if u, err := neturl.Parse(url); err == nil {
			st.From = u.Hostname()
		}
		p.Steps = append(p.Steps, st)
	}
	for _, f := range r.Downloads {
		name, about := describe(f.Row)
		get(name, f.Name, f.URL, about, downloadLayer(f.Row), f.Size)
	}
	if b := r.Bundle; archive && b != nil {
		get("hao", b.File, b.URL, "hao's release: its fixes, hao-runtime and the first-start caches.", LayerRuntime, b.Size)
	}
	p.Steps = append(p.Steps,
		work.Step{ID: StepErase, Layer: LayerDrive, Name: "USB drive", Doing: "erasing", Weight: 0.5},
		work.Step{ID: StepPlace, Layer: LayerRuntime, Name: "hao's parts", Doing: "unpacking", Weight: 0.5})
	for _, m := range Parts(r.Made(), d) {
		p.Steps = append(p.Steps, m.Step)
	}
	p.Steps = append(p.Steps,
		work.Step{ID: StepKit, Layer: LayerDrive, Name: "Installation files", Doing: "collecting", Weight: max(d.Weights.Kit, 1)},
		work.Step{ID: StepRecovery, Layer: LayerRecovery, Name: "Recovery", Doing: "adding drivers", Weight: 2},
		work.Step{ID: StepBoot, Layer: LayerDrive, Name: "Startup files", Doing: "writing", Weight: 1},
		work.Step{ID: StepWrite, Layer: LayerDrive, Name: "Files on the drive", Doing: "writing", Weight: max(d.Weights.Write/2, 1)},
		work.Step{ID: StepVerify, Layer: LayerDrive, Name: "Final check", Doing: "reading back", Weight: max(d.Weights.Write/2, 1)})
	return p
}

// Part is what one step makes on this Mac: rows of release/inputs.
type Part struct {
	work.Step
	Rows []string
}

// Parts are the parts that make ROWS, in the order they are made (build-steps.json), each once.
// python_site is omitted: Go installers and image builds do not stage Python or PyPI wheels.
func Parts(rows []string, d engine.Data) []Part {
	var out []Part
	add := func(st engine.BuildStep, has []string) {
		out = append(out, Part{work.Step{ID: MakeStep(has[0]), Layer: layerOf(has), Name: st.Label, Doing: cmp.Or(st.Doing, "making it"), Weight: max(d.Cost(has), 0.05)}, has})
	}
	left := slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return row == "python_site" })
	for _, st := range d.Steps {
		has := slices.DeleteFunc(slices.Clone(st.Rows), func(row string) bool { return !slices.Contains(left, row) })
		if len(has) > 0 {
			add(st, has)
			left = slices.DeleteFunc(left, func(row string) bool { return slices.Contains(has, row) })
		}
	}
	for _, row := range left {
		add(d.Step([]string{row}), []string{row})
	}
	return out
}

// IsDownload reports a step that downloads a file.
func IsDownload(id work.StepID) bool { return strings.HasPrefix(string(id), getPrefix) }

// Becomes is what the download ID turns into, its own layer first. The largest download of a source is also the source's
// layers that no download of their own feeds: the restore image is Golden Gate's programs and apps, its Intel frameworks
// and its kernel. A tool, or a step that is not a download, becomes no layer.
func Becomes(p work.Plan, id work.StepID) []work.LayerID {
	source := map[work.LayerID]work.Source{}
	for _, l := range p.Layers {
		source[l.ID] = l.Source
	}
	own := map[work.LayerID]bool{}
	largest := map[work.Source]work.Step{}
	var me work.Step
	for _, s := range p.Steps {
		if !IsDownload(s.ID) {
			continue
		}
		if s.ID == id {
			me = s
		}
		own[s.Layer] = true
		if big, ok := largest[source[s.Layer]]; !ok || s.Size > big.Size {
			largest[source[s.Layer]] = s
		}
	}
	from, ok := source[me.Layer]
	if me.ID == "" || !ok || from == work.Tools {
		return nil
	}
	out := []work.LayerID{me.Layer}
	if largest[from].ID != id {
		return out
	}
	for _, l := range p.Layers {
		if l.Source == from && !own[l.ID] {
			out = append(out, l.ID)
		}
	}
	return out
}

// Feeds are the downloads LAYER is made from, in plan order: Becomes the other way round.
func Feeds(p work.Plan, layer work.LayerID) []work.StepID {
	var out []work.StepID
	for _, s := range p.Steps {
		if IsDownload(s.ID) && slices.Contains(Becomes(p, s.ID), layer) {
			out = append(out, s.ID)
		}
	}
	return out
}
