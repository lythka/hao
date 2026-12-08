package dsc

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// codesign is macOS's signer. Its ad hoc signature names the file (the identifier is the file's name), so a file is
// signed under the name it is installed with.
const codesign = "/usr/bin/codesign"

// Sign signs the cut library FILE ad hoc with macOS's codesign and brings the signature to the one form hao's rows pin
// (Pin), whichever macOS signed it.
func Sign(ctx context.Context, file string) error {
	cmd := exec.CommandContext(ctx, codesign, "-f", "-s", "-", file)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("codesign: %w: %s", err, bytes.TrimSpace(out))
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	pinned, err := Pin(data)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if bytes.Equal(pinned, data) {
		return nil
	}
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(pinned)
	return errors.Join(err, f.Close())
}

const (
	superBlob     = 0xfade0cc0
	codeDirectory = 0xfade0c02
)

// Pin gives DATA, a thin 64-bit Mach-O that codesign has just signed ad hoc, the same bytes whichever macOS signed it.
// codesign on macOS 26 keeps about 18 KB of zeros after the signature where codesign on macOS 27 keeps none; that size
// is in the signature's load command and in __LINKEDIT, which the first page's hash covers, so one library signed on two
// Macs gave two files. Here the signature ends with its blobs, on a 16-byte line; __LINKEDIT ends with it; and every
// page hash is made again. The blobs themselves are codesign's and stay as they are.
func Pin(data []byte) ([]byte, error) {
	data = bytes.Clone(data)
	if len(data) < 32 || le.Uint32(data) != macho.Magic64 {
		return nil, errors.New("expected a thin 64-bit Mach-O")
	}
	at, linkedit, signature := uint64(32), uint64(0), uint64(0)
	for i := uint32(0); i < le.Uint32(data[16:]); i++ {
		head, ok := part(data, at, 8)
		if !ok || le.Uint32(head[4:]) < 8 {
			return nil, errors.New("the load commands are cut short")
		}
		switch cmd := le.Uint32(head); {
		case cmd == uint32(macho.LoadCmdSegment64) && at+72 <= uint64(len(data)) && cstr(data[at+8:at+24]) == "__LINKEDIT":
			linkedit = at
		case cmd == lcCodeSignature:
			signature = at
		}
		at += uint64(le.Uint32(head[4:]))
	}
	if linkedit == 0 || signature == 0 || signature+16 > uint64(len(data)) {
		return nil, errors.New("no __LINKEDIT or no signature")
	}
	be := binary.BigEndian
	offset, size := uint64(le.Uint32(data[signature+8:])), uint64(le.Uint32(data[signature+12:]))
	head, ok := part(data, offset, 12)
	if !ok {
		return nil, errors.New("the signature is not a superblob at the end of the file")
	}
	length, count := uint64(be.Uint32(head[4:])), uint64(be.Uint32(head[8:]))
	if be.Uint32(head) != superBlob || length > size || offset+size != uint64(len(data)) {
		return nil, errors.New("the signature is not a superblob at the end of the file")
	}
	for _, b := range data[offset+length:] {
		if b != 0 {
			return nil, errors.New("the bytes after the signature blobs are not zeros")
		}
	}
	fileoff := le.Uint64(data[linkedit+40:])
	size = (length + 15) &^ 15
	if offset+size > uint64(len(data)) || offset < fileoff {
		return nil, errors.New("the signature is not a superblob at the end of the file")
	}
	data = data[:offset+size]
	le.PutUint32(data[signature+12:], uint32(size))
	filesize := offset + size - fileoff
	le.PutUint64(data[linkedit+32:], (filesize+0x3fff)&^0x3fff) // vmsize
	le.PutUint64(data[linkedit+48:], filesize)
	for i := uint64(0); i < count; i++ {
		entry, ok := part(data, offset+12+8*i, 8)
		if !ok {
			return nil, errors.New("the signature's index is cut short")
		}
		cd := offset + uint64(be.Uint32(entry[4:]))
		magic, ok := part(data, cd, 4)
		if !ok {
			return nil, errors.New("a signature blob is outside the file")
		}
		if be.Uint32(magic) != codeDirectory {
			continue
		}
		dir, ok := part(data, cd, 40)
		if !ok {
			return nil, errors.New("the CodeDirectory is cut short")
		}
		hashOffset, slots, limit := uint64(be.Uint32(dir[16:])), uint64(be.Uint32(dir[28:])), uint64(be.Uint32(dir[32:]))
		hashSize, hashType, pageShift := uint64(dir[36]), dir[37], dir[39]
		var hash func([]byte) []byte
		switch hashType {
		case 1:
			hash = func(b []byte) []byte { s := sha1.Sum(b); return s[:] }
		case 2:
			hash = func(b []byte) []byte { s := sha256.Sum256(b); return s[:] }
		}
		if hash == nil || limit != offset {
			return nil, fmt.Errorf("unexpected CodeDirectory (hash type %d, code limit %d)", hashType, limit)
		}
		page := limit
		if pageShift != 0 {
			if pageShift > 30 {
				return nil, fmt.Errorf("unexpected CodeDirectory (page size 2^%d)", pageShift)
			}
			page = 1 << pageShift
		}
		if page == 0 || slots != (limit+page-1)/page {
			return nil, errors.New("CodeDirectory slot count does not cover the code")
		}
		for slot := uint64(0); slot < slots; slot++ {
			to, ok := part(data, cd+hashOffset+slot*hashSize, hashSize)
			if !ok {
				return nil, errors.New("the CodeDirectory's hashes are outside the file")
			}
			digest := hash(data[slot*page : min((slot+1)*page, limit)])
			if hashSize > uint64(len(digest)) {
				return nil, fmt.Errorf("unexpected CodeDirectory (hash size %d)", hashSize)
			}
			copy(to, digest[:hashSize])
		}
	}
	return data, nil
}
