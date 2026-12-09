package worker

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

const again = "Start again. If it happens again, send a report: it is a fault in hao."

// words are the app's words for the stops every worker shares and for what this package finds itself. A Worker's Stops
// may give others for any of them.
var words = map[string]func(facts map[string]string) *work.Stop{
	"bad-request": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "a part of hao was asked for something it does not understand",
			Why:  strings.TrimSpace(fmt.Sprintf("%s: %s", f["field"], f["problem"])),
			Left: "nothing was made", Do: []string{"Send a report: it is a fault in hao."}}
	},
	"cannot-write": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "a folder hao works in cannot be written to", Why: fmt.Sprintf("%s: %s", f["path"], f["reason"]),
			Left: "nothing was made", Do: []string{"Check that the folder can be written to, and start again."}}
	},
	"no-space": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "the disk is full", Why: "there was no room left for " + f["path"],
			Left: "what was half made was removed", Do: []string{"Free some space and start again."}}
	},
	"fault": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "a part of hao went wrong", Why: f["what"], Left: "what it made is not used", Do: []string{again}}
	},
	"not-this-release": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "a part of hao is not the one this release was made with", Why: "the file " + f["file"] + " differs",
			Left: "it was not used", Do: []string{"Run the install command again: it puts hao's files back in place."}}
	},
	"cannot-start": func(map[string]string) *work.Stop {
		return &work.Stop{What: "a part of hao could not start", Left: "nothing was made",
			Do: []string{"Run the install command again: it puts hao's files back in place."}}
	},
	"broke-the-contract": func(map[string]string) *work.Stop {
		return &work.Stop{What: "a part of hao did not do what it must, and was stopped", Left: "what it made is not used", Do: []string{again}}
	},
	"result-differs": func(f map[string]string) *work.Stop {
		return &work.Stop{What: "what was made is not what this release expects", Why: "the file " + f["file"] + " differs",
			Left: "it is not used", Do: []string{again}}
	},
}

// stop is the stop CODE in the app's words, with CAUSE behind it. A code nobody has words for is said plainly, and
// its facts go to the log.
func (w Worker) stop(rep *work.Report, code string, facts map[string]string, cause error) *work.Stop {
	var s *work.Stop
	for _, table := range []map[string]func(map[string]string) *work.Stop{w.Stops, words} {
		if say := table[code]; say != nil && s == nil {
			s = say(facts)
		}
	}
	if s == nil {
		s = &work.Stop{What: "a part of hao stopped", Why: "it gave a reason this version of hao has no words for: " + code,
			Left: "what it made is not used", Do: []string{again}}
	}
	var said []string
	for _, k := range slices.Sorted(maps.Keys(facts)) {
		said = append(said, k+"="+facts[k])
	}
	if cause != nil {
		said = append(said, cause.Error())
		if s.Err == nil {
			s.Err = cause
		}
		if s.Why == "" && code == "cannot-start" {
			s.Why = cause.Error()
		}
	}
	rep.Log(work.Error, strings.TrimSpace(code+": "+strings.Join(said, "; ")))
	return s
}
