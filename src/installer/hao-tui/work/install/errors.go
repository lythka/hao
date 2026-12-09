// Package install implements `hao install` in Go: stick integrity verification before erase, target/profile resolution
// and proof gate, internal/external disk safety, direct assembly onto disk via work/assemble, --build-on-drive via
// work/assemble + work/bundle, --from-bundle via ssdinstall, and target finishing via assemble.Finisher.
package install

import (
	"errors"
	"regexp"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Exit codes matching docs/commands.md and tools/hao/src/frontdoor.py.
const (
	ExitOK        = 0 // done
	ExitFailed    = 1 // stopped safely
	ExitUsage     = 2 // command line is wrong
	ExitDisk      = 3 // not enough space, or wrong drive
	ExitIntegrity = 4 // file did not match its sha256
	ExitRefused   = 5 // wrong Mac or place, or needs root / SIP / AMFI
)

// ExitError carries an explicit exit code alongside user-facing stop context.
type ExitError struct {
	Code int
	What string
	Why  string
	Left string
	Do   []string
	Err  error
}

func (e *ExitError) Error() string {
	if e.Why != "" {
		return e.What + ": " + e.Why
	}
	return e.What
}

func (e *ExitError) Unwrap() error { return e.Err }

func stopErr(code int, what, why, left string, do ...string) *ExitError {
	return &ExitError{Code: code, What: what, Why: why, Left: left, Do: do}
}

var (
	reCodeDisk = regexp.MustCompile(`(?i)disk space|not enough space|space on this Mac|may not be erased|was not erased|too small|not big enough|no USB (?:stick|drive)|no disk named|not a whole disk|wrong (?:drive|disk)`)
	reCodeHash = regexp.MustCompile(`(?i)sha256|does not match|did not match|damaged|verification|checksum|corrupt`)
	reCodeRef  = regexp.MustCompile(`(?i)administrator|needs root|not running as root|cannot build onto a disk|has no target|not supported|runs from|System Integrity Protection|AMFI|not a Mac hao has proven|generic image|blank image|cannot finish this image`)
)

// CodeOf classifies ERR into one of hao's documented exit codes (0, 1, 2, 3, 4, 5).
func CodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var xe *ExitError
	if errors.As(err, &xe) && xe.Code != 0 {
		return xe.Code
	}
	var st *work.Stop
	text := err.Error()
	if errors.As(err, &st) {
		if st.What == "not confirmed" {
			return ExitFailed
		}
		parts := []string{st.What, st.Why}
		if st.Err != nil {
			parts = append(parts, st.Err.Error())
		}
		text = strings.Join(parts, " ")
	}
	switch {
	case reCodeDisk.MatchString(text):
		return ExitDisk
	case reCodeHash.MatchString(text):
		return ExitIntegrity
	case reCodeRef.MatchString(text):
		return ExitRefused
	default:
		return ExitFailed
	}
}
