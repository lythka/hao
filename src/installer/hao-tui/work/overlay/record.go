package overlay

import (
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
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
		files = append(files, pyjson.Object{{Key: "path", Value: f.Path}, {Key: "volume", Value: f.Volume}, {Key: "before", Value: before},
			{Key: "after", Value: f.After}, {Key: "not_set", Value: list(f.NotSet)}})
	}
	links := []any{}
	for _, l := range r.Links {
		links = append(links, pyjson.Object{{Key: "path", Value: l.Path}, {Key: "volume", Value: l.Volume}, {Key: "target", Value: l.Target},
			{Key: "not_set", Value: list(l.NotSet)}})
	}
	out, err := pyjson.Dumps(pyjson.Object{{Key: "recipe", Value: r.Recipe}, {Key: "files", Value: files}, {Key: "warnings", Value: []any{}},
		{Key: "folders", Value: list(r.Folders)}, {Key: "links", Value: links}}, false)
	if err != nil {
		panic("a fault in hao: " + err.Error())
	}
	return out
}
