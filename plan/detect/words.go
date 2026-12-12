package detect

import (
	"fmt"
	"strings"

	"github.com/lythka/hao/core/work"
)

// Every sentence a person reads from this package is here. The facts they are made of are in the values (Target, Profile,
// Chosen); a screen that wants other words takes the facts. A note, a verdict and a reason in the install record are the
// Python's word for word, because the record is a file and the notes are compared; what to do about a refusal is said for
// the app, which has no options to type.

const (
	softwareGraphics = "software graphics"
	genericFor       = "virtual machines and non-Apple PCs"
	untouched        = "nothing was downloaded or written"

	efiSource   = "pinned OCLP source and payloads; no installed OCLP application"
	composedBy  = "hao detect --compose (tools/hao/src/compose.py)"
	donorRole   = "legacy Intel hardware ABI selection; never the target OS identity"
	oclpComment = "composed from OCLP's model table; entries (the support package paths) are resolved when the hardware overlay is built for this model (release/host-tools/oclp-hardware)"
)

func sourceWords(s Source) string {
	switch s.Kind {
	case "recorded":
		if s.OCLP != "" {
			return fmt.Sprintf("recorded OCLP profile %s (OCLP %s)", s.Recorded, s.OCLP)
		}
		return fmt.Sprintf("recorded OCLP profile %s: no OCLP patch sets", s.Recorded)
	case "table":
		return "OCLP's model table (release/host-tools/oclp-hardware/models.json)"
	}
	return "device rules (release/data/detect-rules.json)"
}

func noteNoRecorded(model string) string {
	return fmt.Sprintf("no recorded OCLP profile for %s: patch sets come from device rules, not OCLP", model)
}

func noteNoRule(d Device) string {
	return fmt.Sprintf("no rule for %s %s:%s (%s): its hardware gets no pack", d.Role, d.Vendor, d.Device, pyName(d.Name))
}

func noteNotIntel(machine string) string {
	return fmt.Sprintf("this Mac is %s, not an Intel Mac: the profile is only useful for testing", machine)
}

func notePacksNotProven(model string, packs []string) string {
	return fmt.Sprintf("packs not proven on %s: %s", model, strings.Join(packs, ", "))
}

// pyName is a name that may be missing, as Python prints it.
func pyName(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

// Notes of a composed target.

func noteReviewed(model, name string) string {
	return fmt.Sprintf("%s: the reviewed, boot-proven target %s", model, name)
}

func noteOtherBoard(board, name, reviewed string) string {
	return fmt.Sprintf("board id %s differs from the reviewed %s target (%s): composed instead", board, name, reviewed)
}

func noteGeneric(vendor, model string) string {
	why := fmt.Sprintf("%s is not in OCLP's model table", model)
	if vendor != "" && vendor != "Apple" {
		why = fmt.Sprintf("firmware vendor %s: not a Mac, so no Mac model data applies", vendor)
	}
	return why + ": the generic target (software graphics; image profile generic adds its model pack; a PC brings its own OpenCore: create-installer --opencore EFI)"
}

func noteCPULacks(lacking []string) string {
	return fmt.Sprintf("this CPU lacks %s, which the hao runtime needs: not supported", strings.Join(lacking, ", "))
}

func noteModelCPULacks(model, generation string, lacking []string) string {
	return fmt.Sprintf("%s CPU (%s) lacks %s, which the hao runtime needs: not supported", model, generation, strings.Join(lacking, ", "))
}

// role is what an OCLP hardware item is for: the part of its name before the colon.
func role(item string) string {
	r, _, _ := strings.Cut(item, ":")
	return r
}

func noteNoPack(l LeftOut) string {
	consequence := "that hardware gets no support"
	switch role(l.Item) {
	case "Graphics":
		consequence = "graphics run in software"
	case "Networking":
		consequence = "Wi-Fi stays off: use Ethernet, or a user pack (docs/design/generalize.md)"
	}
	return fmt.Sprintf("%s: no pack for %s: %s", l.Item, strings.Join(l.Missing, ", "), consequence)
}

func noteNoOverlay(item string, sets []string) string {
	consequence := "not patched"
	switch {
	case strings.HasPrefix(item, "Graphics"):
		consequence = "graphics run in software"
	case strings.HasPrefix(item, "Networking"):
		consequence = "use Ethernet"
	}
	return fmt.Sprintf("%s: this release has no OCLP hardware overlay for %s: left out (%s)", item, strings.Join(sets, ", "), consequence)
}

func noteTryIt(model string, packs []string) string {
	return fmt.Sprintf("packs not proven on %s: %s (try it and report: hao report)", model, strings.Join(packs, ", "))
}

func whyProbed() string {
	return "this Mac's CPU features (hao detect: machdep.cpu.features and leaf7_features)"
}

func whyStock(generation string) string {
	return fmt.Sprintf("what a stock %s CPU guarantees (compose.cpu_flags; the Mac was not probed)", generation)
}

func overlayComment(name string) string {
	return fmt.Sprintf("composed from OCLP's model table; the hardware overlay and its entries are the reviewed target %s's: the same patch sets with the same file operations", name)
}

func profileComment(model, base string, packs []string) string {
	from := "blank"
	if base != blank {
		from = fmt.Sprintf("the %s image's overlay", base)
	}
	return fmt.Sprintf("composed by hao for %s: %s plus the packs its OCLP patch sets and board id detect (%s)", model, from, strings.Join(packs, ", "))
}

// Verdict is what a Mac gets, in a few words: one line, what works and what it is without.
type Verdict struct {
	Support        Support
	Line           string
	Works, Missing []string
}

var verdicts = map[Support]string{
	Own:         "your own OpenCore: hao merges what macOS 27 needs into it (not proven, try it and report)",
	Proven:      "supported: proven on this model",
	Composed:    "not proven on this model: hao can build it (try it and report)",
	Partial:     "not proven on this model, with hardware left out: hao can build it (try it and report)",
	Generic:     "not a Mac hao has data for: the generic image (software graphics) or your own OpenCore",
	Unsupported: "not supported: this CPU cannot run macOS 27 programs through hao",
}

// Verdict says what T gives its Mac.
func (t *Target) Verdict() Verdict {
	v := Verdict{Support: t.Support, Line: verdicts[t.Support], Works: []string{}, Missing: []string{}}
	switch t.Support {
	case Proven:
		label := t.Name
		if label == "" {
			label = "proven"
		}
		v.Works = append(v.Works, "everything the "+label+" image does")
	case Composed, Partial:
		v.Works = append(v.Works, "macOS 27 with hao")
		graphics, without := false, false
		for _, k := range t.Kept {
			v.Works = append(v.Works, k+" (OCLP)")
			graphics = graphics || strings.HasPrefix(k, "Graphics")
		}
		for _, d := range t.Deferred {
			v.Missing = append(v.Missing, d+": left out")
			without = without || strings.HasPrefix(d, "Graphics")
		}
		if without {
			v.Missing = append(v.Missing, "graphics acceleration: software rendering")
		} else if !graphics {
			v.Missing = append(v.Missing, "graphics: Tahoe's own driver for this GPU, not yet checked on macOS 27")
		}
	case Generic:
		v.Works = append(v.Works, "macOS 27 with software graphics")
	}
	return v
}

// Without is what will not work on T's Mac, each in a sentence of its own, for a person who never heard of a pack.
func (t *Target) Without() []string {
	var out []string
	for _, l := range t.Left {
		switch role(l.Item) {
		case "Graphics":
			out = append(out, "Graphics run in software: no acceleration, so windows and video are slow.")
		case "Networking":
			out = append(out, "Wi-Fi does not work: connect the Mac with an Ethernet cable.")
		default:
			_, what, _ := strings.Cut(l.Item, ": ")
			out = append(out, fmt.Sprintf("%s is not supported on this Mac.", strings.TrimSpace(what)))
		}
	}
	if len(t.Lacking) > 0 {
		out = append(out, fmt.Sprintf("The processor cannot run macOS 27's programs: it lacks %s.", strings.Join(t.Lacking, ", ")))
	}
	if t.Support == Generic {
		out = append(out, "Graphics run in software: no acceleration, so windows and video are slow.")
	}
	return out
}

// Reasons of the install record: why a Mac is not a proven one.

const reasonBaseline = "the generic image is an unsupported testing baseline"
const reasonAppleFirmware = "this is a Mac (Apple firmware): the generic image is for virtual machines and non-Apple PCs"

func reasonUnknownGPU(u Unknown) string {
	name := ""
	if u.Name != "" {
		name = " (" + u.Name + ")"
	}
	return fmt.Sprintf("unknown GPU %s%s: no rule picks its packs", u.Device, name)
}

func reasonModelNotProven(model string) string { return model + " is not a proven model" }

func reasonGenericFor(model string) string {
	if model == "" {
		model = genericFor
	}
	return fmt.Sprintf("the generic image (software graphics) for %s, not a proven Mac", model)
}

// Refusals. What, Why and Left are the Python's; Do is what the app's user can do.

const (
	doChooseModel  = "Choose your Mac's model from the list instead."
	doGeneric      = "For a virtual machine or a PC, choose \"A virtual machine or a non-Apple PC\": the generic image, with software graphics."
	doReport       = "Save a report (hao report) and attach it to a GitHub issue: it has no names, serial numbers or addresses."
	doTryOther     = "To try it anyway, choose \"Another Intel Mac, by its Model Identifier\" and type the model: the install record keeps that it is not proven."
	doAgain        = "Run the install command again: it puts hao's files back in place."
	doOwnFolder    = "Make that folder yours and not writable by others (chmod go-w), or put hao in another folder."
	doOwnDisk      = "Put hao in a folder on this Mac's own disk."
	doOwnership    = "Or turn on ownership for that drive: select it in the Finder, choose File > Get Info, and turn off \"Ignore ownership on this volume\"."
	doIntelBuilder = "Make the installer for the Intel Mac by its model: this Mac only makes it."
)

func stop(what, why string, do ...string) *work.Stop {
	return &work.Stop{What: what, Why: why, Left: untouched, Do: do}
}

func toolWords(e *toolError) string {
	cmd := strings.Join(e.argv, " ")
	switch {
	case e.slow:
		return cmd + " took too long to answer"
	case e.nonsense:
		return cmd + " answered something hao cannot read"
	}
	return cmd + " failed"
}

func unreadable(e *toolError) *work.Stop {
	s := stop("this Mac could not be read", toolWords(e), "Try again.", doChooseModel)
	s.Err = e
	return s
}

func damaged(file string, err error) *work.Stop {
	s := stop("hao's own files are damaged", fmt.Sprintf("%s cannot be read: %v", file, err), doAgain)
	s.Err = err
	return s
}

func stopNoInstaller() *work.Stop {
	return stop("this release cannot make a USB installer", "it has no Recovery for one", doAgain)
}

func stopNotIntel(machine string) *work.Stop {
	return stop("hao cannot make an image for this Mac", fmt.Sprintf("this Mac is %s, not an Intel Mac", machine), doIntelBuilder)
}

func stopNotThisMac(model string) *work.Stop {
	return stop(fmt.Sprintf("this Mac (%s) is not one this release can install on", model),
		"its startup files and hardware support are not described yet", doChooseModel, doReport)
}

func stopUnsupported(model string, t *Target) *work.Stop {
	line := verdicts[Unsupported]
	_, short, _ := strings.Cut(line, ": ")
	var why []string
	for _, n := range t.Notes {
		if strings.Contains(n, "hao runtime needs") {
			why = append(why, n)
		}
	}
	if len(why) == 0 {
		why = []string{line}
	}
	return stop(fmt.Sprintf("%s is not supported: %s", model, short), strings.Join(why, "; "), doReport)
}

func stopNoData(model string, t *Target) *work.Stop {
	return stop(fmt.Sprintf("hao has no model data for this machine (%s)", model), t.Notes[0], doGeneric)
}

func stopNoImageProfile(name string, have []string) *work.Stop {
	one := "none in this checkout"
	if len(have) > 0 {
		one = strings.Join(have, ", ")
	}
	return stop("no image profile "+name, "--profile takes an image profile by name or a profile file from hao detect", "One of: "+one)
}

func stopNoRecorded(image, target, model string) *work.Stop {
	return stop(fmt.Sprintf("image profile %s: its target %s has no recorded profile", image, target),
		fmt.Sprintf("no recorded profile for %s: run `hao detect` on that Mac and pass --profile", model), doAgain)
}

func stopBlank() *work.Stop {
	return stop("the blank image has no platform: it does not start a Mac or PC by itself",
		"blank is the OS layer every image shares; a Mac needs its OpenCore and drivers composed onto it (docs/layout.md, Blank image)",
		doChooseModel, doGeneric)
}

func stopGenericOnMac() *work.Stop {
	return stop("the generic image is for virtual machines and non-Apple PCs, not a Mac",
		"This generic image is for virtual machines and non-Apple PCs, not for Mac hardware.", doChooseModel)
}

func stopGenericUnproven() *work.Stop {
	return stop("the generic image needs --unproven",
		"The generic image is an unsupported baseline for testing: it runs with software graphics on hardware hao does not know, and nothing about it is proven.",
		doGeneric)
}

func stopNotProven(model string, reasons []string) *work.Stop {
	return stop(model+" is not a Mac hao has proven", strings.Join(reasons, "; "), doChooseModel, doTryOther)
}

func stopReleaseLacksProfile(release, image string, have []string) *work.Stop {
	one := "none (an older release)"
	if len(have) > 0 {
		one = strings.Join(have, ", ")
	}
	return stop(fmt.Sprintf("release %s has no image profile %s", release, image), "", "One of: "+one)
}

// stopNoImageFor is a Mac hao can compose whose image this release does not carry.
func stopNoImageFor(model, release, image string, have []string) *work.Stop {
	return stop(fmt.Sprintf("this release has no image for %s", model),
		fmt.Sprintf("a Mac hao has not proven is built from the image %s, and release %s carries only %s", image, release, strings.Join(have, ", ")),
		doChooseModel, doReport)
}

func stopNoAssembly(name string, have []string) *work.Stop {
	return stop("no assembly "+name, "", "One of: "+strings.Join(have, ", "))
}

func stopNoSingleAssembly(model string) *work.Stop {
	return stop("no single release assembly for "+model, "", doAgain)
}

func stopCount(n int, image string) *work.Stop {
	count := "no"
	if n > 0 {
		count = fmt.Sprint(n)
	}
	return stop(fmt.Sprintf("%s assemblies build image profile %s", count, image), "", doAgain)
}

func stopOtherTarget(assembly, builds, mac string) *work.Stop {
	return stop(fmt.Sprintf("assembly %s builds for target %s, the Mac is %s", assembly, pyName(builds), mac), "", doAgain)
}

// stopStandIn is a model identifier that is only the one the generic image gives a machine: the release's image for a Mac
// is not for it. The Python says "assembly A builds for target T, the Mac is generic".
func stopStandIn(model string) *work.Stop {
	return stop(fmt.Sprintf("hao has no image of its own for %s", model),
		"that model identifier is the one the generic image gives a virtual machine or a PC", doGeneric)
}

func stopOtherSet(assembly, set, image string) *work.Stop {
	return stop(fmt.Sprintf("assembly %s builds set %s, not image profile %s", assembly, pyName(set), image), "", doAgain)
}

func stopImageTarget(image, target, mac string) *work.Stop {
	return stop(fmt.Sprintf("image profile %s is for target %s, the Mac is %s", image, pyName(target), pyName(mac)), "", doAgain)
}

func stopNotPrivate(why string) *work.Stop {
	do := []string{doOwnFolder}
	if strings.Contains(why, "lets any user of this Mac change its files") {
		do = []string{doOwnDisk, doOwnership}
	}
	return stop("the macOS files were not prepared: "+why, "", do...)
}

func stopNotWritten(model, name string, err error) *work.Stop {
	s := stop(fmt.Sprintf("the composed target for %s could not be written", model), err.Error(),
		fmt.Sprintf("Move release/composed/%s away and try again.", name))
	s.Err = err
	return s
}
