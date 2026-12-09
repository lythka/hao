package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// maker holds what every stub of one run is made from.
type maker struct {
	stub      string // build/hao-stub
	build     string // its folder
	skeletons string
	tree      *Root
	x86       *libraries
	dropOK    map[string]map[pin]bool
}

func newMaker(stub, skeletons string, tree *Root, x86 *libraries, dropOK map[string]map[pin]bool) (*maker, error) {
	abs, err := filepath.Abs(stub)
	if err != nil {
		return nil, err
	}
	m := &maker{stub: stub, build: filepath.Dir(abs), skeletons: skeletons, tree: tree, x86: x86, dropOK: dropOK}
	for _, f := range []string{"front/stub.o", "libhao.dylib", "libhao_identity.dylib"} {
		if !isFile(filepath.Join(m.build, f)) {
			return nil, fmt.Errorf("%s missing: --stub %s is not in a complete build directory (run make)", filepath.Join(m.build, f), stub)
		}
	}
	return m, nil
}

// prepared is one program's stub before codesign: everything that is decided from the program and the release.
type prepared struct {
	path, src, rel string
	data, arm      []byte
	unsigned       []byte // the filled skeleton with the program's identity
	ident          string
	ents           map[string]any
	options        []string
	have           map[uint32][]byte // the arm slice's constraints
	carried        []uint32
	reqs           map[uint32]map[string]any
	dropped        []pin
	bound          []bound
	links          []dylib
	skipped        []skip
	source, result string // the sha256 of the program, and of the program with its stub
}

// prepare does what hao-embed does for the program at P up to codesign. skip says why the program gets no stub
// (not a failure); an error refuses the program.
func (m *maker) prepare(p, real string) (pr *prepared, skip string, err error) {
	src := p
	if len(m.tree.mounts) != 0 {
		src = m.tree.Host(real) // the file read: a cryptex's from its folder
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return nil, "", err
	}
	if why := eligible(data); why != "" {
		return nil, why, nil
	}
	rel := m.tree.Relpath(p)
	mayDrop := map[pin]bool{}
	for _, k := range []string{p, real, rel} {
		maps.Copy(mayDrop, m.dropOK[k])
	}
	arm := codesig.ArmSlice(data)
	sections, err := carriedSections(arm)
	if err != nil {
		return nil, "", err
	}
	objc, err := usesObjC(arm)
	if err != nil {
		return nil, "", err
	}
	if !objc {
		sections[sectionKey{"__TEXT", "__hao_noreexec"}] = section{[]byte{1}, 5, 5}
	}
	if err := checkRules(arm); err != nil {
		return nil, "", err
	}
	if _, err := buildVersion(arm, "arm slice"); err != nil { // exactly one (a zippered program is refused)
		return nil, "", err
	}
	record, sig, err := sliceRecord(arm)
	if err != nil {
		return nil, "", err
	}
	sections[sectionKey{"__TEXT", "__hao_slice"}] = section{record, 5, 5}
	info := codesig.InfoOf(arm)
	lv := codesig.LibraryValidated(info)
	hardened := codesig.DyldEnvBlocked(info) || lv

	stubBytes, err := os.ReadFile(m.stub)
	if err != nil {
		return nil, "", err
	}
	own, err := dylibCommands(stubBytes)
	if err != nil {
		return nil, "", err
	}
	ownDeps := map[string]bool{}
	for _, d := range own {
		if d.name != libSystem {
			ownDeps[d.name] = true
		}
	}
	links, skipped, err := nativeDeps(src, arm, hardened, m.x86, ownDeps)
	if err != nil {
		return nil, "", err
	}

	// the stub as the linker made it, from the release's skeleton
	if err := machoMinos(filepath.Join(m.build, "front", "stub.o")); err != nil {
		return nil, "", err
	}
	stubMo, err := thinFile(m.stub)
	if err != nil {
		return nil, "", err
	}
	rp, err := rpathsOf(stubMo, m.stub)
	if err != nil {
		return nil, "", err
	}
	ownRpaths := []string{}
	for _, r := range rp {
		if r != m.build {
			ownRpaths = append(ownRpaths, r)
		}
	}
	if err := pagezeroCheck(arm); err != nil {
		return nil, "", err
	}
	mo, err := fillSkeleton(m.skeletons, sections, work.SHA256(data))
	if err != nil {
		return nil, "", err
	}
	u, err := codesig.StubUUID(data, mo)
	if err != nil {
		return nil, "", err
	}
	if err := codesig.SetUUID(mo, u); err != nil {
		return nil, "", fmt.Errorf("stub-relinked: %w", err)
	}
	if mo, err = applyIdentity(mo, arm, ownRpaths); err != nil {
		return nil, "", err
	}

	// the program's identifier and entitlements, from the signature hao has just checked
	ents := map[string]any{}
	switch {
	case sig.Ents != nil:
		blob := sig.Ents[8:]
		start := bytes.Index(blob, []byte("<?xml"))
		if start < 0 {
			start = bytes.Index(blob, []byte("<plist"))
		}
		if start >= 0 {
			if v, err := codesig.ReadPlist(blob[start:]); err == nil {
				d, ok := v.(map[string]any)
				if !ok {
					return nil, "", errors.New("the program's entitlements are not a dictionary")
				}
				ents = d
			}
		}
	case sig.DEREnts != nil:
		return nil, "", errors.New("the program's entitlements are only in DER form, which is not read here")
	}
	if lv {
		delete(ents, codesig.DyldEnv) // a library-validated program's stub honours no DYLD_* variable
	}
	ents["com.apple.security.cs.allow-jit"] = true
	ents[codesig.DLV] = true

	// dyld ignores DYLD_* variables for the program natively (platform or hardened runtime): the stub gets the
	// hardened runtime, which does the same for it. The kernel's treatment of invalid pages is the program's.
	var options []string
	if hardened {
		options = append(options, "runtime")
	}
	flags, err := cdFlags(arm)
	if err != nil {
		return nil, "", err
	}
	for _, f := range csCopiedFlags {
		if flags&f.bit != 0 {
			options = append(options, f.name)
		}
	}
	// A sandbox the kernel applies at exec may deny the process changing its own code-signing status: such a stub
	// of a program that requires library validation asks for it in its signature.
	sandboxed := false
	for k := range ents {
		sandboxed = sandboxed || k == execSandbox || strings.HasPrefix(k, execSandbox+":")
	}
	if sandboxed && lv {
		options = append(options, "library")
	}

	// Launch and library constraints: the kernel evaluates the stub's signature, so the program's go into it. One
	// codesign cannot express (anything but a constraint of requirements) is refused unless the release names it.
	have, err := codesig.Constraints(arm)
	if err != nil {
		return nil, "", err
	}
	out := &prepared{path: p, src: src, rel: rel, data: data, arm: arm, unsigned: mo, ident: string(sig.Ident), ents: ents,
		options: options, have: have, reqs: map[uint32]map[string]any{}, links: links, skipped: skipped}
	var refused []string
	for _, slot := range slices.Sorted(maps.Keys(have)) {
		d, err := codesig.Constraint(have[slot])
		reqs, isDict := d["reqs"].(map[string]any)
		if err == nil && len(d) == 4 && d["ccat"] == int64(0) && d["comp"] == int64(1) && d["vers"] == int64(1) && isDict {
			out.carried = append(out.carried, slot)
			out.reqs[slot] = reqs
			continue
		}
		dp := pin{codesig.ConstraintSlots[slot], fmt.Sprintf("%x", sig.CDHash), work.SHA256(have[slot])}
		out.dropped = append(out.dropped, dp)
		if !mayDrop[dp] {
			refused = append(refused, dp.slot)
		}
	}
	if len(refused) != 0 {
		return nil, "", fmt.Errorf("its signature has a %s constraint codesign cannot carry into the stub, and "+
			"--allow-dropped-constraints does not name that blob of this build", strings.Join(refused, ", "))
	}
	// what the stub will bind is read before codesign runs, so that a bundle that differs from its signature
	// refuses the program in either order
	if out.bound, err = boundData(src, arm, sections); err != nil {
		return nil, "", err
	}
	return out, "", nil
}

// sign writes the prepared stub into a private folder, has macOS's codesign sign it ad hoc with the program's
// identifier, entitlements, flags and constraints, checks what came out, and binds the bundle's Info.plist and
// resource seal. It gives the signed stub.
func (pr *prepared) sign(ctx context.Context) ([]byte, error) {
	dir, err := codesig.NewPrivate("hao-embed.")
	if err != nil {
		return nil, fatal{err}
	}
	defer dir.Remove()
	entfile, copyPath := filepath.Join(dir.Name, "ents.plist"), filepath.Join(dir.Name, "stub")
	ents, err := codesig.WritePlist(pr.ents)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(entfile, ents, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(copyPath, pr.unsigned, 0o755); err != nil {
		return nil, err
	}
	if err := os.Chmod(copyPath, 0o755); err != nil {
		return nil, err
	}
	files := []string{copyPath, entfile}
	var lc []string
	for _, slot := range pr.carried {
		f := filepath.Join(dir.Name, fmt.Sprintf("constraint-%d.plist", slot))
		text, err := codesig.WritePlist(pr.reqs[slot])
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(f, text, 0o644); err != nil {
			return nil, err
		}
		lc = append(lc, constraintOptions[slot], f)
		files = append(files, f)
	}
	// what codesign is about to read is still what was written here
	for _, f := range files {
		if err := dir.Created(f); err != nil {
			return nil, err
		}
	}
	if err := dir.Check(files...); err != nil {
		return nil, err
	}
	if err := codesig.AdHoc(ctx, copyPath, pr.ident, pr.options, lc, entfile); err != nil {
		return nil, err
	}
	if err := dir.Check(); err != nil {
		return nil, err
	}
	signed, err := os.ReadFile(copyPath)
	if err != nil {
		return nil, err
	}
	got, err := codesig.Constraints(signed)
	if err != nil {
		return nil, err
	}
	want := map[uint32][]byte{}
	for _, k := range pr.carried {
		want[k] = pr.have[k]
	}
	if !maps.EqualFunc(got, want, bytes.Equal) {
		var names []string
		all := map[uint32]bool{}
		for k := range got {
			all[k] = true
		}
		for _, k := range pr.carried {
			all[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(all)) {
			if !bytes.Equal(got[k], pr.have[k]) || (got[k] == nil) != (pr.have[k] == nil) {
				names = append(names, codesig.ConstraintSlots[k])
			}
		}
		return nil, fmt.Errorf("codesign did not seal the program's %s constraint byte for byte", strings.Join(names, ", "))
	}
	slots := map[uint32][]byte{}
	for _, b := range pr.bound {
		slots[b.slot] = b.data
	}
	if len(slots) != 0 {
		if signed, err = codesig.BindSpecialSlots(signed, slots); err != nil {
			return nil, err
		}
	}
	merged, err := codesig.Combine(pr.data, signed, false)
	if err != nil {
		return nil, err
	}
	pr.source, pr.result = work.SHA256(pr.data), work.SHA256(merged)
	pr.data, pr.arm, pr.unsigned = nil, nil, nil // the program is not needed again: 963 of them are not kept
	return signed, nil
}

// fatal is an error that ends the whole run, not one program's stub.
type fatal struct{ error }

// entry is the record of one stub, as hao-embed's manifest.json has it.
func (pr *prepared) entry(stub []byte, x *libraries, tree *Root, root string) (pyjson.Object, error) {
	rel := pr.rel
	if strings.HasPrefix(rel, "..") {
		return nil, fmt.Errorf("not under %s", root)
	}
	u, err := codesig.UUID(stub)
	if err != nil || u == nil {
		return nil, errors.Join(err, errors.New("the signed stub has no LC_UUID"))
	}
	bv, err := buildVersion(stub, "stub")
	if err != nil {
		return nil, err
	}
	platform, ok := platformNames[bv[0]]
	if !ok {
		platform = fmt.Sprint(bv[0])
	}
	keys := slices.Sorted(maps.Keys(pr.ents))
	weak, names := 0, []string{}
	for _, l := range pr.links {
		if l.kind == "weak" {
			weak++
		}
		names = append(names, l.name)
	}
	notLinked := []any{}
	for _, s := range pr.skipped {
		notLinked = append(notLinked, []any{s.name, s.why})
	}
	cf, err := x.coreFoundation(names)
	if err != nil {
		return nil, err
	}
	e := pyjson.Object{{Key: "path", Value: rel}, {Key: "identifier", Value: pr.ident}, {Key: "stub", Value: "stubs/" + stubName(rel)},
		{Key: "stub_sha256", Value: work.SHA256(stub)}, {Key: "source_sha256", Value: pr.source}, {Key: "result_sha256", Value: pr.result},
		{Key: "entitlements", Value: keys}}
	bounds := []any{}
	for _, b := range pr.bound {
		if b.source == "" {
			continue
		}
		o := pyjson.Object{{Key: "slot", Value: -int(b.slot)}, {Key: "sha256", Value: work.SHA256(b.data)}}
		if b.source == infoSection {
			o.Set("section", b.source)
		} else {
			f := tree.Relpath(b.source)
			if strings.HasPrefix(f, "..") {
				return nil, fmt.Errorf("%s is not under %s", b.source, root)
			}
			o.Set("file", f)
		}
		bounds = append(bounds, o)
	}
	e = append(e, pyjson.Object{{Key: "bound", Value: bounds},
		{Key: "uuid", Value: strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16]))},
		{Key: "platform", Value: []any{platform, version(bv[1]), version(bv[2])}},
		{Key: "links", Value: len(pr.links)}, {Key: "weak_links", Value: weak}, {Key: "not_linked", Value: notLinked},
		{Key: "corefoundation", Value: cf}}...)
	if len(pr.carried) != 0 || len(pr.dropped) != 0 {
		carried, dropped := []any{}, []any{}
		for _, k := range pr.carried {
			carried = append(carried, codesig.ConstraintSlots[k])
		}
		for _, d := range pr.dropped {
			dropped = append(dropped, pyjson.Object{{Key: "slot", Value: d.slot}, {Key: "cdhash", Value: d.cdhash}, {Key: "sha256", Value: d.sha256}})
		}
		e.Set("constraints", pyjson.Object{{Key: "carried", Value: carried}, {Key: "dropped", Value: dropped}})
	}
	return e, nil
}

// stubName is the file name of the stub of the program at REL under the root.
func stubName(rel string) string { return work.SHA256([]byte(rel))[:24] + ".stub" }
