package dsc

import (
	"bytes"
	"encoding/json"
	"sort"
)

// Stats counts what a cut did. The keys keep the order in which they first came up, as the Python tool's record has
// them.
type Stats struct {
	keys   []string
	values map[string]any
}

func (s *Stats) set(key string, v any) {
	if s.values == nil {
		s.values = map[string]any{}
	}
	if _, ok := s.values[key]; !ok {
		s.keys = append(s.keys, key)
	}
	s.values[key] = v
}

func (s *Stats) note(key string, n int) {
	have, _ := s.values[key].(int)
	s.set(key, have+n)
}

// Get is the value of KEY: an int, a string, or a list or map of them.
func (s *Stats) Get(key string) (any, bool) {
	v, ok := s.values[key]
	return v, ok
}

// Int is the count KEY, 0 when there is none.
func (s *Stats) Int(key string) int {
	n, _ := s.values[key].(int)
	return n
}

// Keys are the keys in the order they came up.
func (s *Stats) Keys() []string { return append([]string(nil), s.keys...) }

func (s *Stats) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range s.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := marshal(k)
		if err != nil {
			return nil, err
		}
		value, err := marshal(s.values[k])
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// ordered is a map written in the order of its keys as they were added.
type ordered struct {
	keys   []string
	values map[string]any
}

func (o ordered) MarshalJSON() ([]byte, error) {
	return (&Stats{o.keys, o.values}).MarshalJSON()
}

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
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
	raw, err := marshal(r)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "          "[:indent]); err != nil {
		return nil, err
	}
	b.WriteByte('\n')
	return ASCII(b.Bytes()), nil
}

// ASCII writes JSON text the way Python does by default: every character outside ASCII as \uXXXX.
func ASCII(text []byte) []byte {
	var out bytes.Buffer
	for _, r := range string(text) {
		switch {
		case r < 0x80:
			out.WriteByte(byte(r))
		case r > 0xffff:
			r -= 0x10000
			out.WriteString(escape(0xd800+(r>>10)) + escape(0xdc00+(r&0x3ff)))
		default:
			out.WriteString(escape(r))
		}
	}
	return out.Bytes()
}

func escape(r rune) string {
	const hex = "0123456789abcdef"
	return string([]byte{'\\', 'u', hex[r>>12&15], hex[r>>8&15], hex[r>>4&15], hex[r&15]})
}
