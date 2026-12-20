package detect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/lythka/hao/plan/sys"
	"github.com/lythka/hao/core/work"
	"github.com/lythka/hao/core/pyjson"
)

// The four answers to "Which Mac is the installer for?" (engine.Choice.Kind).
const (
	KindModel   = "model"   // a model the release is proven on
	KindOther   = "other"   // another Intel Mac by its Model Identifier: composed, not proven
	KindGeneric = "generic" // an image profile by name: the generic image
	KindDetect  = "detect"  // the Mac hao runs on
)

// Record is what the installer's stick.json says about the image it builds.
type Record struct {
	Model, Target, Assembly string
	GoldenBuild, DonorBuild string
	HaoCommit               string
	Unproven                []string // why hao has not proven it on that Mac; empty when it has
	Profile                 string   // the image profile chosen by name, or empty
}

// Chosen is what the installer for one Mac is made of.
type Chosen struct {
	Assembly string   // the assembly's file
	Target   string   // the target's file
	Set      string   // the set's: an image profile or a set file
	Skip     []string // optional groups the assembly leaves out
	View     string   // the release's image profile this Mac's image is; empty: the release as it is
	Release  []byte   // the release as that image sees it, as JSON
	Record   Record

	Mac      *Profile // the Mac: read, named, or composed
	Composed *Target  // its composed target, fitted to the release; nil for a reviewed target
	Wrote    []string // the composed target's files, written for the steps that read them
}

// Composition is what composing added to a profile.
type Composition struct {
	Support       Support
	Overlay, Base string
	Deferred      []string
	Verdict       Verdict
}

// answer is the state the Python keeps in its argument namespace.
type answer struct {
	kind, model, image string
	unproven           bool // the choice itself says "not proven, try it"
	assembly           string
	releaseProfile     string
	mac                *Profile
	target             *Target
	written            *Written
}

// Choose finds out what an installer for a Mac takes from the release at RELEASE (checked by the caller): KIND and NAME are
// the answer to the first question. It reads this Mac only for KindDetect, downloads nothing, and writes only a composed
// target's four files, last, when nothing refused. A Mac hao cannot make an installer for is a *work.Stop.
func (t *Tree) Choose(ctx context.Context, h engine.Host, release, kind, name string) (*Chosen, error) {
	c, err := t.choose(ctx, h, release, kind, name)
	if err != nil && ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	var stop *work.Stop
	if err != nil && !errors.As(err, &stop) {
		return nil, damaged("what describes this Mac", err)
	}
	return c, err
}

func (t *Tree) choose(ctx context.Context, h engine.Host, releasePath, kind, name string) (*Chosen, error) {
	data, err := os.ReadFile(releasePath)
	if err != nil {
		return nil, damaged(filepath.Base(releasePath), err)
	}
	v, err := pyjson.Decode(data)
	rel, ok := v.(*pyjson.Object)
	if err != nil || !ok {
		return nil, damaged(filepath.Base(releasePath), errors.New("it is not a release"))
	}
	if !truthy(get(rel, "installer")) {
		return nil, stopNoInstaller()
	}
	a := &answer{kind: kind, unproven: kind == KindOther || kind == KindDetect}
	switch kind {
	case KindModel, KindOther:
		if a.model = name; name == "" {
			return nil, errors.New("no model named")
		}
	case KindGeneric:
		if a.image = name; name == "" || strings.HasSuffix(name, ".json") || strings.Contains(name, "/") || !isFile(filepath.Join(t.images(), name+".json")) {
			return nil, stopNoImageProfile(name, named(t.images()))
		}
	case KindDetect:
		if err := t.thisMac(ctx, h, a); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("the kind of Mac is not one of model, other, generic, detect")
	}
	if a.image == "" {
		if err := t.mac(a); err != nil {
			return nil, err
		}
	}
	if a.assembly == "" {
		if a.image == "" {
			a.assembly = t.releaseAssemblyForTarget(rel, a)
		} else {
			entry, ok := get(get(rel, "profiles"), a.image).(*pyjson.Object)
			if !ok {
				return nil, stopReleaseLacksProfile(releaseName(rel), a.image, keys(get(rel, "profiles")))
			}
			a.assembly = str(get(entry, "assembly"))
		}
	}
	profile, reasons, asm, err := t.resolve(a)
	if err != nil {
		return nil, err
	}
	view := ""
	if profiles, _ := get(rel, "profiles").(*pyjson.Object); profiles.Len() >= 2 {
		view = a.image
		if view == "" {
			view = a.releaseProfile
		}
		if view == "" {
			for k, v := range profiles.All() {
				if s, ok := get(v, "assembly").(string); ok && s == a.assembly {
					view = k
					break
				}
			}
		}
		if view != "" && !profiles.Has(view) {
			return nil, stopNoImageFor(profile.Model, releaseName(rel), view, profiles.Keys())
		}
	}
	for _, where := range []string{t.path("store"), releasePath} {
		why, err := OthersCanChange(ctx, h, where, t.EUID)
		if err != nil {
			return nil, err
		}
		if why != "" {
			return nil, stopNotPrivate(why)
		}
	}
	out := &Chosen{View: view, Mac: profile, Composed: a.target, Skip: strs(get(asm.doc, "skip_optional"))}
	seen := rel
	if view != "" {
		seen = releaseView(rel, view)
	}
	out.Release = pyjson.Dumps(seen, -1, false)
	out.Record = Record{Model: profile.Model, Target: str(get(asm.doc, "target")), Assembly: t.assemblyRef(asm.path),
		GoldenBuild: str(get(asm.doc, "golden_build")), DonorBuild: str(get(asm.doc, "donor_build")),
		HaoCommit: str(get(rel, "hao_patcher")), Unproven: reasons, Profile: a.image}
	if a.written != nil { // nothing refused: the composed target goes where the later steps read it
		if err := a.written.Write(true); err != nil {
			return nil, stopNotWritten(profile.Model, a.target.Name, err)
		}
		out.Wrote = a.written.Files()
	}
	out.Assembly = resolved(asm.path)
	out.Target = resolved(asm.targetFile)
	out.Set = resolved(t.rec.SetPath(asm.set))
	return out, nil
}

func (t *Tree) releaseAssemblyForTarget(rel *pyjson.Object, a *answer) string {
	top := str(get(rel, "assembly"))
	target := ""
	if a != nil && a.mac != nil {
		target = a.mac.Target
	}
	if target == "" || t.genericTarget(target) {
		return top
	}
	if top != "" {
		asmPath := filepath.Join(t.assemblies(), top+".json")
		if !isFile(asmPath) {
			return top
		}
		if doc, err := readObject(asmPath); err == nil && str(get(doc, "target")) == target {
			return top
		}
	}
	if profiles, ok := get(rel, "profiles").(*pyjson.Object); ok {
		for k, v := range profiles.All() {
			if str(get(v, "target")) == target {
				a.releaseProfile = k
				return str(get(v, "assembly"))
			}
		}
	}
	return top
}

// resolved is PATH without links, as far as it exists.
func resolved(path string) string { return realpath(path) }

func releaseName(rel *pyjson.Object) string {
	if v := get(rel, "version"); truthy(v) {
		return pyStr(v)
	}
	return pyStr(get(rel, "release"))
}

func keys(v any) []string {
	o, _ := v.(*pyjson.Object)
	return o.Keys()
}

// thisMac is the answer "This Mac": its profile, for a Mac with a reviewed target or one OCLP's table knows.
func (t *Tree) thisMac(ctx context.Context, h engine.Host, a *answer) error {
	f, err := Read(ctx, h)
	if err != nil {
		return err
	}
	p, err := t.Profile(f)
	if err != nil {
		return err
	}
	if p.Target, _, err = forModel(t.targets(), p.Model, nil); err != nil {
		return err
	}
	a.mac = p
	if p.Target != "" {
		return nil
	}
	r, err := t.Compose(p, "", true)
	var arm *NotIntel
	if errors.As(err, &arm) {
		return stopNotIntel(arm.Machine)
	}
	if err != nil {
		return err
	}
	if r.Support == Generic { // the generic image is for virtual machines and PCs, and is chosen by its own answer
		return stopNotThisMac(p.Model)
	}
	return nil
}

// mac is the profile the installer is for: this Mac's, or a named model's. A Mac without a reviewed target is composed.
func (t *Tree) mac(a *answer) error {
	if a.mac == nil {
		p, err := t.ForModel(a.model)
		if err != nil {
			return err
		}
		if p == nil {
			p = Named(a.model)
		}
		a.mac = p
	}
	if a.mac.Target != "" {
		return nil
	}
	return t.compose(a)
}

// compose gives a Mac without a reviewed target its target, composed from OCLP's model data and fitted to this release, and
// names its assembly. It refuses a processor hao cannot run on, and a machine hao has no model data for.
func (t *Tree) compose(a *answer) error {
	p := a.mac
	read := p
	if p.From == "model" {
		read = nil
	}
	r, err := t.Compose(read, p.Model, true)
	if err == nil {
		r, err = t.Fit(r)
	}
	if err != nil {
		return err
	}
	v := r.Verdict()
	switch r.Support {
	case Unsupported:
		return stopUnsupported(p.Model, r)
	case Generic:
		return stopNoData(p.Model, r)
	}
	w, err := t.Plan(r)
	if err != nil {
		return stopNotWritten(p.Model, r.Name, err)
	}
	a.target, a.written = r, w
	a.assembly, a.releaseProfile = t.assemblyRef(w.Assembly), w.Release
	out := *p
	out.Target, out.Packs, out.ProvenModel = r.Name, slices.Clone(r.Packs), false
	out.Proven = map[string]bool{}
	for _, n := range out.Packs {
		out.Proven[n] = t.provenOn(n, p.Model)
	}
	out.Composed = &Composition{Support: r.Support, Overlay: r.Overlay, Base: r.Base, Deferred: r.Deferred, Verdict: v}
	out.Notes = nil
	for _, n := range p.Notes {
		if !strings.HasPrefix(n, "no recorded OCLP profile") && !strings.HasPrefix(n, "packs not proven") {
			out.Notes = append(out.Notes, n)
		}
	}
	out.Notes = append(out.Notes, p.Model+": "+v.Line)
	for _, n := range r.Notes {
		if !slices.ContainsFunc(r.Deferred, func(d string) bool { return n == d+": left out" }) {
			out.Notes = append(out.Notes, n)
		}
	}
	for _, m := range v.Missing {
		out.Notes = append(out.Notes, "without: "+m)
	}
	if out.Board == "" {
		out.Board = str(get(r.Doc, "board_id"))
	}
	if len(out.GPU) == 0 && out.GPUName == "" {
		out.GPUName = str(get(r.Doc, "gpu")) // OCLP's stock graphics of the model
	}
	a.mac = &out
	return nil
}

// assemblyRef is how a record and the installer's launcher name an assembly: its name, or for a composed one its path
// under hao's folder.
func (t *Tree) assemblyRef(path string) string {
	if filepath.Dir(path) == t.assemblies() {
		return strings.TrimSuffix(filepath.Base(path), ".json")
	}
	if rel, err := filepath.Rel(realpath(t.Top), realpath(path)); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// assembly is an assembly with a composed target's paths made whole.
type assembly struct {
	path, name string
	doc        *pyjson.Object
	targetFile string // the target's file
	set        string // the set: a name, or a composed target's profile file
}

func (t *Tree) openAssembly(a *answer, name string) (*assembly, error) {
	var path string
	for _, p := range []string{name, filepath.Join(t.Top, name)} {
		if strings.HasSuffix(name, ".json") && filepath.IsAbs(p) && (isFile(p) || a.written != nil && p == a.written.Assembly) {
			path = p
			break
		}
	}
	if path == "" {
		path = filepath.Join(t.assemblies(), name+".json")
	}
	out := &assembly{path: path, name: strings.TrimSuffix(filepath.Base(path), ".json")}
	if a.written != nil && path == a.written.Assembly { // composed just now: not written before nothing refuses
		out.doc = a.written.Doc
	} else if !isFile(path) {
		have := named(t.assemblies())
		sort.Strings(have)
		return nil, stopNoAssembly(name, have)
	} else {
		doc, err := readObject(path)
		if err != nil {
			return nil, damaged(name, err)
		}
		out.doc = doc
	}
	out.finish(t)
	return out, nil
}

func (s *assembly) finish(t *Tree) {
	s.targetFile = filepath.Join(t.targets(), str(get(s.doc, "target"))+".json")
	if f := str(get(s.doc, "target_file")); f != "" {
		s.targetFile = filepath.Join(filepath.Dir(s.path), f)
	}
	if s.set = str(get(s.doc, "patch_set")); strings.HasSuffix(s.set, ".json") {
		s.set = filepath.Join(filepath.Dir(s.path), s.set)
	}
}

// resolve is the profile, why it is not a proven Mac, and the assembly: the common head of every command that builds.
func (t *Tree) resolve(a *answer) (*Profile, []string, *assembly, error) {
	profile := a.mac
	if a.image != "" {
		img, err := readObject(filepath.Join(t.images(), a.image+".json"))
		if err != nil {
			return nil, nil, nil, damaged("release/profiles/"+a.image+".json", err)
		}
		target := str(get(img, "target"))
		model := str(get(t.target(target), "model"))
		p, err := t.ForModel(model)
		if err != nil {
			return nil, nil, nil, err
		}
		if p == nil {
			return nil, nil, nil, stopNoRecorded(a.image, target, pyName(model))
		}
		p.Target = target
		if a.image == blank {
			return nil, nil, nil, stopBlank()
		}
		if !t.genericTarget(target) && p.Target != target {
			return nil, nil, nil, stopImageTarget(a.image, target, p.Target)
		}
		if t.genericTarget(target) { // the generic image is the same on every Mac: its target's packs, the OS layer
			if p.Packs, err = t.rec.DetectPacks(filepath.Join(t.targets(), target+".json")); err != nil {
				return nil, nil, nil, err
			}
		}
		profile = p
	}
	reasons, err := t.gate(a, profile)
	if err != nil {
		return nil, nil, nil, err
	}
	var asm *assembly
	if a.assembly != "" {
		if asm, err = t.openAssembly(a, a.assembly); err != nil {
			return nil, nil, nil, err
		}
		if target := str(get(asm.doc, "target")); profile.Target != "" && target != profile.Target {
			if a.image == "" && t.genericTarget(profile.Target) {
				return nil, nil, nil, stopStandIn(profile.Model)
			}
			return nil, nil, nil, stopOtherTarget(asm.name, target, profile.Target)
		}
		if a.image != "" && asm.set != a.image {
			return nil, nil, nil, stopOtherSet(asm.name, asm.set, a.image)
		}
		return profile, reasons, asm, nil
	}
	var found []*assembly
	for _, n := range named(t.assemblies()) {
		doc, err := readObject(filepath.Join(t.assemblies(), n+".json"))
		if err != nil {
			return nil, nil, nil, damaged("profiles/"+n+".json", err)
		}
		runner, _ := get(doc, "runner").(string)
		if runner != "" && runner != "golden" {
			continue
		}
		s := &assembly{path: filepath.Join(t.assemblies(), n+".json"), name: n, doc: doc}
		switch {
		case a.image != "":
			if str(get(doc, "patch_set")) != a.image {
				continue
			}
		case str(get(doc, "target")) != profile.Target || n != str(get(doc, "target"))+"-"+pyStr(get(doc, "golden_build")):
			continue
		}
		s.finish(t)
		found = append(found, s)
	}
	if len(found) != 1 {
		if a.image != "" {
			return nil, nil, nil, stopCount(len(found), a.image)
		}
		return nil, nil, nil, stopNoSingleAssembly(profile.Model)
	}
	return profile, reasons, found[0], nil
}

// standIn reports that PROFILE's model is only the generic target's SMBIOS (the generic image chosen by name, no Mac): it
// names no machine the user has.
func (t *Tree) standIn(p *Profile) bool { return p.From == "model" && t.genericTarget(p.Target) }

func (t *Tree) isGeneric(p *Profile) bool {
	return slices.Contains(p.Packs, generic) || p.Target == generic
}

// notProven is why PROFILE is not a proven Mac: the generic image (always), an unknown GPU, a pack with no proof on this
// model, a model that is not proven. Empty when it is.
func (t *Tree) notProven(p *Profile) []string {
	out := []string{}
	if t.isGeneric(p) {
		out = append(out, reasonBaseline)
		if strings.HasPrefix(p.Firmware, "Apple") {
			out = append(out, reasonAppleFirmware)
		}
	}
	for _, u := range p.Unknown {
		if u.Role == "gpu" {
			out = append(out, reasonUnknownGPU(u))
		}
	}
	if t.standIn(p) {
		return out // no Mac to prove packs or a model on: the baseline reason says it all
	}
	var packs []string
	for _, n := range p.Packs {
		if ok, known := p.Proven[n]; known && !ok {
			packs = append(packs, n)
		}
	}
	if len(packs) > 0 {
		out = append(out, notePacksNotProven(p.Model, packs))
	} else if !p.ProvenModel {
		out = append(out, reasonModelNotProven(p.Model))
	}
	return out
}

// gate stops an unknown or unproven Mac unless the choice itself said "not proven"; with that, the reasons are kept for the
// install record.
func (t *Tree) gate(a *answer, p *Profile) ([]string, error) {
	reasons := t.notProven(p)
	if a.image != "" && t.genericTarget(p.Target) {
		// the generic image, chosen by name, is for virtual machines and non-Apple PCs (its VirtualSMC conflicts with a
		// Mac's SMC): for a Mac it needs the "not proven" answer. Otherwise the choice is the consent.
		if (strings.HasPrefix(p.Firmware, "Apple") || a.model != "") && !a.unproven {
			return nil, stopGenericOnMac()
		}
		model := p.Model
		if t.standIn(p) {
			model = ""
		}
		return append([]string{reasonGenericFor(model)}, reasons...), nil
	}
	switch {
	case len(reasons) == 0 || a.unproven:
		return reasons, nil
	case t.isGeneric(p):
		return nil, stopGenericUnproven()
	}
	return nil, stopNotProven(p.Model, reasons)
}

// releaseView is RELEASE as one of its image profiles sees it: the profile's assembly, target, set and recipes at the top,
// only the downloads, assets and made-on-Mac rows it uses and its own harvested rows. The rows of the release's one
// installer Recovery are every profile's: each USB installer carries it.
func releaseView(rel *pyjson.Object, name string) *pyjson.Object {
	entry := get(get(rel, "profiles"), name)
	rows := map[string]bool{}
	for _, r := range slices.Concat(strs(get(entry, "rows")), strs(get(get(rel, "installer"), "inputs"))) {
		rows[r] = true
	}
	out := pyjson.New()
	for k, v := range rel.All() {
		if k != "profiles" {
			out.Set(k, v)
		}
	}
	e := entry.(*pyjson.Object)
	for _, k := range []string{"assembly", "target", "patch_set", "recipes", "dev_only_recipes", "proven_models"} {
		if e.Has(k) {
			out.Set(k, e.Get(k))
		}
	}
	out.Set("profile", name)
	harvested := rel.Get("harvested")
	if e.Has("harvested") {
		harvested = e.Get("harvested")
	}
	out.Set("harvested", append([]any{}, list(harvested)...))
	out.Set("install_cache_rebuild", truthy(get(entry, "install_cache_rebuild")))
	for _, k := range []string{"downloads", "assets", "made_on_mac"} {
		kept := []any{}
		for _, x := range list(get(rel, k)) {
			if r, ok := get(x, "row").(string); ok && rows[r] {
				kept = append(kept, x)
			}
		}
		out.Set(k, kept)
	}
	return out
}
