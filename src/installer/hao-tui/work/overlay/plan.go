// Package overlay puts a recipe's prepared files onto the macOS being built: the files, folders and links of the
// recipe's step of the install plan (work/recipe's Tree.InstallPlan), from the staged files, onto the System, Data and
// EFI volumes. It is pipeline/stages/golden-overlays.py with the file writing of tools/hao/src/livepatch.py.
//
// The plan and the staged files are read by root, so nothing in them is used before it is checked: every path stays
// inside its volume and is reached name by name without following a link, every mode, owner, flag and attribute is one
// this package knows, and every staged file has the plan's sha256 before the first byte of the recipe is written.
//
// A file is made beside its place under another name, read back, given its attributes and then renamed over what is
// there: at any moment the place holds the old file or the new one.
package overlay

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/vol"
)

// The volumes a plan may name.
const (
	System = "system"
	Data   = "data"
	ESP    = "esp"
)

// Meta is what a file, folder or link is given: any of it may be missing in the plan.
type Meta struct {
	Mode     string // octal, "" for the default of its kind
	Owner    string // "user:group" by name or number, "" for root:wheel
	Flags    uint32 // chflags bits
	Compress bool   // stored compressed (the plan's flag "compressed")
	Xattrs   []Xattr
	Mtime    *unix2 // nil: not dated
}

// Xattr is one extended attribute.
type Xattr struct {
	Name  string
	Value []byte
}

// unix2 is a time in seconds and nanoseconds since 1970.
type unix2 struct{ Sec, Nsec int64 }

// Base is the file that has to be there before a file of the plan replaces it.
type Base struct {
	Path, SHA256 string
	Edited       bool // the new file is an edit of it; else it replaces it whole
}

// File is one staged file (or direct patches.haop entry when PatchRecipes is non-empty) and where it goes.
type File struct {
	Path, Volume, SHA256 string
	Meta
	Base         *Base
	PatchRecipes []string // non-empty: apply these recipe entries in order from Installer.Pack onto Base

	from *Volume // per-file source folder (ApplyOverlays); nil uses Installer.Files
}

// FromPack reports whether F is applied directly from patches.haop rather than copied from staged overlay-files.
func (f File) FromPack() bool { return len(f.PatchRecipes) > 0 }

// Dir is a folder of a step's "dirs": made when it is missing.
type Dir struct {
	Path, Volume string // Volume "" or "esp": only the attributes of a folder made above a file
	Meta
	Set bool // an archive's folder: its date is set even when it was there
}

// Link is a symbolic link an unpacked archive holds.
type Link struct {
	Path, Volume, Target string
	Meta
}

// Precondition is a path that has to be there, or must not be, at the recipe's turn.
type Precondition struct {
	Path, Volume, Why string
	Present           bool
}

// Step is one recipe of the plan.
type Step struct {
	Name, Stage, Mode string
	Files             []File
	Dirs              []Dir // in the order of their paths
	Folders           []string
	Links             []Link
	Preconditions     []Precondition
	Then              bool // its target step runs after its files
	dirs              map[string]*Dir
	strictLinks       bool // livepatch.py: refuse replacing a regular file with a link, skip already-matching links
}

// Plan is a checked install plan.
type Plan struct {
	Steps  []Step
	byName map[string]*Step
}

// Step is NAME's step; nil when the plan has none.
func (p *Plan) Step(name string) *Step {
	if p.byName != nil {
		return p.byName[name]
	}
	for i := range p.Steps {
		if p.Steps[i].Name == name {
			return &p.Steps[i]
		}
	}
	return nil
}

// maxPlan is more than any plan: the release sets' plans are about 3 MB.
const maxPlan = 256 << 20

// ReadPlan reads and checks the plan file NAME, which has to be a plain file.
func ReadPlan(name string) (*Plan, error) {
	f, err := os.OpenFile(name, os.O_RDONLY|unixNoFollow, 0)
	if err != nil {
		return nil, badPlan(err)
	}
	defer f.Close()
	data, err := vol.ReadAll(f, maxPlan)
	if err != nil {
		return nil, badPlan(err)
	}
	return ParsePlan(data)
}

func badPlan(err error) error {
	var s *work.Stop
	if errors.As(err, &s) {
		return err
	}
	return &work.Stop{What: "the install plan cannot be used", Why: err.Error(), Left: "nothing was written", Err: err,
		Do: []string{"make the installation files again"}}
}

// ParsePlan checks a plan as overlay-plan.json holds it.
func ParsePlan(data []byte) (*Plan, error) {
	p, err := parsePlan(data)
	if err != nil {
		return nil, badPlan(err)
	}
	return p, nil
}

func parsePlan(data []byte) (*Plan, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8 text")
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("it is not JSON: %w", err)
	}
	top, ok := v.(*pyjson.Object)
	if !ok {
		return nil, errors.New("it is not an object")
	}
	if n, _ := top.Get("format").(json.Number); n.String() != "1" {
		return nil, errors.New("it is not format 1")
	}
	steps, ok := top.Get("steps").([]any)
	if !ok {
		return nil, errors.New("it has no steps")
	}
	p := &Plan{byName: map[string]*Step{}}
	for i, raw := range steps {
		o, ok := raw.(*pyjson.Object)
		if !ok {
			return nil, fmt.Errorf("step %d is not an object", i)
		}
		s, err := parseStep(o)
		if err != nil {
			return nil, fmt.Errorf("step %d (%s): %w", i, s.Name, err)
		}
		if slices.ContainsFunc(p.Steps, func(o Step) bool { return o.Name == s.Name }) {
			return nil, fmt.Errorf("the recipe %s is in it twice", s.Name)
		}
		p.Steps = append(p.Steps, s)
	}
	for i := range p.Steps {
		p.byName[p.Steps[i].Name] = &p.Steps[i]
	}
	return p, nil
}

// text is the string at KEY; a missing key or null is "".
func text(o *pyjson.Object, key string) (string, error) {
	switch v := o.Get(key).(type) {
	case nil:
		return "", nil
	case string:
		if strings.ContainsRune(v, 0) {
			return "", fmt.Errorf("%s holds a NUL", key)
		}
		return v, nil
	}
	return "", fmt.Errorf("%s is not text", key)
}

// truthy is Python's bool() of a JSON value.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	case *pyjson.Object:
		return v.Len() > 0
	}
	return true
}

// ErrBadPath reports an overlay path that is empty, absolute, non-canonical or leaves its volume.
var ErrBadPath = errors.New("bad overlay path")

type badPathError string

func (e badPathError) Error() string        { return string(e) }
func (e badPathError) Is(target error) bool { return target == ErrBadPath }

// CheckPath refuses a path that is not a plain relative one: it names something below the volume's top folder in one
// way only. Python accepted "a//b" and "a/./b" as other spellings of a/b; no plan hao makes has them.
func CheckPath(p string) error {
	switch {
	case p == "":
		return badPathError("an empty path")
	case !utf8.ValidString(p) || strings.ContainsRune(p, 0):
		return badPathError(fmt.Sprintf("the path %q is no text", p))
	case strings.HasPrefix(p, "/"):
		return badPathError(fmt.Sprintf("the path %s is absolute", p))
	}
	for _, part := range strings.Split(p, "/") {
		switch {
		case part == "" || part == ".":
			return badPathError(fmt.Sprintf("the path %s is not in its plain form", p))
		case part == "..":
			return badPathError(fmt.Sprintf("the path %s leaves the volume", p))
		case len(part) > 255:
			return badPathError(fmt.Sprintf("the path %s has a name longer than 255 bytes", p))
		}
	}
	return nil
}

func volumeOf(o *pyjson.Object, allowed ...string) (string, error) {
	v, err := text(o, "volume")
	if err != nil {
		return "", err
	}
	if !slices.Contains(allowed, v) {
		if v == "" {
			return "", errors.New("it names no volume")
		}
		return "", fmt.Errorf("it names the volume %q", v)
	}
	return v, nil
}

var (
	modeText = regexp.MustCompile(`^[0-7]{1,4}$`)
	hashText = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// a user or group: a number, or a name as passwd and group hold them
	ownerText = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
)

// flagBits are the chflags names a plan may use (livepatch.py FLAG_BITS).
var flagBits = map[string]uint32{"restricted": 0x80000, "schg": 0x20000, "sunlnk": 0x100000, "uchg": 0x2, "hidden": 0x8000, "nodump": 0x1}

// systemFlags are the flags only root sets.
const systemFlags = 0xffff0000

func parseMeta(o *pyjson.Object) (Meta, error) {
	var m Meta
	var err error
	if m.Mode, err = text(o, "mode"); err != nil {
		return m, err
	}
	if m.Mode != "" && !modeText.MatchString(m.Mode) {
		return m, fmt.Errorf("the mode %q is not octal", m.Mode)
	}
	if m.Owner, err = text(o, "owner"); err != nil {
		return m, err
	}
	if m.Owner != "" {
		user, group, _ := strings.Cut(m.Owner, ":")
		if group == "" {
			group = user
		}
		if !ownerText.MatchString(user) || !ownerText.MatchString(group) {
			return m, fmt.Errorf("the owner %q is no user and group", m.Owner)
		}
	}
	switch flags := o.Get("flags").(type) {
	case nil:
	case []any:
		for _, f := range flags {
			name, _ := f.(string)
			bit, known := flagBits[name]
			switch {
			case name == "compressed":
				m.Compress = true
			case known:
				m.Flags |= bit
			default:
				return m, fmt.Errorf("the flag %q is not one hao sets", fmt.Sprint(f))
			}
		}
	default:
		return m, errors.New("flags is not a list")
	}
	switch attrs := o.Get("xattrs").(type) {
	case nil:
	case *pyjson.Object:
		for key, v := range attrs.All() {
			s, ok := v.(string)
			value, err := hex.DecodeString(s)
			if !ok || err != nil {
				return m, fmt.Errorf("the attribute %s is not hexadecimal", key)
			}
			if key == "" || strings.ContainsRune(key, 0) || len(key) > 127 {
				return m, fmt.Errorf("%q is no attribute name", key)
			}
			m.Xattrs = append(m.Xattrs, Xattr{key, value})
		}
		slices.SortFunc(m.Xattrs, func(a, b Xattr) int { return strings.Compare(a.Name, b.Name) })
	default:
		return m, errors.New("xattrs is not an object")
	}
	switch t := o.Get("mtime").(type) {
	case nil:
	case json.Number:
		if m.Mtime, err = seconds(t); err != nil {
			return m, err
		}
	default:
		return m, errors.New("mtime is not a number")
	}
	return m, nil
}

// seconds is a JSON number as a time: whole seconds, or with a fraction as Python's os.utime takes a float (rounded
// down to the nanosecond).
func seconds(n json.Number) (*unix2, error) {
	if i, err := strconv.ParseInt(n.String(), 10, 64); err == nil {
		return &unix2{Sec: i}, nil
	}
	f, err := n.Float64()
	if err != nil || math.IsNaN(f) || math.Abs(f) > 1<<52 {
		return nil, fmt.Errorf("the time %s is none", n)
	}
	sec := math.Floor(f)
	return &unix2{Sec: int64(sec), Nsec: min(int64(math.Floor((f-sec)*1e9)), 999999999)}, nil
}

func parseStep(o *pyjson.Object) (Step, error) {
	var s Step
	var err error
	if s.Name, err = text(o, "name"); err != nil || s.Name == "" {
		return s, errors.New("it has no name")
	}
	if strings.ContainsAny(s.Name, "/\\") || s.Name == "." || s.Name == ".." {
		return s, errors.New("its name is no recipe's")
	}
	s.Stage, _ = text(o, "stage")
	if s.Mode, err = text(o, "mode"); err != nil {
		return s, err
	}
	s.Then = truthy(o.Get("step"))
	if s.Mode != "overlay" { // its own step installs it: nothing here is for this package
		return s, nil
	}
	s.dirs = map[string]*Dir{}
	switch dirs := o.Get("dirs").(type) {
	case nil:
	case *pyjson.Object:
		for key, v := range dirs.All() {
			meta, ok := v.(*pyjson.Object)
			if !ok {
				return s, fmt.Errorf("the folder %s is not an object", key)
			}
			if err := CheckPath(key); err != nil {
				return s, err
			}
			dir := Dir{Path: key, Set: truthy(meta.Get("set"))}
			if dir.Volume, err = volumeOf(meta, "", System, Data, ESP); err != nil {
				return s, fmt.Errorf("the folder %s: %w", key, err)
			}
			if dir.Meta, err = parseMeta(meta); err != nil {
				return s, fmt.Errorf("the folder %s: %w", key, err)
			}
			if dir.Compress {
				return s, fmt.Errorf("the folder %s: a folder is not stored compressed", key)
			}
			if s.dirs[key] != nil {
				return s, fmt.Errorf("the folder %s is in it twice", key)
			}
			s.Dirs = append(s.Dirs, dir)
		}
	default:
		return s, errors.New("dirs is not an object")
	}
	slices.SortFunc(s.Dirs, func(a, b Dir) int { return strings.Compare(a.Path, b.Path) })
	for i := range s.Dirs {
		s.dirs[s.Dirs[i].Path] = &s.Dirs[i]
	}
	list := func(key string) ([]*pyjson.Object, error) {
		var out []*pyjson.Object
		switch l := o.Get(key).(type) {
		case nil:
		case []any:
			for _, x := range l {
				row, ok := x.(*pyjson.Object)
				if !ok {
					return nil, fmt.Errorf("an entry of %s is not an object", key)
				}
				out = append(out, row)
			}
		default:
			return nil, fmt.Errorf("%s is not a list", key)
		}
		return out, nil
	}
	rows, err := list("files")
	if err != nil {
		return s, err
	}
	seen := map[string]string{}
	once := func(p, what string) error {
		if had, ok := seen[p]; ok {
			return fmt.Errorf("%s is in it as a %s and as a %s", p, had, what)
		}
		seen[p] = what
		return nil
	}
	for _, row := range rows {
		f := File{}
		if f.Path, err = text(row, "path"); err != nil {
			return s, err
		}
		if err := CheckPath(f.Path); err != nil {
			return s, err
		}
		if err := once(f.Path, "file"); err != nil {
			return s, err
		}
		if s.dirs[f.Path] != nil {
			return s, fmt.Errorf("%s is in it as a file and as a folder", f.Path)
		}
		if f.Volume, err = volumeOf(row, System, Data, ESP); err != nil {
			return s, fmt.Errorf("%s: %w", f.Path, err)
		}
		if f.SHA256, _ = text(row, "sha256"); !hashText.MatchString(f.SHA256) {
			return s, fmt.Errorf("%s has no sha256", f.Path)
		}
		if f.Meta, err = parseMeta(row); err != nil {
			return s, fmt.Errorf("%s: %w", f.Path, err)
		}
		switch base := row.Get("base").(type) {
		case nil:
		case *pyjson.Object:
			if base.Len() == 0 { // Python: a base that is empty is none
				break
			}
			b := Base{Edited: truthy(base.Get("edited"))}
			if b.Path, err = text(base, "path"); err != nil {
				return s, err
			}
			if err := CheckPath(b.Path); err != nil {
				return s, fmt.Errorf("%s: the file it was made from: %w", f.Path, err)
			}
			if b.SHA256, _ = text(base, "sha256"); !hashText.MatchString(b.SHA256) {
				return s, fmt.Errorf("%s: the file it was made from has no sha256", f.Path)
			}
			f.Base = &b
		default:
			return s, fmt.Errorf("%s: base is not an object", f.Path)
		}
		switch pr := row.Get("patch_recipes").(type) {
		case nil:
		case []any:
			for _, x := range pr {
				rec, ok := x.(string)
				if !ok || rec == "" || strings.ContainsAny(rec, "/\\") {
					return s, fmt.Errorf("%s: invalid patch_recipes entry %q", f.Path, fmt.Sprint(x))
				}
				f.PatchRecipes = append(f.PatchRecipes, rec)
			}
			if len(f.PatchRecipes) > 0 && f.Base == nil {
				return s, fmt.Errorf("%s: patch_recipes requires a base file", f.Path)
			}
		default:
			return s, fmt.Errorf("%s: patch_recipes is not a list", f.Path)
		}
		s.Files = append(s.Files, f)
	}
	switch folders := o.Get("folders").(type) {
	case nil:
	case []any:
		for _, x := range folders {
			d, _ := x.(string)
			dir := s.dirs[d]
			if dir == nil {
				return s, fmt.Errorf("the folder %q is given its attributes, and dirs does not say which", fmt.Sprint(x))
			}
			if dir.Volume != System && dir.Volume != Data {
				return s, fmt.Errorf("the folder %s is given its attributes on no volume that has them", d)
			}
			s.Folders = append(s.Folders, d)
		}
	default:
		return s, errors.New("folders is not a list")
	}
	if rows, err = list("links"); err != nil {
		return s, err
	}
	for _, row := range rows {
		l := Link{}
		if l.Path, err = text(row, "path"); err != nil {
			return s, err
		}
		if err := CheckPath(l.Path); err != nil {
			return s, err
		}
		if err := once(l.Path, "link"); err != nil {
			return s, err
		}
		if s.dirs[l.Path] != nil {
			return s, fmt.Errorf("%s is in it as a link and as a folder", l.Path)
		}
		if l.Volume, err = volumeOf(row, System, Data); err != nil {
			return s, fmt.Errorf("the link %s: %w", l.Path, err)
		}
		if l.Target, err = text(row, "target"); err != nil || l.Target == "" || len(l.Target) > 1023 {
			return s, fmt.Errorf("the link %s points nowhere", l.Path)
		}
		if l.Meta, err = parseMeta(row); err != nil {
			return s, fmt.Errorf("the link %s: %w", l.Path, err)
		}
		s.Links = append(s.Links, l)
	}
	if rows, err = list("preconditions"); err != nil {
		return s, err
	}
	for _, row := range rows {
		c := Precondition{}
		if c.Path, err = text(row, "path"); err != nil {
			return s, err
		}
		if err := CheckPath(c.Path); err != nil {
			return s, err
		}
		present, ok := row.Get("present").(bool)
		if !ok {
			return s, fmt.Errorf("the precondition on %s does not say whether it is to be there", c.Path)
		}
		c.Present = present
		c.Why, _ = text(row, "why")
		if c.Volume, err = volumeOf(row, "", System, Data, ESP); err != nil {
			return s, fmt.Errorf("the precondition on %s: %w", c.Path, err)
		}
		if c.Volume == "" {
			c.Volume = System
		}
		s.Preconditions = append(s.Preconditions, c)
	}
	return s, nil
}
