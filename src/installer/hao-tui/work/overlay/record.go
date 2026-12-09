package overlay

import (
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// Record is what one recipe's turn did: golden-overlays.py's --record file.
type Record struct {
	Recipe  string
	Files   []FileRecord
	Folders []string // the declared folders that got their attributes, then every folder made, by volume
	Links   []LinkRecord
}

// FileRecord is one installed file. NotSet names what this run could not set: "uid", "gid" and "flags" without root,
// "mode", "owner" and "flags" on the EFI partition.
type FileRecord struct {
	Path, Volume string
	Before       *string // the sha256 of the file that was there; nil: none was
	After        string
	NotSet       []string
}

// LinkRecord is one link that was made.
type LinkRecord struct {
	Path, Volume, Target string
	NotSet               []string
}

func list(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

// JSON is the record as golden-overlays.py writes it: json.dumps(record, indent=1) and a newline.
func (r *Record) JSON() []byte {
	files := []any{}
	for _, f := range r.Files {
		var before any
		if f.Before != nil {
			before = *f.Before
		}
		files = append(files, pyjson.New().Set("path", f.Path).Set("volume", f.Volume).Set("before", before).
			Set("after", f.After).Set("not_set", list(f.NotSet)))
	}
	links := []any{}
	for _, l := range r.Links {
		links = append(links, pyjson.New().Set("path", l.Path).Set("volume", l.Volume).Set("target", l.Target).
			Set("not_set", list(l.NotSet)))
	}
	return append(pyjson.Dumps(pyjson.New().Set("recipe", r.Recipe).Set("files", files).Set("warnings", []any{}).
		Set("folders", list(r.Folders)).Set("links", links), 1, false), '\n')
}
