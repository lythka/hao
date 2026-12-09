package make

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Signatures are made here, once, when a patch is made: the signed file is the output a patch names, and a user's Mac
// gets its bytes from the patch. macOS's codesign makes them, as it did for the Python engine, so the two agree byte
// for byte; what codesign reserves after the signature is laid out as the image builder's codesign does unless the
// spec says "layout": "host".

// builderReserve is how many bytes the image builder's codesign keeps for a slice's signature. The shared-cache
// builder lays each image out by its __LINKEDIT size, so a tighter signature would move every image of the cache.
const builderReserve = 18000

const (
	csEmbeddedSignature = 0xfade0cc0
	cpuARM64            = 0x100000c
)

type fatPart struct {
	cpu, sub, align uint32
	start, length   int
}

func sliceName(cpu, sub uint32) string {
	switch {
	case cpu == cpuX8664 && sub&0xff == 8:
		return "x86_64h"
	case cpu == cpuX8664:
		return "x86_64"
	case cpu == cpuARM64 && sub&0xff == 2:
		return "arm64e"
	case cpu == cpuARM64:
		return "arm64"
	case cpu == 7:
		return "i386"
	}
	return fmt.Sprintf("%#x", cpu)
}

func isThin(data []byte) bool {
	return len(data) >= 32 && (bytes.Equal(data[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) || bytes.Equal(data[:4], []byte{0xce, 0xfa, 0xed, 0xfe}))
}

// parts lists every Mach-O image of DATA, thin or universal; WIDE says the universal table has 64-bit offsets.
func parts(data []byte) (out []fatPart, wide bool, err error) {
	if isThin(data) {
		return []fatPart{{le.Uint32(data[4:]), le.Uint32(data[8:]), 0, 0, len(data)}}, false, nil
	}
	if len(data) < 8 {
		return nil, false, fmt.Errorf("not a Mach-O")
	}
	magic, count := be.Uint32(data), int(be.Uint32(data[4:]))
	wide = magic == fatMagic64
	stride := 20
	if wide {
		stride = 32
	}
	if magic != fatMagic && !wide || count <= 0 || count > maxFatSlices || 8+count*stride > len(data) {
		return nil, false, fmt.Errorf("not a Mach-O or universal file")
	}
	for i := range count {
		at := 8 + i*stride
		p := fatPart{cpu: be.Uint32(data[at:]), sub: be.Uint32(data[at+4:])}
		var s, l uint64
		if wide {
			s, l, p.align = be.Uint64(data[at+8:]), be.Uint64(data[at+16:]), be.Uint32(data[at+24:])
		} else {
			s, l, p.align = uint64(be.Uint32(data[at+8:])), uint64(be.Uint32(data[at+12:])), be.Uint32(data[at+16:])
		}
		if s > uint64(len(data)) || l > uint64(len(data))-s || l < 32 || p.align > 24 {
			return nil, false, fmt.Errorf("universal slice past the end of the file")
		}
		p.start, p.length = int(s), int(l)
		out = append(out, p)
	}
	return out, wide, nil
}

// signature is where a slice's signature is in the file: its start, its declared size and the end of its last blob.
type signature struct{ offset, size, blobs int }

// signatureOf finds the embedded signature of the image at P; ok is false for an unsigned one.
func signatureOf(data []byte, p fatPart) (sig signature, ok bool, err error) {
	bad := fmt.Errorf("%s: its signature cannot be read", sliceName(p.cpu, p.sub))
	s := data[p.start : p.start+p.length]
	at := 28
	if le.Uint32(s) == mhMagic64 {
		at = 32
	}
	ncmds := int(le.Uint32(s[16:]))
	for range ncmds {
		if at+8 > len(s) {
			return sig, false, bad
		}
		cmd, size := le.Uint32(s[at:]), int(le.Uint32(s[at+4:]))
		if size < 8 || size > len(s)-at {
			return sig, false, bad
		}
		if cmd == lcCodeSig {
			if size < 16 {
				return sig, false, bad
			}
			off, n := int(le.Uint32(s[at+8:])), int(le.Uint32(s[at+12:]))
			if off > len(s) || n > len(s)-off || n < 12 {
				return sig, false, bad
			}
			blob := s[off : off+n]
			count := int(be.Uint32(blob[8:]))
			if be.Uint32(blob) != csEmbeddedSignature || count > (n-12)/8 {
				return sig, false, bad
			}
			end := 12 + 8*count
			for i := range count {
				o := int(be.Uint32(blob[12+8*i+4:]))
				if o > n-8 {
					return sig, false, bad
				}
				l := int(be.Uint32(blob[o+4:]))
				if l > n-o {
					return sig, false, bad
				}
				end = max(end, o+l)
			}
			return signature{p.start + off, n, end}, true, nil
		}
		at += size
	}
	return sig, false, nil
}

// builderLayout refills what codesign reserved after each slice's blobs with the bytes the file had there before
// signing (zeros past its end), as the image builder's codesign leaves them.
func builderLayout(signed, before []byte) ([]byte, error) {
	ps, _, err := parts(signed)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(signed)
	for _, p := range ps {
		sig, ok, err := signatureOf(signed, p)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		for i := sig.offset + sig.blobs; i < sig.offset+sig.size; i++ {
			out[i] = 0
			if i < len(before) {
				out[i] = before[i]
			}
		}
	}
	return out, nil
}

func run(ctx context.Context, name string, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

// SignFile signs DATA ad hoc as SIGN says, once. ORIGINAL is the file before the edits, for a preserved identifier;
// ENTITLEMENTS is the signed file sign.entitlements_from names. With sign.slice only that slice of a universal file is
// signed and every other slice is kept byte for byte.
func SignFile(ctx context.Context, data []byte, sign *Sign, original, entitlements []byte) ([]byte, error) {
	if sign.Slice == "" {
		return signOne(ctx, data, sign, original, entitlements)
	}
	if isThin(data) {
		ps, _, _ := parts(data)
		if name := sliceName(ps[0].cpu, ps[0].sub); name != sign.Slice {
			return nil, fmt.Errorf("a thin %s file, not %s", name, sign.Slice)
		}
		return signOne(ctx, data, sign, original, entitlements)
	}
	ps, wide, err := parts(data)
	if err != nil {
		return nil, err
	}
	hit := -1
	for i, p := range ps {
		if sliceName(p.cpu, p.sub) == sign.Slice {
			if hit >= 0 {
				return nil, fmt.Errorf("more than one %s slice", sign.Slice)
			}
			hit = i
		}
	}
	if hit < 0 {
		return nil, fmt.Errorf("no %s slice", sign.Slice)
	}
	before := original
	if os, _, err := parts(original); err == nil && !isThin(original) {
		for _, p := range os {
			if sliceName(p.cpu, p.sub) == sign.Slice {
				before = original[p.start : p.start+p.length]
				break
			}
		}
	}
	blobs := make([][]byte, len(ps))
	for i, p := range ps {
		blobs[i] = data[p.start : p.start+p.length]
	}
	if blobs[hit], err = signOne(ctx, blobs[hit], sign, before, entitlements); err != nil {
		return nil, err
	}
	return fatJoin(ps, blobs, wide), nil
}

// fatJoin lays a universal file out again: each slice at the next offset its alignment allows, in table order.
func fatJoin(ps []fatPart, blobs [][]byte, wide bool) []byte {
	entry := 20
	magic := uint32(fatMagic)
	if wide {
		entry, magic = 32, fatMagic64
	}
	table := make([]byte, 8+entry*len(ps))
	be.PutUint32(table, magic)
	be.PutUint32(table[4:], uint32(len(ps)))
	at := len(table)
	starts := make([]int, len(ps))
	for i, p := range ps {
		unit := 1 << p.align
		start := (at + unit - 1) / unit * unit
		starts[i] = start
		row := table[8+i*entry:]
		be.PutUint32(row, p.cpu)
		be.PutUint32(row[4:], p.sub)
		if wide {
			be.PutUint64(row[8:], uint64(start))
			be.PutUint64(row[16:], uint64(len(blobs[i])))
			be.PutUint32(row[24:], p.align)
		} else {
			be.PutUint32(row[8:], uint32(start))
			be.PutUint32(row[12:], uint32(len(blobs[i])))
			be.PutUint32(row[16:], p.align)
		}
		at = start + len(blobs[i])
	}
	out := make([]byte, at)
	copy(out, table)
	for i, b := range blobs {
		copy(out[starts[i]:], b)
	}
	return out
}

func signOne(ctx context.Context, data []byte, sign *Sign, original, entitlements []byte) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "hao-sign-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	file := func(name string, b []byte) (string, error) {
		path := filepath.Join(tmp, name)
		return path, os.WriteFile(path, b, 0o600)
	}
	args := []string{"-f", "-s", "-"}
	var keep []string
	for _, p := range sign.Preserve {
		if p != "identifier" {
			keep = append(keep, p)
		}
	}
	switch {
	case sign.Identifier != "":
		args = append(args, "-i", sign.Identifier)
	case slices.Contains(sign.Preserve, "identifier"):
		path, err := file("original", original)
		if err != nil {
			return nil, err
		}
		_, shown, _ := run(ctx, "codesign", "-dv", path)
		existing := ""
		for _, line := range strings.Split(string(shown), "\n") {
			if v, ok := strings.CutPrefix(line, "Identifier="); ok && existing == "" {
				existing = v
			}
		}
		if existing == "" {
			return nil, fmt.Errorf("sign preserves the identifier, but the input file has none")
		}
		args = append(args, "-i", existing)
	}
	if keep != nil {
		args = append(args, "--preserve-metadata="+strings.Join(keep, ","))
	}
	if sign.EntitlementsFrom != nil {
		if entitlements == nil {
			return nil, fmt.Errorf("sign takes its entitlements from another file, and it was not given")
		}
		src, err := file("entitlements-source", entitlements)
		if err != nil {
			return nil, err
		}
		xml, stderr, err := run(ctx, "codesign", "-d", "--entitlements", "-", "--xml", src)
		if err != nil || len(bytes.TrimSpace(xml)) == 0 {
			return nil, fmt.Errorf("the file sign takes its entitlements from has none (%.200s)", bytes.TrimSpace(stderr))
		}
		ents, err := file("entitlements.plist", xml)
		if err != nil {
			return nil, err
		}
		args = append(args, "--entitlements", ents)
	}
	builder := sign.Layout != "host"
	if builder {
		args = append(args, "--signature-size", fmt.Sprint(builderReserve))
	}
	path, err := file("file", data)
	if err != nil {
		return nil, err
	}
	if _, stderr, err := run(ctx, "codesign", append(args, path)...); err != nil {
		return nil, fmt.Errorf("codesign failed: %.200s", bytes.TrimSpace(stderr))
	}
	signed, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if builder {
		return builderLayout(signed, data)
	}
	return signed, nil
}
