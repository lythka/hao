package engine

import (
	"fmt"
	"os"
	"path/filepath"
)

// Choice is an answer to "Which Mac is the installer for?".
type Choice struct {
	Kind  string // model, detect, generic, other
	Model string // the model identifier, or the generic profile
	Label string
	Note  string // "proven", "composed: not proven"
}

// MacChoices are the first question's answers, in the Python order: each proven model, this Mac when hao runs on
// an Intel Mac, the generic image when the release has one, and another Mac by its Model Identifier.
func MacChoices(r *Release, d Data, thisMac ThisMac) []Choice {
	var out []Choice
	for _, m := range r.ProvenModels {
		out = append(out, Choice{Kind: "model", Model: m, Label: d.ModelName(m) + " · " + m, Note: "proven"})
	}
	if thisMac.Intel {
		out = append(out, Choice{Kind: "detect", Label: "This Mac", Note: "detected when you continue"})
	}
	if g := r.GenericProfiles(); len(g) > 0 {
		out = append(out, Choice{Kind: "generic", Model: g[0], Label: "A virtual machine or a non-Apple PC",
			Note: "software graphics, no GPU acceleration"})
	}
	out = append(out, Choice{Kind: "other", Label: "Another Intel Mac, by its Model Identifier",
		Note: "composed from OCLP's model data: not proven"})
	return out
}

// Row is one plan row: a label and its value.
type Row struct{ Label, Value string }

// Plan is the card shown before the erase question (installer.plan_card): the Mac, where each part of macOS comes
// from, the drive, the download and the time. CACHE is the download cache (~/Library/Caches/hao).
func Plan(r *Release, d Data, c Choice, drive Drive, cache string) []Row {
	model := c.Model
	name := d.ModelName(model)
	forValue := name
	if name != model && model != "" {
		forValue += " · " + model
	}
	if c.Kind == "model" {
		forValue += "   proven"
	} else {
		forValue += "   experimental"
	}
	macos := d.MacOSName(r.GoldenBuild)
	if len(macos) > 6 {
		macos = macos[6:]
	}
	if r.CacheRebuild != nil {
		macos += ", its shared cache rebuilt for this Mac"
	}
	runtime := r.HaoRuntime
	if len(runtime) > 7 {
		runtime = runtime[:7]
	}
	intel := "drivers from macOS Tahoe " + r.DonorBuild
	if r.OCLP != "" {
		intel += " · OCLP graphics, Wi-Fi, audio"
	}
	rows := []Row{
		{"For", forValue},
		{"macOS", macos},
		{"Intel", intel},
		{"ARM apps", "hao-runtime " + runtime + " runs them on the Intel CPU"},
		{"Fixes", fmt.Sprintf("%d, each one listed by hao explain", r.Fixes(c))},
		{"Drive", drive.Label() + ", erased"},
	}
	files, bytes := Missing(r, cache)
	switch files {
	case 0:
		rows = append(rows, Row{"Download", "nothing: every file is already on this Mac, checked"})
	case 1:
		rows = append(rows, Row{"Download", fmt.Sprintf("1 file, %s, checked against the release", HumanSize(bytes))})
	default:
		rows = append(rows, Row{"Download", fmt.Sprintf("%d files, %s, each checked against the release", files, HumanSize(bytes))})
	}
	if mins := d.Minutes(r); mins > 0 {
		rows = append(rows, Row{"Time", fmt.Sprintf("about %d minutes after the downloads; safe to walk away, with the lid open",
			max(5, (mins+2)/5*5))})
	}
	return rows
}

// Missing counts the release's downloads not yet in CACHE/sha256/<hex>, and their bytes.
func Missing(r *Release, cache string) (files int, bytes int64) {
	// As space.to_fetch: each download that is not streamed and each asset but the bootstrap, present when
	// CACHE/sha256/SHA256 holds it at its pinned size; assets that come out of the bundle need the bundle once.
	here := func(sha string, size int64) bool {
		if sha == "" || cache == "" {
			return false
		}
		st, err := os.Stat(filepath.Join(cache, "sha256", sha))
		return err == nil && st.Size() == size
	}
	needBundle := false
	for _, dl := range r.Downloads {
		if bool(dl.Stream) || here(dl.SHA256, dl.Size) {
			continue
		}
		files++
		bytes += dl.Size
	}
	for _, a := range r.Assets {
		if a.Role == "bootstrap" || here(a.SHA256, a.Size) {
			continue
		}
		if a.Bundle != "" && r.Bundle != nil && a.Bundle == r.Bundle.File {
			needBundle = true
			continue
		}
		files++
		bytes += a.Size
	}
	if needBundle && !here(r.Bundle.SHA256, r.Bundle.Size) && !givenBundle(r) {
		files++
		bytes += r.Bundle.Size
	}
	return files, bytes
}

// givenBundle reports the release's archive that the install command has downloaded and checked already (HAO_BUNDLE,
// pipeline/bootstrap.sh): hao takes the release's files out of it, so they are not a download any more.
func givenBundle(r *Release) bool {
	p := os.Getenv("HAO_BUNDLE")
	if p == "" || filepath.Base(p) != r.Bundle.SHA256 { // the bootstrap names it by its sha256
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.Size() == r.Bundle.Size
}

// HumanSize is "1.4 GB", "820 MB" (decimal units, as Finder shows them).
func HumanSize(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%d MB", n/1_000_000)
	case n >= 1e3:
		return fmt.Sprintf("%d kB", n/1_000)
	}
	return fmt.Sprintf("%d bytes", n)
}
