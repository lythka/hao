// Package patch applies hao's patches: from the exact files a patch was made for it makes the exact file that was meant,
// or nothing. It knows no recipes, screens or disks. A pack is read as hostile: root uses what comes out of it.
//
// A pack is one file:
//
//	"haopack\n"                  8 bytes
//	format version               4 bytes, big endian
//	length of the index          4 bytes, big endian
//	index                        JSON in one fixed spelling, entries sorted by recipe, path and input
//	bodies                       in the order of the index, with no gap, to the end of the file
//
// A body is a deflate stream of operations and has its own sha256 in the index.
package patch

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// Magic begins every pack; Version is the one format this program reads.
const (
	Magic   = "haopack\n"
	Version = 1
)

// The most a pack may ask for. Nothing is allocated or looped over from a number that was not held against these.
const (
	HeaderSize = 16
	MaxIndex   = 32 << 20 // bytes of index
	MaxEntries = 1 << 16
	MaxSources = 64
	MaxGroups  = 1 << 16
	MaxSize    = 1 << 46 // bytes of a source or an output
	MaxDoc     = 64 << 20
	MaxName    = 1024
	MaxReason  = 4096
)

// The kinds of patch.
const (
	KindFile   = "file"   // the output is one whole source
	KindBytes  = "bytes"  // places of the input changed; nothing moves backwards
	KindSplice = "splice" // pieces of any number of sources, and bytes of the patch
	KindDoc    = "doc"    // changes by key, line or entry
	KindLate   = "late"   // a named function of the program, for input that exists only during the build
)

// What the inserted bytes of a patch are.
const (
	Ours    = "ours"    // written by hao: code, data, signatures, header fields
	Derived = "derived" // the source's own code in a changed form
)

// Where a pack may be used.
const (
	ScopeRelease = "release" // a file of a signed release: no patch whose inserted bytes are Derived
	ScopeLocal   = "local"   // made and used on one Mac, or in tests
)

// InputName is the source that is the file a patch replaces: the file that is at the entry's path when the patch is
// applied. Every other source has a name the maker chose and the caller's Source knows; a name is a plain relative
// path and this package gives it no meaning. The maker's tools use "kit/..." for a file of hao's release kit,
// "system/..." for another file of the system being built as it is at that moment, and "layer/KIND/..." for a file of
// a layer (apple, tahoe, oclp, ventura) as it was before any recipe.
const InputName = "input"

// Index is what a pack says about itself.
type Index struct {
	Scope    string   `json:"scope"`
	Features []string `json:"features,omitempty"`
	Patches  []Entry  `json:"patches"`
}

// knownFeatures lists optional pack index features supported by this version of hao.
// Any pack listing a feature outside this set is refused with a clear upgrade error.
var knownFeatures = map[string]bool{}

// Entry is one patch: for one recipe, one path and one exact input.
type Entry struct {
	Recipe   string      `json:"recipe"`
	Path     string      `json:"path"`
	Input    string      `json:"input"` // sha256 of the file it replaces; empty when there is none
	Kind     string      `json:"kind"`
	Sources  []SourceRef `json:"sources"`
	Output   Output      `json:"output"`
	Groups   []Group     `json:"groups"`
	Copied   int64       `json:"copied"`   // bytes of the output that come from sources
	Inserted int64       `json:"inserted"` // bytes of the output that come from the pack
	Holds    string      `json:"holds"`    // what the inserted bytes are: Ours or Derived
	HoldsWhy string      `json:"holds_why,omitempty"`
	Body     *Body       `json:"body,omitempty"`
	Late     *LateCall   `json:"late,omitempty"`
}

// SourceRef is a file a patch reads, by the name the caller's Source knows it by.
type SourceRef struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Output is the file a patch makes and how it is installed.
type Output struct {
	Size   int64    `json:"size"`
	SHA256 string   `json:"sha256"`
	Mode   string   `json:"mode"`
	Owner  string   `json:"owner"`
	Flags  []string `json:"flags"`
}

// Group is one reason and the pieces that are there for it.
type Group struct {
	ID       string `json:"id"`
	Reason   string `json:"reason"`
	Pieces   int64  `json:"pieces"`
	Copied   int64  `json:"copied"`
	Inserted int64  `json:"inserted"`
}

// Body is where a patch's operations are in the pack.
type Body struct {
	Offset int64  `json:"offset"`
	Length int64  `json:"length"` // bytes in the pack
	SHA256 string `json:"sha256"` // of those bytes
	Size   int64  `json:"size"`   // bytes of operations once inflated
}

// Pack is an opened pack whose bytes and index were checked.
type Pack struct {
	r     io.ReaderAt
	size  int64
	index Index
}

// Patch is one entry of a pack, ready to apply.
type Patch struct {
	pack  *Pack
	entry Entry
	// Count, when set, is told of every byte that was hashed or written.
	Count func(n int64)
}

func refuse(what, why string) *work.Stop {
	return &work.Stop{What: what, Why: why, Left: "nothing was changed",
		Do: []string{"get the release again: this patch pack is not the one hao was made with"}}
}

var (
	reSHA    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reRecipe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	reID     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	reMode   = regexp.MustCompile(`^0[0-7]{3,4}$`)
	reOwner  = regexp.MustCompile(`^([a-z_][a-z0-9_]{0,31}|[0-9]{1,10}):([a-z_][a-z0-9_]{0,31}|[0-9]{1,10})$`)
)

// fileFlags are the flags a patch may ask for, as chflags names them.
var fileFlags = []string{"hidden", "restricted", "schg", "uchg"}

// PlainPath reports whether NAME is a relative path with no empty, "." or ".." part and no control character.
func PlainPath(name string) bool {
	if name == "" || len(name) > MaxName || !utf8.ValidString(name) || strings.ContainsRune(name, '\\') {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// Open checks that the SIZE bytes of R are the pack whose sha256 is WANT, and reads its index.
func Open(r io.ReaderAt, size int64, want string) (*Pack, error) {
	if !reSHA.MatchString(want) {
		return nil, refuse("the patch pack cannot be checked", "no sha256 was given for it")
	}
	if size < HeaderSize || size > MaxSize {
		return nil, refuse("the patch pack cannot be used", fmt.Sprintf("a pack of %d bytes is not a pack", size))
	}
	// A pack is tens of megabytes: hashing it is not a wait a person can stop.
	got, err := work.HashAt(context.Background(), r, 0, size, nil)
	if err != nil {
		return nil, err
	}
	if got != want {
		return nil, refuse("the patch pack cannot be used", fmt.Sprintf("its sha256 is %s, not %s", got, want))
	}
	return parse(r, size)
}

// OpenUnchecked reads a pack's header and index without checking a whole-file sha256. For developer tools reading a
// local pack that has no release checksum; a release installation uses Open.
func OpenUnchecked(r io.ReaderAt, size int64) (*Pack, error) {
	if size < HeaderSize || size > MaxSize {
		return nil, refuse("the patch pack cannot be used", fmt.Sprintf("a pack of %d bytes is not a pack", size))
	}
	return parse(r, size)
}

// parse reads the header and the index. The fuzz tests begin here.
func parse(r io.ReaderAt, size int64) (*Pack, error) {
	bad := func(format string, a ...any) (*Pack, error) {
		return nil, refuse("the patch pack cannot be used", fmt.Sprintf(format, a...))
	}
	if size < HeaderSize {
		return bad("it is shorter than its header")
	}
	var head [HeaderSize]byte
	if _, err := r.ReadAt(head[:], 0); err != nil {
		return bad("its header cannot be read: %v", err)
	}
	if string(head[:8]) != Magic {
		return bad("it does not begin as a patch pack does")
	}
	if v := binary.BigEndian.Uint32(head[8:]); v != Version {
		return bad("it has format %d and this hao reads format %d", v, Version)
	}
	n := int64(binary.BigEndian.Uint32(head[12:]))
	if n < 2 || n > MaxIndex || n > size-HeaderSize {
		return bad("its index of %d bytes does not fit", n)
	}
	raw := make([]byte, n)
	if _, err := r.ReadAt(raw, HeaderSize); err != nil {
		return bad("its index cannot be read: %v", err)
	}
	var index Index
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&index); err != nil {
		return bad("its index is not understood: %v", err)
	}
	if err := index.check(HeaderSize+n, size); err != nil {
		return bad("%v", err)
	}
	// One spelling only: this also refuses a key given twice, other number forms and anything after the index.
	again, err := MarshalIndex(index)
	if err != nil || !bytes.Equal(again, raw) {
		return bad("its index is not written the one way a pack's index is")
	}
	return &Pack{r: r, size: size, index: index}, nil
}

// MarshalIndex is the one spelling of an index.
func MarshalIndex(index Index) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(index); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Less is the order of entries in an index.
func Less(a, b Entry) bool {
	if a.Recipe != b.Recipe {
		return a.Recipe < b.Recipe
	}
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	return a.Input < b.Input
}

// check holds every entry against the rules; bodies must fill START to END in order.
func (x *Index) check(start, end int64) error {
	if x.Scope != ScopeRelease && x.Scope != ScopeLocal {
		return fmt.Errorf("its scope %.20q is not one hao knows", x.Scope)
	}
	if len(x.Features) > 64 {
		return fmt.Errorf("it lists more than 64 features")
	}
	for i, feat := range x.Features {
		if !reID.MatchString(feat) {
			return fmt.Errorf("feature %.30q is not a plain feature name", feat)
		}
		if i > 0 && x.Features[i-1] >= feat {
			return fmt.Errorf("features are out of order or repeated at %.30q", feat)
		}
		if !knownFeatures[feat] {
			return fmt.Errorf("this patch pack requires hao feature %q, which this version does not support", feat)
		}
	}
	if x.Patches == nil || len(x.Patches) > MaxEntries {
		return fmt.Errorf("it has no list of patches, or more than %d", MaxEntries)
	}
	at := start
	for i := range x.Patches {
		e := &x.Patches[i]
		if i > 0 && !Less(x.Patches[i-1], *e) {
			return fmt.Errorf("patch %d is out of order or there twice", i)
		}
		if err := e.Check(); err != nil {
			return fmt.Errorf("patch %d (%.60q of %.40q): %w", i, e.Path, e.Recipe, err)
		}
		if x.Scope == ScopeRelease && e.Holds == Derived {
			return fmt.Errorf("patch %d (%.60q) holds a source's code in changed form, which a release may not carry", i, e.Path)
		}
		if e.Body != nil {
			if e.Body.Offset != at || e.Body.Length > end-at {
				return fmt.Errorf("patch %d: its operations are not where the ones before end", i)
			}
			at += e.Body.Length
		}
	}
	if at != end {
		return fmt.Errorf("%d bytes at its end belong to no patch", end-at)
	}
	return nil
}

// Check holds one entry against the rules that need nothing but the entry. The maker uses it too.
func (e *Entry) Check() error {
	switch {
	case !reRecipe.MatchString(e.Recipe):
		return fmt.Errorf("its recipe name is not a plain name")
	case !PlainPath(e.Path):
		return fmt.Errorf("its path is not a plain relative path")
	case e.Input != "" && !reSHA.MatchString(e.Input):
		return fmt.Errorf("its input is not a sha256")
	case e.Sources == nil || len(e.Sources) > MaxSources:
		return fmt.Errorf("it has no list of sources, or more than %d", MaxSources)
	case e.Groups == nil || len(e.Groups) == 0 || len(e.Groups) > MaxGroups:
		return fmt.Errorf("it needs between 1 and %d reasons", MaxGroups)
	case e.Holds != Ours && e.Holds != Derived:
		return fmt.Errorf("it does not say what its inserted bytes are")
	case len(e.HoldsWhy) > MaxReason || !utf8.ValidString(e.HoldsWhy):
		return fmt.Errorf("its account of the inserted bytes is too long")
	case e.Holds == Derived && strings.TrimSpace(e.HoldsWhy) == "":
		return fmt.Errorf("it holds a source's code in changed form and does not say why")
	}
	input := false
	for i, s := range e.Sources {
		if !PlainPath(s.Name) || s.Size < 0 || s.Size > MaxSize || !reSHA.MatchString(s.SHA256) {
			return fmt.Errorf("source %d is not a plain name with a size and a sha256", i)
		}
		for _, t := range e.Sources[:i] {
			if t.Name == s.Name {
				return fmt.Errorf("source %.40q is there twice", s.Name)
			}
		}
		if s.Name == InputName {
			input = true
			if s.SHA256 != e.Input {
				return fmt.Errorf("the input it reads is not the input it is for")
			}
		}
	}
	o := e.Output
	if o.Size < 0 || o.Size > MaxSize || !reMode.MatchString(o.Mode) || !reOwner.MatchString(o.Owner) || o.Flags == nil {
		return fmt.Errorf("its output needs a size, a mode, an owner and a list of flags")
	}
	for i, f := range o.Flags {
		if !slices.Contains(fileFlags, f) || (i > 0 && o.Flags[i-1] >= f) {
			return fmt.Errorf("its flags are not known flags in order")
		}
	}
	var pieces, copied, inserted int64
	seen := make(map[string]bool, len(e.Groups))
	for i, g := range e.Groups {
		if !reID.MatchString(g.ID) || strings.TrimSpace(g.Reason) == "" || len(g.Reason) > MaxReason || !utf8.ValidString(g.Reason) {
			return fmt.Errorf("reason %d needs a plain name and a text", i)
		}
		if seen[g.ID] {
			return fmt.Errorf("reason %.40q is there twice", g.ID)
		}
		seen[g.ID] = true
		if g.Pieces < 0 || g.Copied < 0 || g.Inserted < 0 || g.Pieces > MaxSize || g.Copied > MaxSize || g.Inserted > MaxSize {
			return fmt.Errorf("reason %.40q has counts that cannot be", g.ID)
		}
		pieces, copied, inserted = pieces+g.Pieces, copied+g.Copied, inserted+g.Inserted
	}
	if copied != e.Copied || inserted != e.Inserted || e.Copied < 0 || e.Inserted < 0 {
		return fmt.Errorf("its reasons do not add up to its copied and inserted bytes")
	}
	late := e.Kind == KindLate
	body := e.Kind == KindBytes || e.Kind == KindSplice || e.Kind == KindDoc
	if late != (e.Late != nil) || body != (e.Body != nil) {
		return fmt.Errorf("a %.10q patch has the wrong parts", e.Kind)
	}
	if !late && !reSHA.MatchString(o.SHA256) {
		return fmt.Errorf("its output has no sha256")
	}
	if b := e.Body; b != nil {
		if b.Offset < HeaderSize || b.Length < 1 || b.Size < 1 || b.Length > MaxSize || b.Size > MaxSize || !reSHA.MatchString(b.SHA256) {
			return fmt.Errorf("its operations have no place, size or sha256")
		}
	}
	whole := copied+inserted == o.Size
	switch e.Kind {
	case KindFile:
		if len(e.Sources) != 1 || e.Sources[0].Size != o.Size || e.Sources[0].SHA256 != o.SHA256 || inserted != 0 || !whole ||
			len(e.Groups) != 1 || pieces != 1 || e.Sources[0].Name == InputName {
			return fmt.Errorf("a file patch is one whole source that is not its input")
		}
	case KindBytes:
		if len(e.Sources) != 1 || !input || !whole {
			return fmt.Errorf("a bytes patch reads its input and nothing else, and accounts for every byte")
		}
	case KindSplice:
		// A splice may replace a file it does not read (a library cut out of a cache): its input then only says
		// which file it follows.
		if len(e.Sources) == 0 || !whole {
			return fmt.Errorf("a splice reads at least one source and accounts for every byte")
		}
	case KindDoc:
		if len(e.Sources) != 1 || !input || copied != 0 || inserted != 0 || e.Sources[0].Size > MaxDoc || o.Size > MaxDoc || e.Body == nil || e.Body.Size > MaxDoc {
			return fmt.Errorf("a doc patch reads its input, of at most %d bytes, and counts changes, not bytes", MaxDoc)
		}
	case KindLate:
		if len(e.Sources) != 0 || o.Size != 0 || o.SHA256 != "" || copied != 0 || inserted != 0 || pieces != 0 || len(e.Groups) != 1 {
			return fmt.Errorf("a late patch has no sources and no sizes: its function says what it reads")
		}
		if err := e.Late.Check(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("its kind %.20q is not one hao knows", e.Kind)
	}
	return nil
}

// Index is a copy of what the pack says about itself.
func (p *Pack) Index() Index {
	out := Index{Scope: p.index.Scope, Patches: make([]Entry, len(p.index.Patches))}
	for i, e := range p.index.Patches {
		out.Patches[i] = e.clone()
	}
	return out
}

func (e Entry) clone() Entry {
	e.Sources = slices.Clone(e.Sources)
	e.Groups = slices.Clone(e.Groups)
	e.Output.Flags = slices.Clone(e.Output.Flags)
	if e.Body != nil {
		b := *e.Body
		e.Body = &b
	}
	if e.Late != nil {
		l := e.Late.clone()
		e.Late = &l
	}
	return e
}

// Find is the patch of RECIPE for PATH, made for the file whose sha256 is INPUT (empty: for no file).
func (p *Pack) Find(recipe, path, input string) (*Patch, error) {
	want := Entry{Recipe: recipe, Path: path, Input: input}
	list := p.index.Patches
	i := sort.Search(len(list), func(i int) bool { return !Less(list[i], want) })
	if i == len(list) || list[i].Recipe != recipe || list[i].Path != path || list[i].Input != input {
		for _, e := range list {
			if e.Recipe == recipe && e.Path == path {
				return nil, &work.Stop{What: fmt.Sprintf("%s cannot be changed", path),
					Why:  fmt.Sprintf("%s has a patch for another form of this file, not for the one here (sha256 %.16s…)", recipe, input),
					Left: "nothing was changed", Do: []string{"use the macOS and the hao release that belong together"}}
			}
		}
		return nil, &work.Stop{What: fmt.Sprintf("%s cannot be changed", path),
			Why: fmt.Sprintf("the patch pack has nothing of %s for it", recipe), Left: "nothing was changed"}
	}
	return &Patch{pack: p, entry: list[i]}, nil
}

// Entry is a copy of what the pack says about this patch.
func (p *Patch) Entry() Entry { return p.entry.clone() }
