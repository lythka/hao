package image

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/core/plist"
	"github.com/lythka/hao/core/producer"
)

func rebindMachOKextSymbol(raw []byte, oldSym, newSym string) ([]byte, bool, error) {
	if len(raw) < 32 {
		return nil, false, errors.New("Mach-O kext binary is truncated")
	}
	le := binary.LittleEndian
	magic, filetype := le.Uint32(raw[0:4]), le.Uint32(raw[12:16])
	ncmds, sizeofcmds := le.Uint32(raw[16:20]), le.Uint32(raw[20:24])
	if magic != 0xFEEDFACF || filetype != 11 {
		return nil, false, fmt.Errorf("expected 64-bit MH_KEXT_BUNDLE Mach-O, got magic=%#x filetype=%d", magic, filetype)
	}
	data := bytes.Clone(raw)
	pos := 32
	linkeditPos, symtabPos, csPos := -1, -1, -1
	var csCmdSize, csDataOff uint32
	for idx := uint32(0); idx < ncmds; idx++ {
		if pos+8 > len(data) {
			return nil, false, errors.New("truncated Mach-O load commands")
		}
		cmd, cmdSize := le.Uint32(data[pos:pos+4]), le.Uint32(data[pos+4:pos+8])
		if cmdSize < 8 || pos+int(cmdSize) > len(data) {
			return nil, false, errors.New("invalid Mach-O load command size")
		}
		switch cmd {
		case 0x19:
			if cmdSize >= 72 && string(bytes.TrimRight(data[pos+8:pos+24], "\x00")) == "__LINKEDIT" {
				linkeditPos = pos
			}
		case 0x2:
			if cmdSize >= 24 {
				symtabPos = pos
			}
		case 0x1D:
			if idx != ncmds-1 || cmdSize < 16 {
				return nil, false, errors.New("LC_CODE_SIGNATURE is not the final load command")
			}
			csPos, csCmdSize, csDataOff = pos, cmdSize, le.Uint32(data[pos+8:pos+12])
		}
		pos += int(cmdSize)
	}
	if linkeditPos < 0 || symtabPos < 0 {
		return nil, false, errors.New("Mach-O kext missing __LINKEDIT or LC_SYMTAB")
	}
	symoff := le.Uint32(data[symtabPos+8 : symtabPos+12])
	nsyms := le.Uint32(data[symtabPos+12 : symtabPos+16])
	stroff := le.Uint32(data[symtabPos+16 : symtabPos+20])
	strsize := le.Uint32(data[symtabPos+20 : symtabPos+24])
	if uint64(stroff)+uint64(strsize) > uint64(len(data)) {
		return nil, false, errors.New("LC_SYMTAB string table out of bounds")
	}
	var matches []uint32
	already := 0
	for i := uint32(0); i < nsyms; i++ {
		entOff := symoff + i*16
		if uint64(entOff)+16 > uint64(len(data)) {
			return nil, false, errors.New("LC_SYMTAB entry out of bounds")
		}
		nStrx := le.Uint32(data[entOff : entOff+4])
		nType := data[entOff+4]
		if (nType&0x0E) == 0 && nStrx > 0 && nStrx < strsize {
			start := int(stroff + nStrx)
			endRel := bytes.IndexByte(data[start:int(stroff+strsize)], 0)
			if endRel < 0 {
				continue
			}
			switch string(data[start : start+endRel]) {
			case oldSym:
				matches = append(matches, entOff)
			case newSym:
				already++
			}
		}
	}
	if len(matches) == 0 {
		if already > 0 {
			return data, false, nil
		}
		return nil, false, fmt.Errorf("undefined symbol %q not found in Mach-O symbol table", oldSym)
	}
	if csPos >= 0 {
		if csDataOff < stroff+strsize {
			return nil, false, errors.New("LC_CODE_SIGNATURE overlaps LC_SYMTAB string table")
		}
		clear(data[csPos : csPos+int(csCmdSize)])
		le.PutUint32(data[16:20], ncmds-1)
		le.PutUint32(data[20:24], sizeofcmds-csCmdSize)
		data = data[:csDataOff]
	} else if int(stroff+strsize) != len(data) {
		return nil, false, errors.New("LC_SYMTAB string table does not end at EOF")
	}
	newStrx := uint32(len(data)) - stroff
	rawNew := append([]byte(newSym), 0)
	padLen := (16 - (len(data)+len(rawNew))%16) % 16
	data = append(data, rawNew...)
	data = append(data, make([]byte, padLen)...)
	for _, entOff := range matches {
		le.PutUint32(data[entOff:entOff+4], newStrx)
	}
	le.PutUint32(data[symtabPos+20:symtabPos+24], uint32(len(data))-stroff)
	leFileOff := le.Uint64(data[linkeditPos+40 : linkeditPos+48])
	newFileSize := uint64(len(data)) - leFileOff
	newVMSize := (newFileSize + 0xFFF) &^ 0xFFF
	le.PutUint64(data[linkeditPos+32:linkeditPos+40], newVMSize)
	le.PutUint64(data[linkeditPos+48:linkeditPos+56], newFileSize)
	return data, true, nil
}

func applySymbolRebind(sys *os.Root, uid, gid int, spec producer.HardwareSymbolRebind) error {
	bundleRel := strings.TrimLeft(path.Clean("/"+spec.Bundle), "/")
	exeRel := path.Join(bundleRel, strings.TrimLeft(spec.Executable, "/"))
	raw, err := sys.ReadFile(exeRel)
	if err != nil {
		return fmt.Errorf("kext executable missing for symbol rebind (%s): %w", exeRel, err)
	}
	updated, changed, err := rebindMachOKextSymbol(raw, spec.From, spec.To)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	f, err := sys.OpenFile(exeRel, os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	_, werr := f.Write(updated)
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	_ = sys.RemoveAll(path.Join(bundleRel, "Contents/_CodeSignature"))
	bundleAbs := filepath.Join(sys.Name(), filepath.FromSlash(bundleRel))
	signArgs := []string{"-f", "-s", "-"}
	if infoRaw, ierr := sys.ReadFile(path.Join(bundleRel, "Contents/Info.plist")); ierr == nil {
		if root, _, perr := plist.ReadPlist(infoRaw); perr == nil {
			if d, ok := root.(*plist.PlistDict); ok {
				if bid, _ := d.Get("CFBundleIdentifier"); bid != nil {
					if s, ok := bid.(string); ok && s != "" {
						signArgs = append(signArgs, "-i", s)
					}
				}
			}
		}
		signArgs = append(signArgs, bundleAbs)
	} else {
		signArgs = append(signArgs, filepath.Join(sys.Name(), filepath.FromSlash(exeRel)))
	}
	if out, cerr := exec.Command("/usr/bin/codesign", signArgs...).CombinedOutput(); cerr != nil {
		return fmt.Errorf("codesign rebound kext %s: %w: %s", bundleRel, cerr, strings.TrimSpace(string(out)))
	}
	return errors.Join(sys.Chmod(exeRel, 0o755), sys.Chown(exeRel, uid, gid))
}
