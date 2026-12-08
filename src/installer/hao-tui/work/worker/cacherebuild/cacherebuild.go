// Package cacherebuild is the app's side of the worker that rebuilds the library cache (the dyld shared cache) with
// Tahoe's Intel libraries folded in: what it is asked, and the words for its phases and its stops.
//
// Today the worker is the Python rebuild behind a layer that gives it the worker's messages
// (src/worker/cache-rebuild). When the rebuild is a program of its own, with the same phases, only Layer goes.
package cacherebuild

import (
	"path/filepath"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
)

// Request is what the rebuild is asked for. The folder it writes below is given to Run; the family is its "family".
type Request struct {
	System          string   `json:"system"` // the four views of the image's volumes, before the fold
	OS              string   `json:"os"`
	App             string   `json:"app"`
	Data            string   `json:"data"`
	Builder         string   `json:"builder"`                  // the release's cache builder archive
	Catalog         string   `json:"catalog"`                  // the release's Swift metadata catalog
	Features        string   `json:"features"`                 // the release's name for what is folded in
	SourceCacheUUID string   `json:"source_cache_uuid"`        // the cache the catalog was made for
	GuestCatalogs   []string `json:"guest_catalogs,omitempty"` // in the release's order
	Inventory       string   `json:"inventory,omitempty"`      // the release's list of source files, to check the views against first
}

// Phases are the rebuild's phases in the order they run, and what a person reads while each does. They are the
// phases of the measured run (431 s on the build Mac); the worker's plan gives each its share of that time. Only the
// last one counts anything yet.
var Phases = []worker.Phase{
	{ID: "audit-views", Doing: "checking the system's files against the release"},
	{ID: "unpack-producer", Doing: "unpacking the cache tools"},
	{ID: "unpack-catalog", Doing: "checking the release's list of Swift types"},
	{ID: "runtime-toolchain", Doing: "getting the helpers ready"},
	{ID: "read-cache", Doing: "reading Golden Gate's libraries"},
	{ID: "prepare", Doing: "working out where each library goes"},
	{ID: "emit", Doing: "writing the libraries"},
	{ID: "metadata", Doing: "collecting the libraries' Swift types"},
	{ID: "patch-tables", Doing: "recording where libraries use each other"},
	{ID: "tables", Doing: "building the lookup tables"},
	{ID: "bootstrap", Doing: "writing the start of the cache"},
	{ID: "package", Doing: "packing the lookup tables"},
	{ID: "assemble", Doing: "putting the cache together"},
	{ID: "swift-conformance", Doing: "rebuilding the Swift lookup tables"},
	{ID: "program-inputs", Doing: "finding the programs on this system"},
	{ID: "loader-serializer", Doing: "getting the launch helper ready"},
	{ID: "cached-loaders", Doing: "preparing fast loading for the libraries"},
	{ID: "headers", Doing: "writing the cache's table of contents"},
	{ID: "cached-finalize", Doing: "finishing the libraries"},
	{ID: "final-program-inputs", Doing: "listing the programs for the finished cache"},
	{ID: "final-cached-loaders", Doing: "preparing fast loading for the finished cache"},
	{ID: "programs", Doing: "preparing fast launch for each program"},
	{ID: "program-finalize", Doing: "adding the programs' launch data"},
	{ID: "sidecars", Doing: "writing the cache's map"},
	{ID: "write-family", Doing: "writing the cache's files"},
	{ID: "clean-up", Doing: "removing the working files"},
	{ID: "verify", Doing: "taking each file's checksum", Unit: "bytes"},
}

const again = "Start again. If it happens again, send a report: it is a fault in hao."

// Stops are the words for the rebuild's own stops.
var Stops = map[string]func(facts map[string]string) *work.Stop{
	"views-differ": func(f map[string]string) *work.Stop {
		_, files, _ := strings.Cut(f["problems"], "): ")
		return &work.Stop{What: "the system's files are not the ones this release was made for", Why: files,
			Left: "the cache was not rebuilt and the system is as it was",
			Do:   []string{"Build the image again from this release, and start again."}}
	},
	"refused": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "the library cache cannot be rebuilt from these files", Why: strings.TrimSuffix(f["what"]+": "+f["why"], ": "),
			Left: "the cache was not rebuilt and the system is as it was", Do: []string{again}}
	},
	"rebuild-failed": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "the library cache could not be rebuilt", Why: f["line"],
			Left: "the half-made cache was removed; the log is " + f["log"], Do: []string{again}}
	},
	"result-differs": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "the rebuilt library cache is not the one this release expects", Why: "the file " + filepath.Base(f["file"]) + " differs",
			Left: "it is not used and the system is as it was", Do: []string{again}}
	},
}

// Layer is the rebuild as it is today: PYTHON, with the checksum the release names for it, runs the layer of the
// checkout or release tree TOP. WANT is the release's sha256 of each file of the family, by its name.
func Layer(python, sha256, top string, want map[string]string) worker.Worker {
	w := worker.Worker{Path: python, SHA256: sha256, Args: []string{"-I", "-B", filepath.Join(top, "src", "worker", "cache-rebuild", "cache-rebuild")},
		Phases: Phases, Stops: Stops, CheckShare: 0.014, Want: map[string]string{}}
	for name, sum := range want {
		w.Want["family/"+name] = sum
	}
	return w
}
