// Package shaderrepair is the app's side of hao's shader-repair worker (src/workers/shader-repair, row shader_repair): the
// program a release carries, what it is asked, and the words for its phase and its stops. work/metallib and
// work/livetext run it.
package shaderrepair

import (
	"fmt"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/place"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/worker"
)

// Row is the worker's row: the program itself, its sha256 the row's.
const Row = "shader_repair"

// Library is one library the worker repairs.
type Library struct {
	Source  string `json:"source"`  // the library, absolute
	Path    string `json:"path"`    // where its repair goes, below the worker's folder
	Profile string `json:"profile"` // "golden-gate" (the frameworks), "hello" (Setup Assistant) or "legacy-sync" (Live Text)
}

// Request is what the worker is asked: its libraries, repaired in this order.
type Request struct {
	Libraries []Library `json:"libraries"`
	Threads   int       `json:"threads,omitempty"` // modules repaired at once, 1 to 16; 0: the worker's own 4
}

// Phases are the worker's phases in the app's words.
var Phases = []worker.Phase{{ID: "repair", Doing: "rewriting shaders for the HD 4000", Unit: "functions"}}

// Stops are the words for the worker's own stops. The System image is the one a release names, so a library the worker
// refuses is a fault of the release.
var Stops = map[string]func(facts map[string]string) *work.Stop{
	"input-differs": func(f map[string]string) *work.Stop {
		why := f["library"] + ": " + f["reason"]
		if f["function"] != "" {
			why += " in " + f["function"]
		}
		return &work.Stop{What: "a Metal library of macOS 27 is not one hao can repair", Why: why, Left: "nothing was put in place",
			Do: []string{"Send a report: it is a fault in this release of hao."}}
	},
	"worker-failed": func(map[string]string) *work.Stop {
		return &work.Stop{What: "the repair of the Metal libraries went wrong", Left: "nothing was put in place",
			Do: []string{"Start again. If it happens again, send a report: it is a fault in hao."}}
	},
}

// New is the worker of TREE's row Row, with its words. A caller sets Want for what it must make.
func New(tree *place.Tree) (worker.Worker, error) {
	r, ok := tree.Find(Row)
	if !ok || len(r.SHA256) != 64 {
		return worker.Worker{}, fmt.Errorf("hao's files have no checksum for %s", Row)
	}
	return worker.Worker{Path: r.Path, SHA256: r.SHA256, Phases: Phases, Stops: Stops}, nil
}
