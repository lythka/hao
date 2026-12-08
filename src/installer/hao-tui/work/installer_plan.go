package work

import (
	"cmp"
	neturl "net/url"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// The layers of a USB installer, bottom first.
const (
	LayerDrive    LayerID = "drive"
	LayerKernel   LayerID = "kernel"
	LayerDrivers  LayerID = "drivers"
	LayerGraphics LayerID = "graphics"
	LayerSystem   LayerID = "system"
	LayerFixes    LayerID = "fixes"
	LayerRuntime  LayerID = "runtime"
	LayerRecovery LayerID = "recovery"
	LayerWritten  LayerID = "written"
)

// InstallerLayers are drawn bottom first. What each holds is layerOf and the steps below.
var InstallerLayers = []Layer{
	{LayerDrive, "USB drive", Tools, "Everything on it is removed. It gets a volume to start from and one for the installation files."},
	{LayerKernel, "Darwin 27 kernel", GoldenGate, "The core of macOS 27, and the tool that links it with the Intel drivers."},
	{LayerDrivers, "Intel drivers", Tahoe, "Drivers and tools from macOS Tahoe. macOS 27 has none for Intel."},
	{LayerGraphics, "Graphics, Wi-Fi, audio", OCLP, "Drivers for older Macs, from OpenCore Legacy Patcher."},
	{LayerSystem, "macOS 27 system", GoldenGate, "macOS itself, out of Apple's restore image."},
	{LayerFixes, "Metal and Live Text", Hao, "Shaders and Live Text, changed for older Intel graphics."},
	{LayerRuntime, "hao-runtime", Hao, "Runs Apple silicon programs on the Intel processor."},
	{LayerRecovery, "Installer and Recovery", GoldenGate, "The small system the installer runs in, with drivers for the other Mac."},
	{LayerWritten, "Written and checked", Hao, "Everything goes to the drive, is read back and compared."},
}

// The steps that are not one file or one made part.
const (
	StepErase    StepID = "erase"      // the drive erased, laid out and mounted
	StepPlace    StepID = "place"      // downloads where the parts read them
	StepKit      StepID = "kit"        // the installation files put together
	StepRecovery StepID = "recovery"   // the installer's Recovery prepared
	StepBoot     StepID = "write-boot" // OpenCore and the Recovery on the drive
	StepWrite    StepID = "write-kit"  // hao and the installation files on the drive
	StepVerify   StepID = "verify"     // everything on the drive read back
	getPrefix           = "get:"       // get:FILE, one download
	makePrefix          = "make:"      // make:ROW, one made part, by its first row
)

// GetStep is the step that downloads the file NAME; MakeStep the one that makes the part with first row ROW.
func GetStep(name string) StepID { return StepID(getPrefix + name) }

// MakeStep is the step that makes the part whose first row is ROW.
func MakeStep(row string) StepID { return StepID(makePrefix + row) }

// rowLayers says which layer a made part belongs to, by any of its rows. A part not named here is one of hao's fixes.
var rowLayers = map[string]LayerID{
	"golden_gate_userspace": LayerSystem, "golden_gate_basesystem": LayerRecovery, "golden_gate_installer_art": LayerRecovery,
	"python_site": LayerRecovery, "darwin27_kernel": LayerKernel, "tahoe_kc_builder": LayerKernel, "tahoe_kmutil": LayerDrivers,
	"oclp_hardware": LayerGraphics, "hao_runtime": LayerRuntime, "hao_runtime_fold": LayerRuntime, "hao_runtime_fold_catalog": LayerRuntime,
}

func layerOf(rows []string) LayerID {
	for _, r := range rows {
		if l, ok := rowLayers[r]; ok {
			return l
		}
	}
	return LayerFixes
}

// describe is a download in a person's words: its name, and what it is and what it is for. Files with the same name are one
// thing to a person, such as Python and its packages.
func describe(row string) (name, about string) {
	switch {
	case strings.HasPrefix(row, "ipsw_2"):
		return "macOS 27", "Apple's restore image for Apple silicon Macs. The system and its installer come out of it."
	case row == "installer":
		return "macOS Tahoe", "The last macOS for Intel Macs. macOS 27 has no Intel drivers, so they come from here."
	case row == "kdk":
		return "Kernel Debug Kit", "Apple's kit for macOS Tahoe. It has the Intel programs of the drivers."
	case strings.HasPrefix(row, "psp_"):
		return "OpenCore Legacy Patcher", "Drivers for the graphics, Wi-Fi and audio of older Macs."
	case strings.HasPrefix(row, "opencore"):
		return "OpenCore", "Starts macOS 27 on a Mac that Apple does not support."
	case strings.HasPrefix(row, "python"):
		return "Python", "Parts of hao are written in it. It runs on this Mac and in the installer."
	case row == "ipsw_tool":
		return "ipsw", "The tool that opens Apple's restore image."
	}
	return "", ""
}

// downloadLayer puts a download in the layer it becomes: the macOS restore image fills "macOS 27 system" as it arrives.
func downloadLayer(row string) LayerID {
	switch engine.OriginOf(row) {
	case engine.OriginGoldenGate:
		return LayerSystem
	case engine.OriginTahoe:
		return LayerDrivers
	case engine.OriginOCLP:
		return LayerGraphics
	case engine.OriginHao:
		return LayerRuntime
	}
	return LayerRecovery // Python, the ipsw tool and the installer's packages
}

// DownloadsAtOnce is how many files arrive side by side: the two large ones of Apple's, begun first, and two places for the
// others to pass through.
const DownloadsAtOnce = 4

// nominalRate turns a download's size into a weight in minutes: 100 Mbit/s. The time left comes from the run's own pace.
const nominalRate = 12.5e6 * 60

// InstallerPlan is the plan for a USB installer made from release R: every download, the erase, every part this Mac
// makes, the installation files, the Recovery and the writing. ARCHIVE is false when the install command has the
// release's own archive already. Downloads come first: nothing is erased before every file is here.
func InstallerPlan(r *engine.Release, d engine.Data, archive bool) Plan {
	p := Plan{Title: "Making the installer", Layers: InstallerLayers}
	get := func(name, file, url, about string, layer LayerID, size int64) {
		st := Step{ID: GetStep(file), Layer: layer, Name: cmp.Or(name, file), Doing: "downloading", About: about, File: file, Size: size, Weight: float64(size) / nominalRate}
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
		get("hao", b.File, b.URL, "hao's fixes, and hao-runtime, which runs Apple silicon programs on the Intel processor.", LayerRuntime, b.Size)
	}
	p.Steps = append(p.Steps,
		Step{ID: StepErase, Layer: LayerDrive, Name: "USB drive", Doing: "erasing", Weight: 0.5},
		Step{ID: StepPlace, Layer: LayerRuntime, Name: "hao's parts", Doing: "unpacking", Weight: 0.5})
	p.Steps = append(p.Steps, madeSteps(r.Made(), d)...)
	p.Steps = append(p.Steps,
		Step{ID: StepKit, Layer: LayerRecovery, Name: "Installation files", Doing: "collecting", Weight: max(d.Weights.Kit, 1)},
		Step{ID: StepRecovery, Layer: LayerRecovery, Name: "Recovery", Doing: "adding drivers", Weight: 2},
		Step{ID: StepBoot, Layer: LayerWritten, Name: "Startup files", Doing: "writing", Weight: 1},
		Step{ID: StepWrite, Layer: LayerWritten, Name: "Files on the drive", Doing: "writing", Weight: max(d.Weights.Write/2, 1)},
		Step{ID: StepVerify, Layer: LayerWritten, Name: "Final check", Doing: "reading back", Weight: max(d.Weights.Write/2, 1)})
	return p
}

// madeSteps are the parts that make ROWS, in the order they are made (build-steps.json), each once.
func madeSteps(rows []string, d engine.Data) []Step {
	var out []Step
	add := func(st engine.BuildStep, has []string) {
		out = append(out, Step{ID: MakeStep(has[0]), Layer: layerOf(has), Name: st.Label, Doing: cmp.Or(st.Doing, "making it"), Weight: max(d.Cost(has), 0.05)})
	}
	left := slices.Clone(rows)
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
func (id StepID) IsDownload() bool { return strings.HasPrefix(string(id), getPrefix) }
