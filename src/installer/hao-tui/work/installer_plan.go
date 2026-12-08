package work

import (
	"cmp"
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
	{LayerDrive, "USB drive", Tools, "Erased, then three volumes"},
	{LayerKernel, "Darwin 27 kernel", GoldenGate, "Apple's, in its Intel form"},
	{LayerDrivers, "Intel drivers", Tahoe, "From macOS Tahoe"},
	{LayerGraphics, "Graphics, Wi-Fi, audio", OCLP, "From OpenCore Legacy Patcher"},
	{LayerSystem, "macOS 27 system", GoldenGate, "Apple's own files, unchanged"},
	{LayerFixes, "Metal and Live Text", Hao, "Fixed for Intel graphics"},
	{LayerRuntime, "hao-runtime", Hao, "Runs Apple silicon programs"},
	{LayerRecovery, "Installer and Recovery", GoldenGate, "Starts your Mac and installs"},
	{LayerWritten, "Written and checked", Hao, "Every file is read back"},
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

// downloadName is a large file in a person's words. The others keep their file's name.
func downloadName(f engine.Download) string {
	switch {
	case strings.HasPrefix(f.Row, "ipsw_2"):
		return "macOS 27"
	case f.Row == "installer":
		return "macOS Tahoe"
	case f.Row == "kdk":
		return "Apple's Kernel Debug Kit"
	case strings.HasPrefix(f.Row, "psp_"):
		return "OpenCore Legacy Patcher's drivers"
	}
	return f.Name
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
	for _, f := range r.Downloads {
		p.Steps = append(p.Steps, Step{ID: GetStep(f.Name), Layer: downloadLayer(f.Row), Name: downloadName(f), Doing: "downloading and checking",
			Weight: float64(f.Size) / nominalRate})
	}
	if archive && r.Bundle != nil {
		p.Steps = append(p.Steps, Step{ID: GetStep(r.Bundle.File), Layer: LayerRuntime, Name: "hao's own files",
			Doing: "downloading and checking", Weight: float64(r.Bundle.Size) / nominalRate})
	}
	p.Steps = append(p.Steps,
		Step{StepErase, LayerDrive, "The USB drive", "erasing it and laying it out", 0.5},
		Step{StepPlace, LayerRuntime, "hao's parts", "putting them in place, each checked", 0.5})
	p.Steps = append(p.Steps, madeSteps(r.Made(), d)...)
	p.Steps = append(p.Steps,
		Step{StepKit, LayerRecovery, "Installation files", "putting the recipes and parts together", max(d.Weights.Kit, 1)},
		Step{StepRecovery, LayerRecovery, "The installer's Recovery", "adding the drivers and the installer to it", 2},
		Step{StepBoot, LayerWritten, "Startup files", "writing OpenCore and the Recovery", 1},
		Step{StepWrite, LayerWritten, "hao and the installation files", "writing them to the drive", max(d.Weights.Write/2, 1)},
		Step{StepVerify, LayerWritten, "Everything on the drive", "reading it back and checking it", max(d.Weights.Write/2, 1)})
	return p
}

// madeSteps are the parts that make ROWS, in the order they are made (build-steps.json), each once.
func madeSteps(rows []string, d engine.Data) []Step {
	var out []Step
	add := func(st engine.BuildStep, has []string) {
		out = append(out, Step{MakeStep(has[0]), layerOf(has), st.Label, cmp.Or(st.Doing, "making it"), max(d.Cost(has), 0.05)})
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
