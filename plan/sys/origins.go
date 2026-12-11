package engine

import "strings"

// The four places a part of macOS 27 on an Intel Mac comes from, in the order every screen shows them.
const (
	OriginGoldenGate = iota // macOS 27 itself, Golden Gate (the IPSW)
	OriginTahoe             // the donor: macOS Tahoe's installer and Kernel Debug Kit, for the Intel drivers
	OriginOCLP              // OpenCore Legacy Patcher's support packages and the OpenCore stack it builds on
	OriginHao               // hao's own files: its assets, runtime and bundle
	OriginTools             // tools that build the installer and are not installed (Python, ipsw)
)

// OriginNames are the origins' names, by index.
var OriginNames = [5]string{"Golden Gate", "Tahoe", "OCLP", "hao", "tools"}

// OriginOf is where a download row comes from. The table is explicit: a row it does not name is a tool.
func OriginOf(row string) int {
	switch {
	case strings.HasPrefix(row, "ipsw_2"):
		return OriginGoldenGate
	case row == "installer" || row == "kdk":
		return OriginTahoe
	case strings.HasPrefix(row, "psp_"), row == "opencore_release", row == "virtualsmc_release",
		strings.HasPrefix(row, "ocbinarydata"), strings.HasPrefix(row, "lilu"), strings.HasPrefix(row, "whatevergreen"):
		return OriginOCLP
	}
	return OriginTools
}

// OriginBytes is how many bytes a release downloads from each origin: downloads by row, and hao's own files (the
// bundle, which carries the assets, or the assets and runtime archives when there is no bundle).
func OriginBytes(r *Release) [5]int64 {
	var out [5]int64
	if r == nil {
		return out
	}
	for _, d := range r.Downloads {
		out[OriginOf(d.Row)] += d.Size
	}
	if r.Bundle != nil {
		out[OriginHao] += r.Bundle.Size
	} else {
		for _, a := range append(append([]Asset{}, r.Assets...), r.Archives...) {
			out[OriginHao] += a.Size
		}
	}
	return out
}
