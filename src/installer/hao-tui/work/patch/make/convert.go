package make

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
)

// Format 2 (patches/NAME/changes/SHORT.json) says the same things as format 1, in the same words, and adds what the
// patch engine needs to know when a release is made:
//
//	"kind"     bytes (edits of places), doc (changes by key), splice (made by another program from sources) or
//	           late (made during the build by a function of the closed list)
//	"holds"    what the bytes a patch inserts are: "ours", or "derived" with "holds_why"
//	"late"     the function and its typed arguments, for kind late
//	"results"  input sha256 -> sha256 and size of the file that is made, signature included (format 1's "expect"
//	           named the file before signing, which no Mac ever sees)
//	"notes"    what a person must still decide
//
// One format 1 spec whose file is edited and then built upon during the build becomes two files: its edits, and the
// late step that follows them.

// Converted is one format 2 file a format 1 spec turned into.
type Converted struct {
	Name string // file name in changes/
	Spec *Spec
}

func lateOps(s *Spec) (late []Edit, rest []Edit) {
	for _, e := range s.Edits {
		if e.Kind == "op" && slices.Contains([]string{"kc.link", "cryptex.build", "hao.embed-stub", "hao.stamp", "kc.bind", "metallib.rewrite"}, e.Op) {
			late = append(late, e)
		} else {
			rest = append(rest, e)
		}
	}
	return late, rest
}

func argString(raw json.RawMessage, key string) string {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	s, _ := m[key].(string)
	return s
}

var notName = strings.NewReplacer(" ", "-", "/", "-", ":", "-")

// Convert turns a format 1 spec into its format 2 files. SHORT is the spec's file name without ".json". Nothing is
// resolved here: Prove records results against real inputs.
func Convert(short string, s *Spec) ([]Converted, error) {
	if s.Format != 1 {
		return nil, fmt.Errorf("%s is format %d, not 1", short, s.Format)
	}
	base := *s
	base.Format, base.Expect = 2, nil
	base.Holds = patch.Ours
	late, rest := lateOps(s)
	var out []Converted
	config := s.Path == "EFI/OC/config.plist"
	if config && len(rest) > 0 {
		// One function makes the configuration during the build. Repairs bound to the linked kernel collection are
		// written into the same file, so they are part of that function and not a second late change of the file:
		// a pack has one patch for a recipe, a path and an input.
		var keep []Edit
		for _, e := range late {
			if e.Op == "kc.bind" {
				rest = append(rest, e)
			} else {
				keep = append(keep, e)
			}
		}
		late = keep
	}
	data := true // every remaining edit is data the engine applies
	if len(rest) > 0 {
		probe := base
		probe.Edits = rest
		if probe.IsDoc() {
			_, err := probe.Changes()
			data = err == nil
		}
	}
	switch {
	case len(rest) > 0 && data:
		first := base
		first.Edits = rest
		first.Kind = patch.KindBytes
		if first.IsDoc() {
			first.Kind = patch.KindDoc
			if config && len(s.Expect) == 0 {
				first.Notes = append(first.Notes, "the configuration this changes is made during the build for the Mac at hand; with no recorded input the recipe step runs these same changes as the late function opencore.config")
			}
		}
		if len(late) > 0 {
			first.Sign = nil // the late step signs what it makes
		}
		out = append(out, Converted{short + ".json", &first})
	case len(rest) > 0:
		// An OpenCore configuration with values a tool works out: the data changes go along as the function's
		// argument, the others are named for whoever writes the function.
		probe := base
		var changes []patch.Change
		var kept, worked []Edit
		for _, e := range rest {
			probe.Edits = []Edit{e}
			if c, err := probe.Changes(); err == nil && probe.IsDoc() {
				c[0].Group = 0
				changes, kept = append(changes, c...), append(kept, e)
			} else {
				worked = append(worked, e)
			}
		}
		l := base
		l.Kind, l.Holds, l.Sign = patch.KindLate, "", nil
		args := map[string]any{}
		if len(changes) > 0 {
			raw, _ := json.Marshal(changes)
			args["changes"] = string(raw)
		} else {
			l.Notes = append(l.Notes, "no change of this file is data yet: the function gets its changes when it is written")
			args["changes"] = `[{"do":"opencore.set","group":0,"key":["#hao"],"value":"placeholder until the function is written"}]`
		}
		for _, e := range worked {
			if kc := argString(e.Args, "kernel_collection"); kc != "" {
				args["kernel_collection"] = kc
			}
			l.Notes = append(l.Notes, fmt.Sprintf("%s (%s) is worked out by %s: it becomes part of opencore.config, or data once its value is known when hao is made", e.ID, e.Op, argString(e.Args, "tool")))
		}
		l.Late = &patch.LateCall{Name: "opencore.config", Args: args}
		out = append(out, Converted{short + ".json", &l})
	}
	// Several steps of building one cryptex file are one late change: the function runs them in their order.
	var steps []string
	var stepEdits []Edit
	var others []Edit
	for _, e := range late {
		if e.Op == "cryptex.build" {
			step := argString(e.Args, "step")
			if step == "" {
				step = e.ID
			}
			steps, stepEdits = append(steps, notName.Replace(step)), append(stepEdits, e)
		} else {
			others = append(others, e)
		}
	}
	if len(stepEdits) > 0 {
		l := base
		l.Edits, l.Sign = stepEdits, nil
		l.Kind, l.Holds = patch.KindLate, ""
		which := "os"
		if strings.Contains(s.Path, "/Cryptexes/App") {
			which = "app"
		}
		l.Late = &patch.LateCall{Name: "cryptex.build", Args: map[string]any{"cryptex": which, "step": strings.Join(steps, ",")}}
		name := short + ".json"
		if len(out) > 0 {
			name = short + ".build.json"
		}
		out = append(out, Converted{name, &l})
	}
	for i, e := range others {
		l := base
		l.Edits, l.Sign = []Edit{e}, nil
		l.Kind, l.Holds = patch.KindLate, ""
		name := short + ".json"
		if len(out) > 0 || i > 0 {
			name = short + "." + notName.Replace(e.ID) + ".json"
		}
		switch e.Op {
		case "kc.link":
			which := map[string]string{"BootKernelExtensions.kc": "boot", "SystemKernelExtensions.kc": "system", "AuxiliaryKernelExtensions.kc": "auxiliary"}[path.Base(s.Path)]
			if which == "" {
				return nil, fmt.Errorf("%s: %s is not a kernel collection hao knows", short, s.Path)
			}
			args := map[string]any{"collection": which, "arch": argString(e.Args, "arch")}
			var m map[string]any
			_ = json.Unmarshal(e.Args, &m)
			if v, is := m["allow_missing_kdk"].(bool); is {
				args["allow_missing_kdk"] = v
			}
			l.Late = &patch.LateCall{Name: "kc.link", Args: args}
		case "hao.embed-stub":
			// Outside a cryptex this is a splice of the program and its skeleton, made when hao is made; inside one
			// the program exists only once the cryptex is built.
			if strings.Contains(s.Path, "/Cryptexes/") {
				l.Late = &patch.LateCall{Name: "cryptex.stub", Args: map[string]any{"identifier": argString(e.Args, "identifier"), "stub": argString(e.Args, "stub"),
					"stub_sha256": argString(e.Args, "stub_sha256"), "source_sha256": argString(e.Args, "source_sha256"), "result_sha256": argString(e.Args, "result_sha256")}}
			} else {
				l.Kind, l.Holds = patch.KindSplice, patch.Ours
				l.Results = map[string]Made{argString(e.Args, "source_sha256"): {SHA256: argString(e.Args, "result_sha256")}}
				l.Notes = append(l.Notes, "sources: the program (input) and its skeleton from hao-runtime's payload; the inserted bytes are the launcher's header fields and signature hashes")
			}
		case "hao.stamp":
			l.Late = &patch.LateCall{Name: "hao.stamp", Args: map[string]any{"kernel_collection": argString(e.Args, "kernel_collection"), "section": argString(e.Args, "section")}}
		case "kc.bind":
			args := map[string]any{"kernel_collection": argString(e.Args, "kernel_collection")}
			if add := argString(e.Args, "add"); add != "" {
				args["add"] = []any{add}
			}
			l.Late = &patch.LateCall{Name: "kc.bind", Args: args}
		case "metallib.rewrite":
			l.Kind, l.Holds = patch.KindSplice, patch.Derived
			l.HoldsWhy = "the repair program writes Apple's shader code again in another form; the bytes that differ are that code"
			l.Notes = append(l.Notes, "made on the Mac that uses it, by src/cache/metallib; a release carries no such patch")
		}
		out = append(out, Converted{name, &l})
	}
	lates := 0
	for _, c := range out {
		if c.Spec.Kind == patch.KindLate {
			lates++
		}
	}
	if lates > 1 {
		return nil, fmt.Errorf("%s: %d late changes of one file: one function makes a file during the build", short, lates)
	}
	for _, c := range out {
		raw, err := c.Spec.Marshal()
		if err != nil {
			return nil, err
		}
		if _, err := ReadSpec(raw); err != nil {
			return nil, fmt.Errorf("%s: the converted file is not format 2: %w", c.Name, err)
		}
	}
	return out, nil
}

// Marshal writes a spec as the files in the repository are written.
func (s *Spec) Marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Proof is what Prove found for one input.
type Proof struct {
	Input, Output string
	Equal         bool   // format 1 and format 2 made the same file
	Expect        string // "match", "differs" or "none": format 1's recorded sum of the file before signing
}

// Prove makes the patch of the format 1 spec and of its converted format 2 file for INPUT, holds the two outputs
// against each other, and records the result in the format 2 spec.
func Prove(ctx context.Context, recipe string, old, converted *Spec, input, entitlements []byte) (Proof, error) {
	attr := Attributes{Mode: "0644", Owner: "root:wheel"}
	a, err := FromSpec(ctx, recipe, old, input, entitlements, attr)
	if err != nil {
		return Proof{}, err
	}
	b, err := FromSpec(ctx, recipe, converted, input, entitlements, attr)
	if err != nil {
		return Proof{}, err
	}
	for _, res := range []*Result{a, b} { // each is applied by the real Apply
		builder, _ := NewBuilder(patch.ScopeLocal)
		if _, err := builder.Add(ctx, res.Patch); err != nil {
			return Proof{}, err
		}
	}
	p := Proof{Input: work.SHA256(input), Output: work.SHA256(b.Output), Equal: bytes.Equal(a.Output, b.Output), Expect: "none"}
	if want, ok := old.Expect[p.Input]; ok {
		p.Expect = "differs"
		if want == work.SHA256(a.Edited) {
			p.Expect = "match"
		}
	}
	if p.Equal {
		if converted.Results == nil {
			converted.Results = map[string]Made{}
		}
		converted.Results[p.Input] = Made{SHA256: p.Output, Size: int64(len(b.Output))}
	}
	return p, nil
}
