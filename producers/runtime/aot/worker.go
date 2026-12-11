package aot

import (
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/worker"
)

// HelperRequest is the JSON request accepted by the aot-worker external helper
// (producers/helpers/aot-worker/main.c).
type HelperRequest struct {
	Tool     string   `json:"tool"`
	LibDir   string   `json:"lib_dir"`
	CPU      string   `json:"cpu,omitempty"`
	Programs []string `json:"programs"`
	UUIDs    []string `json:"uuids"`
	Threads  int      `json:"threads,omitempty"`
}

// HelperPhases are the phases reported by aot-worker in the app's words.
var HelperPhases = []worker.Phase{
	{ID: "translate", Doing: "translating programs for Intel", Unit: "programs"},
}

// HelperStops are the words for aot-worker's own stop codes.
var HelperStops = map[string]func(facts map[string]string) *work.Stop{
	"rosetta-missing": func(map[string]string) *work.Stop {
		return &work.Stop{
			What: "the AOT caches cannot be made on this Mac",
			Why:  "x86_64 programs do not run here: on a Mac with Apple silicon, Rosetta is not installed",
			Left: "nothing was written",
			Do:   []string{"Install Rosetta (softwareupdate --install-rosetta --agree-to-license), then build again."},
		}
	},
	"generator-failed": func(f map[string]string) *work.Stop {
		why := "the System's hao --aot failed"
		if prog := f["program"]; prog != "" {
			why = "the System's hao --aot failed for " + prog
		}
		return &work.Stop{
			What: "the AOT caches could not be generated",
			Why:  why,
			Left: "partial caches were removed",
			Do:   []string{"Start again. If it happens again, send a report: it is a fault in hao."},
		}
	},
}

// Helper constructs a worker.Worker descriptor for the aot-worker helper at path with checksum sha256.
func Helper(path, sha256 string) worker.Worker {
	return worker.Worker{
		Path:       path,
		SHA256:     sha256,
		Phases:     HelperPhases,
		Stops:      HelperStops,
		CheckShare: 0.05,
	}
}
