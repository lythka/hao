package make

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// Spec is one file's declared change as people write it: format 1 (patches/NAME/edits) and format 2
// (patches/NAME/changes), which adds the kind, what the inserted bytes are and the results that were made.
type Spec struct {
	Format     int               `json:"format"`
	Path       string            `json:"path"`
	Kind       string            `json:"kind,omitempty"` // format 2: bytes, doc, splice, late
	Arch       string            `json:"arch,omitempty"`
	Origin     map[string]string `json:"origin"`
	AppliedBy  string            `json:"applied_by,omitempty"`
	WhenTarget string            `json:"when_target,omitempty"`
	Edits      []Edit            `json:"edits"`
	Sign       *Sign             `json:"sign"`
	Expect     map[string]string `json:"expect,omitempty"` // format 1: input sha256 -> output before signing

	// Format 2.
	Holds    string          `json:"holds,omitempty"`
	HoldsWhy string          `json:"holds_why,omitempty"`
	Late     *patch.LateCall `json:"late,omitempty"`
	Results  map[string]Made `json:"results,omitempty"` // input sha256 -> the file that was made, signature included
	Notes    []string        `json:"notes,omitempty"`   // what the converter could not carry over, in words
}

// Made is a result recorded in a format 2 file.
type Made struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"` // 0: not recorded
}

// Edit is one edit, in today's words.
type Edit struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // literal, matcher, op
	Reason   string `json:"reason"`
	Evidence string `json:"evidence,omitempty"`
	Asm      *struct {
		Before string `json:"before"`
		After  string `json:"after"`
	} `json:"asm,omitempty"`

	Find        string          `json:"find,omitempty"`
	Replace     string          `json:"replace,omitempty"`
	Mask        string          `json:"mask,omitempty"`
	ReplaceMask string          `json:"replace_mask,omitempty"`
	Count       *int            `json:"count,omitempty"`
	At          json.RawMessage `json:"at,omitempty"`
	Base        string          `json:"base,omitempty"`
	Limit       *int            `json:"limit,omitempty"`
	Section     string          `json:"section,omitempty"`

	Fn       string            `json:"fn,omitempty"`
	Resolved map[string][]Site `json:"resolved,omitempty"`

	Op         string            `json:"op,omitempty"`
	Args       json.RawMessage   `json:"args,omitempty"`
	ArgReasons map[string]string `json:"arg_reasons,omitempty"`
}

// Site is one place a matcher found.
type Site struct {
	At     json.RawMessage `json:"at"`
	Before string          `json:"before"`
	After  string          `json:"after"`
	Reason string          `json:"reason,omitempty"`
}

// Sign says how the changed file is signed.
type Sign struct {
	Mode             string            `json:"mode"`
	Identifier       string            `json:"identifier,omitempty"`
	Preserve         []string          `json:"preserve,omitempty"`
	EntitlementsFrom map[string]string `json:"entitlements_from,omitempty"`
	Slice            string            `json:"slice,omitempty"`
	Layout           string            `json:"layout,omitempty"`
}

// Place is one changed range of the input, with the edit it is there for.
type Place struct {
	At            int
	Before, After []byte
	Edit          string
}

// externalOps are changes format 1 declares and another program makes.
var externalOps = []string{"metallib.rewrite", "kc.link", "cryptex.build", "hao.embed-stub", "hao.stamp", "kc.bind",
	"opencore.kernel-add", "opencore.kernel-patch", "opencore.set"}

var (
	reEditID  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	reSHA     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reHexOff  = regexp.MustCompile(`^"0x[0-9A-Fa-f]+"$`)
	reSection = regexp.MustCompile(`^[^,]{1,16},[^,]{1,16}$`)
)

// ReadSpec reads a format 1 or format 2 file and refuses keys it does not know.
func ReadSpec(raw []byte) (*Spec, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var s Spec
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("not an edit spec: %w", err)
	}
	if err := s.Check(); err != nil {
		return nil, err
	}
	return &s, nil
}

func hexBytes(text string) ([]byte, error) {
	clean := strings.Join(strings.Fields(text), "")
	b, err := hex.DecodeString(clean)
	if err != nil || len(b) == 0 {
		return nil, fmt.Errorf("not hex bytes: %.60q", text)
	}
	return b, nil
}

func offset(raw json.RawMessage) (int, error) {
	s := string(raw)
	if reHexOff.MatchString(s) {
		n, err := strconv.ParseInt(s[3:len(s)-1], 16, 62)
		return int(n), err
	}
	n, err := strconv.ParseInt(s, 10, 62)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("not an offset (integer or \"0x...\"): %.40s", s)
	}
	return int(n), nil
}

// Check holds a spec against its format, as spec.py's validate does.
func (s *Spec) Check() error {
	var bad []string
	add := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }
	if s.Format != 1 && s.Format != 2 {
		add("format must be 1 or 2")
	}
	if !patch.PlainPath(s.Path) {
		add("path must be a relative path on the installed system")
	}
	if s.Arch != "" && s.Arch != "x86_64" {
		add(`arch must be "x86_64"`)
	}
	if !slices.Contains([]string{"apple", "tahoe", "oclp", "hao", "ventura"}, s.Origin["kind"]) {
		add("origin must be an object whose kind is one of apple, tahoe, oclp, hao, ventura")
	}
	for k := range s.Origin {
		if !slices.Contains([]string{"kind", "name", "row", "note"}, k) {
			add("origin takes kind, name, row and note")
		}
	}
	if !slices.Contains([]string{"", "installer", "opencore", "kext:IntelCommpage"}, s.AppliedBy) {
		add("applied_by must be installer, opencore or kext:IntelCommpage")
	}
	if g := s.Sign; g != nil {
		ok := g.Mode == "adhoc" && (g.Layout == "" || g.Layout == "builder" || g.Layout == "host") &&
			(g.Slice == "" || g.Slice == "x86_64" && s.Arch == "x86_64") &&
			!(g.Identifier != "" && slices.Contains(g.Preserve, "identifier")) &&
			!(g.EntitlementsFrom != nil && slices.Contains(g.Preserve, "entitlements"))
		for _, p := range g.Preserve {
			ok = ok && slices.Contains([]string{"identifier", "entitlements", "requirements", "flags", "runtime"}, p)
		}
		if src := g.EntitlementsFrom; src != nil {
			kind := src["kind"]
			layer := slices.Contains([]string{"apple", "tahoe", "oclp", "ventura"}, kind) && patch.PlainPath(src["path"]) && src["row"] == ""
			row := kind == "hao" && src["row"] != "" && src["path"] == "" && (src["source"] == "" || patch.PlainPath(src["source"]))
			ok = ok && (layer || row)
		}
		if !ok {
			add("sign must be null or an ad hoc signature as the format describes")
		}
	}
	for k, v := range s.Expect {
		if !reSHA.MatchString(k) || !reSHA.MatchString(v) {
			add("expect maps an input sha256 to the output sha256")
		}
	}
	if s.Format == 1 && (s.Kind != "" || s.Holds != "" || s.Late != nil || s.Results != nil) {
		add("format 1 has no kind, holds, late or results")
	}
	if s.Format == 2 {
		if !slices.Contains([]string{patch.KindBytes, patch.KindDoc, patch.KindSplice, patch.KindLate}, s.Kind) {
			add("kind must be bytes, doc, splice or late")
		}
		if s.Expect != nil {
			add("format 2 records results, not expect")
		}
		if (s.Kind == patch.KindLate) != (s.Late != nil) {
			add("a late change, and only that, names its function")
		} else if s.Late != nil {
			if err := s.Late.Check(); err != nil {
				add("%v", err)
			}
		}
		if s.Kind != patch.KindLate && s.Holds != patch.Ours && s.Holds != patch.Derived || s.Holds == patch.Derived && strings.TrimSpace(s.HoldsWhy) == "" {
			add("holds must say what the inserted bytes are: ours, or derived with holds_why")
		}
		for k, v := range s.Results {
			if !reSHA.MatchString(k) || !reSHA.MatchString(v.SHA256) || v.Size < 0 {
				add("results maps an input sha256 to the sha256 and size of what was made")
			}
		}
	}
	if len(s.Edits) == 0 {
		add("edits must be a non-empty list")
	}
	seen := map[string]bool{}
	plist, other := 0, 0
	for i, e := range s.Edits {
		where := fmt.Sprintf("edit %d", i+1)
		if !reEditID.MatchString(e.ID) {
			add("%s: id must be lower-case letters, digits and -", where)
		} else {
			where = e.ID
			if seen[e.ID] {
				add("%s: duplicate id", e.ID)
			}
			seen[e.ID] = true
		}
		if strings.TrimSpace(e.Reason) == "" {
			add("%s: reason is required", where)
		}
		var err error
		switch e.Kind {
		case "literal":
			other++
			err = e.checkLiteral()
		case "matcher":
			other++
			err = e.checkMatcher()
		case "op":
			if e.Op == "plist.set" {
				plist++
			} else if !slices.Contains(externalOps, e.Op) {
				other++
			}
			if !slices.Contains(externalOps, e.Op) && !slices.Contains([]string{
				"macho.add-dylib", "macho.set-install-name", "macho.weaken-dylib", "macho.set-info-plist",
				"plist.set", "text.insert",
			}, e.Op) {
				err = fmt.Errorf("op %.30q is not one the format has", e.Op)
			}
			if e.Find != "" || e.Fn != "" || e.Resolved != nil || e.At != nil || e.Base != "" || e.Section != "" {
				err = errors.New("an op takes op, args and arg_reasons")
			}
			if err == nil {
				err = e.checkArgReasons()
			}
		default:
			err = errors.New("kind must be one of literal, matcher, op")
		}
		if err != nil {
			add("%s: %v", where, err)
		}
	}
	if plist > 0 && other > 0 {
		add("plist.set edits cannot be mixed with byte edits in one spec")
	}
	if bad != nil {
		return fmt.Errorf("invalid spec: %s", strings.Join(bad, "; "))
	}
	return nil
}

// checkArgReasons holds a plist.set of a list of boot arguments to a reason for each argument, exactly as written;
// no other edit carries arg_reasons.
func (e *Edit) checkArgReasons() error {
	var a struct {
		Key   []any `json:"key"`
		Value any   `json:"value"`
	}
	_ = json.Unmarshal(e.Args, &a)
	listed := e.Op == "plist.set" && len(a.Key) > 0 && a.Key[len(a.Key)-1] == "boot-args"
	if !listed {
		if e.ArgReasons != nil {
			return errors.New("arg_reasons only goes with a plist.set of boot-args")
		}
		return nil
	}
	value, is := a.Value.(string)
	if !is {
		return errors.New("plist.set: boot-args must be a string")
	}
	if e.ArgReasons == nil {
		return errors.New("arg_reasons is required: {ARGUMENT: REASON} for each argument of boot-args")
	}
	seen := map[string]bool{}
	for _, token := range strings.Fields(value) {
		if seen[token] {
			return errors.New("boot-args repeats an argument")
		}
		seen[token] = true
		if strings.TrimSpace(e.ArgReasons[token]) == "" {
			return fmt.Errorf("arg_reasons has no reason for %s", token)
		}
	}
	for token := range e.ArgReasons {
		if !seen[token] {
			return fmt.Errorf("arg_reasons names %s, which is not an argument", token)
		}
	}
	return nil
}

func (e *Edit) checkLiteral() error {
	if e.Fn != "" || e.Resolved != nil || e.Op != "" || e.Args != nil {
		return errors.New("a literal takes find, replace, masks, count and one anchor")
	}
	find, err1 := hexBytes(e.Find)
	replace, err2 := hexBytes(e.Replace)
	if err1 != nil || err2 != nil {
		return errors.New("find and replace must be hex bytes")
	}
	if len(find) != len(replace) {
		return errors.New("find and replace must be the same length")
	}
	for _, m := range []string{e.Mask, e.ReplaceMask} {
		if m != "" {
			if b, err := hexBytes(m); err != nil || len(b) != len(find) {
				return errors.New("a mask must be hex bytes as long as find")
			}
		}
	}
	if e.Mask == "" && e.ReplaceMask == "" && bytes.Equal(find, replace) {
		return errors.New("find and replace are the same")
	}
	count := 1
	if e.Count != nil {
		count = *e.Count
	}
	if count < 1 {
		return errors.New("count must be a number >= 1")
	}
	anchors := 0
	for _, has := range []bool{e.At != nil, e.Base != "", e.Section != ""} {
		if has {
			anchors++
		}
	}
	switch {
	case anchors != 1:
		return errors.New(`give exactly one of at (file offset), base (symbol) or section ("SEG,sect")`)
	case e.At != nil:
		if _, err := offset(e.At); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("at names one place; count must be 1")
		}
	case e.Base != "":
		if e.Limit == nil || *e.Limit < len(find) {
			return errors.New("base needs limit: how many bytes after the symbol to search (at least the find length)")
		}
	default:
		if !reSection.MatchString(e.Section) {
			return errors.New(`section must be "SEGMENT,section"`)
		}
	}
	if e.Limit != nil && e.Base == "" {
		return errors.New("limit only goes with base")
	}
	return nil
}

func (e *Edit) checkMatcher() error {
	if e.Find != "" || e.Op != "" || e.Args != nil || e.At != nil || e.Base != "" || e.Section != "" {
		return errors.New("a matcher takes fn and resolved")
	}
	if e.Fn == "" && e.Resolved == nil {
		return errors.New("a matcher needs fn (path.py:function) and/or resolved sites")
	}
	for sha, sites := range e.Resolved {
		if !reSHA.MatchString(sha) || len(sites) == 0 {
			return fmt.Errorf("resolved %.12s: needs a sha256 and a non-empty list of sites", sha)
		}
		for _, site := range sites {
			b, err1 := hexBytes(site.Before)
			a, err2 := hexBytes(site.After)
			if _, err := offset(site.At); err != nil || err1 != nil || err2 != nil || len(a) != len(b) {
				return fmt.Errorf("resolved %.12s: a site is at, before and after of the same length", sha)
			}
		}
	}
	return nil
}

// search gives every offset in [lo, hi) where PATTERN matches DATA under MASK.
func search(data []byte, lo, hi int, pattern, mask []byte) []int {
	n := len(pattern)
	hi = min(hi, len(data))
	var hits []int
	for p := lo; p+n <= hi; p++ {
		ok := true
		for k := 0; k < n; k++ {
			if (data[p+k]^pattern[k])&mask[k] != 0 {
				ok = false
				break
			}
		}
		if ok {
			hits = append(hits, p)
		}
	}
	return hits
}

func ones(n int) []byte { return bytes.Repeat([]byte{0xff}, n) }

func (e *Edit) literal(data []byte) ([]byte, []Place, error) {
	find, _ := hexBytes(e.Find)
	replace, _ := hexBytes(e.Replace)
	mask, rmask := ones(len(find)), ones(len(find))
	if e.Mask != "" {
		mask, _ = hexBytes(e.Mask)
	}
	if e.ReplaceMask != "" {
		rmask, _ = hexBytes(e.ReplaceMask)
	}
	count := 1
	if e.Count != nil {
		count = *e.Count
	}
	var lo, hi int
	var where string
	switch {
	case e.At != nil:
		lo, _ = offset(e.At)
		hi, where = lo+len(find), fmt.Sprintf("at %#x", lo)
	case e.Base != "":
		m, err := ParseImage(data)
		if err != nil {
			return nil, nil, err
		}
		if lo, err = m.SymbolOffset(e.Base); err != nil {
			return nil, nil, err
		}
		hi, where = lo+*e.Limit, fmt.Sprintf("within %d bytes of %s", *e.Limit, e.Base)
	default:
		m, err := ParseImage(data)
		if err != nil {
			return nil, nil, err
		}
		seg, sect, _ := strings.Cut(e.Section, ",")
		var size int
		if lo, size, err = m.Section(seg, sect); err != nil {
			return nil, nil, err
		}
		hi, where = lo+size, "in "+e.Section
	}
	hits := search(data, lo, hi, find, mask)
	if len(hits) != count {
		hint := ""
		if len(hits) == 0 && len(search(data, lo, hi, replace, rmask)) == count {
			hint = " (the replacement is already there: this file was edited before)"
		}
		return nil, nil, fmt.Errorf("found %d of %d %s%s", len(hits), count, where, hint)
	}
	out := slices.Clone(data)
	var places []Place
	for _, at := range hits {
		before := slices.Clone(out[at : at+len(find)])
		after := make([]byte, len(find))
		for i := range after {
			after[i] = before[i]&^rmask[i] | replace[i]&rmask[i]
		}
		copy(out[at:], after)
		places = append(places, Place{at, before, after, e.ID})
	}
	return out, places, nil
}

func (e *Edit) matcher(data []byte, input string) ([]byte, []Place, error) {
	sites, ok := e.Resolved[input]
	if !ok {
		if e.Fn != "" {
			return nil, nil, fmt.Errorf("no resolved sites for this input (sha256 %s): run %s when the change is made and record its sites", input, e.Fn)
		}
		return nil, nil, fmt.Errorf("no resolved sites for this input (sha256 %s) and no matcher function", input)
	}
	out := slices.Clone(data)
	var places []Place
	for _, site := range sites {
		at, _ := offset(site.At)
		before, _ := hexBytes(site.Before)
		after, _ := hexBytes(site.After)
		if at > len(out) || len(before) > len(out)-at {
			return nil, nil, fmt.Errorf("site %#x is past the end of the file", at)
		}
		if !bytes.Equal(out[at:at+len(before)], before) {
			return nil, nil, fmt.Errorf("bytes at %#x are % X, expected % X", at, out[at:at+len(before)], before)
		}
		copy(out[at:], after)
		places = append(places, Place{at, before, after, e.ID})
	}
	return out, places, nil
}

func (e *Edit) addDylib(data []byte) ([]byte, []Place, error) {
	var a struct {
		Path           string  `json:"path"`
		Weak           bool    `json:"weak"`
		Timestamp      *uint32 `json:"timestamp"`
		CurrentVersion uint32  `json:"current_version"`
		CompatVersion  uint32  `json:"compat_version"`
	}
	dec := json.NewDecoder(bytes.NewReader(e.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.Path == "" {
		return nil, nil, fmt.Errorf("macho.add-dylib takes path, weak, timestamp, current_version and compat_version")
	}
	d := Dylib{Path: a.Path, Weak: a.Weak, Timestamp: 2, CurrentVersion: a.CurrentVersion, CompatVersion: a.CompatVersion}
	if a.Timestamp != nil {
		d.Timestamp = *a.Timestamp
	}
	out, from, to, err := AddDylib(data, d)
	if err != nil {
		return nil, nil, err
	}
	// The two counts of the header change with the command; they are a place of this edit too.
	m, _ := ParseImage(data)
	head := m.start + 16
	return out, []Place{{head, slices.Clone(data[head : head+8]), slices.Clone(out[head : head+8]), e.ID},
		{from, slices.Clone(data[from:to]), slices.Clone(out[from:to]), e.ID}}, nil
}

func (e *Edit) setInstallName(data []byte) ([]byte, []Place, error) {
	var a struct {
		Path string `json:"path"`
	}
	dec := json.NewDecoder(bytes.NewReader(e.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.Path == "" {
		return nil, nil, fmt.Errorf("macho.set-install-name takes path")
	}
	out, sizeOff, from, to, err := SetInstallName(data, a.Path)
	if err != nil {
		return nil, nil, err
	}
	return out, []Place{
		{sizeOff, slices.Clone(data[sizeOff : sizeOff+4]), slices.Clone(out[sizeOff : sizeOff+4]), e.ID},
		{from, slices.Clone(data[from:to]), slices.Clone(out[from:to]), e.ID},
	}, nil
}

func (e *Edit) weakenDylib(data []byte) ([]byte, []Place, error) {
	var a struct {
		Path string `json:"path"`
	}
	dec := json.NewDecoder(bytes.NewReader(e.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.Path == "" {
		return nil, nil, fmt.Errorf("macho.weaken-dylib takes path")
	}
	out, at, err := WeakenDylib(data, a.Path)
	if err != nil {
		return nil, nil, err
	}
	return out, []Place{{at, slices.Clone(data[at : at+4]), slices.Clone(out[at : at+4]), e.ID}}, nil
}

func (e *Edit) setInfoPlist(data []byte) ([]byte, []Place, error) {
	var a struct {
		XML string `json:"xml"`
	}
	dec := json.NewDecoder(bytes.NewReader(e.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil || a.XML == "" {
		return nil, nil, fmt.Errorf("macho.set-info-plist takes xml")
	}
	out, ranges, err := SetInfoPlist(data, a.XML)
	if err != nil {
		return nil, nil, err
	}
	places := make([]Place, 0, len(ranges))
	for _, r := range ranges {
		places = append(places, Place{r[0], slices.Clone(data[r[0]:r[1]]), slices.Clone(out[r[0]:r[1]]), e.ID})
	}
	return out, places, nil
}

// Changes gives the edits of a doc spec as the changes a doc patch holds. Every edit is its own reason, in order.
// An edit that is not data (an OpenCore value a tool works out) is an error that names it.
func (s *Spec) Changes() ([]patch.Change, error) {
	var out []patch.Change
	for i, e := range s.Edits {
		if e.Kind != "op" {
			return nil, fmt.Errorf("%s: a byte edit is not a change of a document", e.ID)
		}
		c := patch.Change{Do: e.Op, Group: i}
		dec := json.NewDecoder(bytes.NewReader(e.Args))
		dec.UseNumber()
		var a struct {
			Key           []any           `json:"key"`
			Value         json.RawMessage `json:"value"`
			After         string          `json:"after"`
			Text          string          `json:"text"`
			UnlessPresent string          `json:"unless_present"`
			Bundles       []string        `json:"bundles"`
			Entry         json.RawMessage `json:"entry"`
			Enabled       *bool           `json:"enabled"`
			IfPresent     bool            `json:"if_present"`
			// What format 1 says in words; a change with one of these is not data.
			Tool      string   `json:"tool"`
			Keys      []string `json:"keys"`
			ValueFrom string   `json:"value_from"`
			When      string   `json:"when"`
			Comment   string   `json:"comment"`
			Ident     string   `json:"identifier"`
			KC        string   `json:"kernel_collection"`
		}
		if err := dec.Decode(&a); err != nil {
			return nil, fmt.Errorf("%s: %w", e.ID, err)
		}
		switch e.Op {
		case "plist.set", "opencore.set", "text.insert", "opencore.kernel-add", "opencore.kernel-patch":
		default:
			return nil, fmt.Errorf("%s: %s is not a change of a document", e.ID, e.Op)
		}
		if a.ValueFrom != "" || a.When != "" || len(a.Keys) > 1 || a.KC != "" || e.Op == "opencore.kernel-patch" && a.Entry == nil ||
			e.Op == "opencore.kernel-add" && a.Entry != nil && a.When != "" {
			return nil, fmt.Errorf("%s: its value is worked out by %s, so it is not data", e.ID, a.Tool)
		}
		if len(a.Keys) == 1 { // format 1's opencore.set: one dotted key with a value
			for _, part := range strings.Split(a.Keys[0], ".") {
				a.Key = append(a.Key, part)
			}
		}
		if a.Entry != nil && len(a.Bundles) == 1 {
			// Format 1 writes the bundle's own path into its entry too; the change takes it from the bundle.
			var entry map[string]any
			if json.Unmarshal(a.Entry, &entry) == nil && entry["BundlePath"] == a.Bundles[0] {
				delete(entry, "BundlePath")
				a.Entry, _ = json.Marshal(entry)
			}
		}
		c.Key, c.Value, c.After, c.Text, c.UnlessPresent = a.Key, a.Value, a.After, a.Text, a.UnlessPresent
		c.Bundles, c.Entry, c.Enabled, c.IfPresent = a.Bundles, a.Entry, a.Enabled, a.IfPresent
		out = append(out, c)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return patch.ParseChanges(raw)
}

// IsDoc reports a spec whose edits are changes of a document.
func (s *Spec) IsDoc() bool {
	for _, e := range s.Edits {
		if e.Kind != "op" || strings.HasPrefix(e.Op, "macho.") {
			return false
		}
	}
	return true
}

// Resolve applies the edits of S to DATA, in order, with every check edit-engine has: the bytes each edit expects, the
// count of matches, no two edits on the same bytes, every written byte still there at the end, and a file that still
// parses. It gives the changed file before signing and the places that changed.
func (s *Spec) Resolve(data []byte) ([]byte, []Place, error) {
	if s.IsDoc() {
		changes, err := s.Changes()
		if err != nil {
			return nil, nil, err
		}
		out, err := patch.ChangeDoc(data, changes)
		return out, nil, err
	}
	input := work.SHA256(data)
	var kept []Place
	for _, e := range s.Edits {
		var places []Place
		var err error
		switch {
		case e.Kind == "literal":
			data, places, err = e.literal(data)
		case e.Kind == "matcher":
			data, places, err = e.matcher(data, input)
		case e.Op == "macho.add-dylib":
			data, places, err = e.addDylib(data)
		case e.Op == "macho.set-install-name":
			data, places, err = e.setInstallName(data)
		case e.Op == "macho.weaken-dylib":
			data, places, err = e.weakenDylib(data)
		case e.Op == "macho.set-info-plist":
			data, places, err = e.setInfoPlist(data)
		default:
			err = fmt.Errorf("%s is made by another program, not by an edit of bytes", e.Op)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", e.ID, err)
		}
		for _, p := range places {
			for _, q := range kept {
				if q.Edit != p.Edit && p.At < q.At+len(q.After) && q.At < p.At+len(p.After) {
					return nil, nil, fmt.Errorf("%s: touches the same bytes as %s", e.ID, q.Edit)
				}
			}
		}
		kept = append(kept, places...)
	}
	for _, p := range kept {
		if !bytes.Equal(data[p.At:p.At+len(p.After)], p.After) {
			return nil, nil, fmt.Errorf("%s: postcondition: bytes at %#x were changed by a later edit", p.Edit, p.At)
		}
	}
	if s.Arch == "x86_64" {
		if _, err := ParseImage(data); err != nil {
			return nil, nil, fmt.Errorf("postcondition: the result is not a valid x86_64 Mach-O (%w)", err)
		}
	}
	return data, kept, nil
}
