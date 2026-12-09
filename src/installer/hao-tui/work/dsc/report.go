package dsc

import (
	"sort"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// Stats counts what a cut did. The keys keep the order in which they first came up, as the Python tool's record has
// them.
type Stats struct {
	obj *pyjson.Object
}

func (s *Stats) set(key string, v any) {
	if s.obj == nil {
		s.obj = pyjson.New()
	}
	s.obj.Set(key, v)
}

func (s *Stats) note(key string, n int) {
	have, _ := s.obj.Get(key).(int)
	s.set(key, have+n)
}

// Get is the value of KEY: an int, a string, or a list or map of them.
func (s *Stats) Get(key string) (any, bool) {
	if s == nil {
		return nil, false
	}
	return s.obj.Get(key), s.obj.Has(key)
}

// Int is the count KEY, 0 when there is none.
func (s *Stats) Int(key string) int {
	if s == nil {
		return 0
	}
	n, _ := s.obj.Get(key).(int)
	return n
}

// Keys are the keys in the order they came up.
func (s *Stats) Keys() []string {
	if s == nil {
		return nil
	}
	return s.obj.Keys()
}

func (s *Stats) MarshalJSON() ([]byte, error) {
	if s == nil || s.obj == nil {
		return []byte("{}"), nil
	}
	return s.obj.MarshalJSON()
}

// Dependency is a library the cut one loads.
type Dependency struct {
	Path     string `json:"path"`
	Weak     bool   `json:"weak"`
	Reexport bool   `json:"reexport"`
}

// CacheInfo names the cache a library was cut from.
type CacheInfo struct {
	Directory string   `json:"directory"`
	Arch      string   `json:"arch"`
	UUID      string   `json:"uuid"`
	Subcaches []string `json:"subcaches"`
}

// Report is the record of a cut, with the fields and their order of the Python tool's.
type Report struct {
	Image          string              `json:"image"`
	InstallName    string              `json:"install_name"`
	Stats          *Stats              `json:"stats"`
	Dependencies   []Dependency        `json:"dependencies"`
	Binds          map[string][]string `json:"binds"` // the symbols bound, by the dependency they come from
	Cache          CacheInfo           `json:"cache"`
	SHA256Unsigned string              `json:"sha256_unsigned"`
}

func (x *cut) report(sum string) *Report {
	r := &Report{Image: x.im.Path, InstallName: x.installName, Stats: x.stats, Dependencies: []Dependency{}, Binds: map[string][]string{},
		Cache: CacheInfo{Directory: x.c.dir, Arch: x.c.Arch, UUID: x.c.uuid(), Subcaches: append([]string{}, x.c.Subcaches...)}, SHA256Unsigned: sum}
	for _, d := range x.im.dylibs {
		r.Dependencies = append(r.Dependencies, Dependency{d.path, d.cmd == lcLoadWeakDylib, d.cmd == lcReexportDylib})
	}
	seen := map[[2]string]bool{}
	for _, f := range x.fixups {
		if !f.bind {
			continue
		}
		path := x.im.dylibs[f.ordinal-1].path
		if k := [2]string{path, f.name}; !seen[k] {
			seen[k] = true
			r.Binds[path] = append(r.Binds[path], f.name)
		}
	}
	for _, names := range r.Binds {
		sort.Strings(names)
	}
	return r
}

// JSON is the record as Python's json.dumps(record, indent=INDENT) writes it, with a line end: keys in the record's
// order, everything outside ASCII escaped.
func (r *Report) JSON(indent int) ([]byte, error) {
	return append(pyjson.Dumps(r, indent, false), '\n'), nil
}
