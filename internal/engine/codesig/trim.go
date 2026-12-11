package codesig

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"math"
	"os/exec"
	"slices"
	"syscall"
	"time"
)

// TrimSignature gives DATA, a thin Mach-O signed ad hoc, with its signature's reserved space cut to WANT bytes and
// its code-page hashes made again (codesign reserves more on some macOS versions; the signature itself is the
// same). nil if that is not possible.
func TrimSignature(data []byte, want uint64) []byte {
	d := bytes.Clone(data)
	n := uint64(len(d))
	if n < 32 || le.Uint32(d) != Magic64 {
		return nil
	}
	count, at, sig, linkedit := le.Uint32(d[16:]), uint64(32), uint64(0), uint64(0)
	for range count {
		if at+8 > n {
			return nil
		}
		cmd, size := le.Uint32(d[at:]), uint64(le.Uint32(d[at+4:]))
		if cmd == LCCodeSignature {
			sig = at
		} else if cmd == LCSegment64 && bytes.Equal(rstrip(sub(d, at+8, at+24)), []byte("__LINKEDIT")) {
			linkedit = at
		}
		at += size
	}
	if sig == 0 || linkedit == 0 || sig+16 > n || linkedit+56 > n {
		return nil
	}
	off, size := uint64(le.Uint32(d[sig+8:])), uint64(le.Uint32(d[sig+12:]))
	if off+12 > n {
		return nil
	}
	magic, length, blobs := be.Uint32(d[off:]), uint64(be.Uint32(d[off+4:])), uint64(be.Uint32(d[off+8:]))
	if magic != magicEmbeddedSignature || off+size != n || want < length || want > size {
		return nil
	}
	fileoff := le.Uint64(d[linkedit+40:])
	if fileoff > off+want {
		return nil
	}
	filesize := off + want - fileoff
	le.PutUint64(d[linkedit+32:], (filesize+0x3fff)&^0x3fff)
	le.PutUint64(d[linkedit+48:], filesize)
	le.PutUint32(d[sig+12:], uint32(want))
	d = d[:off+want]
	n = uint64(len(d))
	for i := range blobs {
		if off+20+i*8 > n {
			return nil
		}
		slot, blob := be.Uint32(d[off+12+i*8:]), uint64(be.Uint32(d[off+16+i*8:]))
		if !isCDSlot(slot) {
			continue
		}
		cd := off + blob
		if cd+40 > n {
			return nil
		}
		if be.Uint32(d[cd:]) != magicCodeDirectory {
			return nil
		}
		hashes, pages, limit := uint64(be.Uint32(d[cd+16:])), uint64(be.Uint32(d[cd+28:])), uint64(be.Uint32(d[cd+32:]))
		hsize, kind, exponent := uint64(d[cd+36]), d[cd+37], d[cd+39]
		if limit != off || HashSize(kind) == 0 || exponent == 0 {
			return nil
		}
		// The Python goes through as many pages as the CodeDirectory claims, for hours if a damaged one claims
		// 2^32; no signature has more hashes than fit in xnu's largest blob.
		if pages > csMaxBlob/20 {
			return nil
		}
		for q := range pages {
			var full []byte
			// the page [q<<exponent, (q+1)<<exponent), where the shift may pass 64 bits
			start, end := uint64(math.MaxUint64), limit
			if q == 0 {
				start = 0
			} else if exponent < 64 && q <= math.MaxUint64>>exponent {
				start = q << exponent
			}
			if exponent < 64 && q+1 <= math.MaxUint64>>exponent {
				end = min((q+1)<<exponent, limit)
			}
			code := sub(d, start, end)
			switch kind {
			case 1:
				h := sha1.Sum(code)
				full = h[:]
			case 2, 3:
				h := sha256.Sum256(code)
				full = h[:]
			default:
				h := sha512.Sum384(code)
				full = h[:]
			}
			// as Python assigns to a slice: past the end the bytes are added, and a hash shorter or longer than
			// its slot changes the length
			from := min(cd+hashes+q*hsize, uint64(len(d)))
			to := min(max(cd+hashes+(q+1)*hsize, from), uint64(len(d)))
			if h := full[:min(hsize, uint64(len(full)))]; uint64(len(h)) == to-from {
				copy(d[from:to], h)
			} else if to == uint64(len(d)) {
				d = append(d[:from], h...)
			} else {
				d = slices.Concat(d[:from], h, d[to:])
			}
		}
		n = uint64(len(d))
	}
	return d
}

// Pin gives DATA, or the same file with its x86_64 slice's signature reservation at the size whose bytes have the
// sha256 WANT. DATA itself comes back when no trim gives that hash; changed says which.
func Pin(data []byte, want string) (out []byte, changed bool) {
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	if sum(data) == want {
		return data, false
	}
	parts := Slices(data)
	var mo []byte
	n := 0
	for _, p := range parts {
		if p.CPU == CPUX8664 {
			mo, n = p.Data, n+1
		}
	}
	if n != 1 || len(mo) < 32 {
		return data, false
	}
	ncmds, at, off, found := le.Uint32(mo[16:]), uint64(32), uint64(0), false
	for range ncmds {
		if at+8 > uint64(len(mo)) {
			return data, false
		}
		cmd, size := le.Uint32(mo[at:]), uint64(le.Uint32(mo[at+4:]))
		if cmd == LCCodeSignature && at+12 <= uint64(len(mo)) {
			off, found = uint64(le.Uint32(mo[at+8:])), true
		}
		at += size
	}
	if !found || off+8 > uint64(len(mo)) {
		return data, false
	}
	length := (uint64(be.Uint32(mo[off+4:])) + 15) &^ 15
	for _, w := range []uint64{length, length + 16, length + 32} {
		t := TrimSignature(mo, w)
		if t == nil {
			continue
		}
		res := t
		if len(parts) != 1 {
			var err error
			if res, err = ReplaceSlice(data, CPUX8664, t); err != nil {
				continue
			}
		}
		if sum(res) == want {
			return res, true
		}
	}
	return data, false
}

// codesign is macOS's own signer, on every Mac. hao makes no signature itself: the stub's and dyld's signatures must
// be the bytes Apple's signer writes, which the release pins by sha256.
const codesign = "/usr/bin/codesign"

// AdHoc signs the file at PATH ad hoc in place with macOS's codesign: `codesign -s - -f -i IDENT [-o OPTIONS]
// EXTRA... [--entitlements ENTITLEMENTS] PATH`. EXTRA is the launch constraint options with their files.
func AdHoc(ctx context.Context, path, ident string, options []string, extra []string, entitlements string) error {
	argv := []string{"-s", "-", "-f", "-i", ident}
	if len(options) != 0 {
		o := options[0]
		for _, x := range options[1:] {
			o += "," + x
		}
		argv = append(argv, "-o", o)
	}
	argv = append(argv, extra...)
	if entitlements != "" {
		argv = append(argv, "--entitlements", entitlements)
	}
	return Codesign(ctx, append(argv, path)...)
}

// Codesign runs macOS's codesign with ARGS, in a process group of its own that ends with CTX.
func Codesign(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, codesign, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("codesign: %s", bytes.TrimSpace(stderr.Bytes()))
	}
	return nil
}
