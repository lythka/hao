// Package aot keeps the hao runtime's AOT caches true to the System they are installed on. The payload's caches were
// made from the programs as Apple signed them; a recipe that signs a program again after the payload is installed
// (Control Center's guards, the native identities) gives it another cdhash, and the runtime then ignores its cache and
// makes it again on the first boot. Look finds those caches; the assembler makes them again with the System's own
// generator (usr/libexec/hao --aot), which writes every header itself.
//
// The header is hao-runtime's include/hao/aot.h: magic "HAOAOT2", version 10 and size 144 at 8 and 12, the guest's
// LC_UUID at 16, the generating libhao's at 32, the kind of code identity at 96 (1: cdhash), its hash type at 100, the
// cdhash at 104 and the CPU profile at 136.
package aot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// Where the runtime keeps its list, its caches, its generator and its libraries, in the System.
const (
	List = "usr/lib/hao/aot-list"
	Dir  = "usr/lib/hao/aot"
	Tool = "usr/libexec/hao"
	Lib  = "usr/lib/hao"
)

const (
	headerSize  = 144
	idCDHash    = 1
	cpuBaseline = 0x1f // aes, pclmul, avx, f16c, rdrand: every supported Mac (the payload's --cpu=baseline)
)

// Program is a listed program whose cache is made again.
type Program struct {
	Path string // in the System, as aot-list names it
	UUID string // its arm64 slice's LC_UUID, hex: the cache is Dir/UUID.aot
	Why  string
}

// Survey is what Look found among the listed programs.
type Survey struct {
	Listed   int
	Valid    int       // a cache the runtime takes as it is
	Stale    []Program // a cache bound to another program, signature, libhao or CPU
	Missing  []Program // no cache
	Native   int       // no arm64 slice: nothing to cache
	Absent   int       // listed, not in this System
	Unsigned int       // an arm64 slice without a signature: never cached in a System folder
	Again    int       // listed again under another path: one file, one cache
}

// Line is the survey in one line for the build's log.
func (s Survey) Line() string {
	return fmt.Sprintf("AOT caches: %d programs listed, %d valid, %d stale, %d missing, %d native, %d not here, %d unsigned, %d listed twice",
		s.Listed, s.Valid, len(s.Stale), len(s.Missing), s.Native, s.Absent, s.Unsigned, s.Again)
}

// Look reads every program usr/lib/hao/aot-list names in SYS and the cache of its arm64 slice, and says which caches
// the runtime would not take: as checkAOTCaches keeps them (this libhao, a cdhash identity, the baseline CPU), and bound
// to the cdhash the program has now. A System without the list has nothing to look at.
func Look(ctx context.Context, rep *work.Report, sys *os.Root) (Survey, error) {
	var s Survey
	list, err := sys.ReadFile(List)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	gen, err := libhaoUUID(sys)
	if err != nil {
		return s, err
	}
	var paths []string
	sc := bufio.NewScanner(bytes.NewReader(list))
	for sc.Scan() {
		if p := strings.TrimRight(sc.Text(), "\r"); p != "" && p[0] != '#' {
			paths = append(paths, strings.TrimPrefix(p, "/"))
		}
	}
	s.Listed = len(paths)
	if rep != nil {
		rep.PhaseOf("checking", "programs", int64(len(paths)))
	}
	seen := map[string]bool{} // a file listed under two paths has one cache
	for _, rel := range paths {
		if err := context.Cause(ctx); err != nil {
			return s, err
		}
		if err := s.look(sys, rel, gen, seen); err != nil {
			return s, fmt.Errorf("%s: %w", rel, err)
		}
		if rep != nil {
			rep.Add(1)
		}
	}
	return s, nil
}

func (s *Survey) look(sys *os.Root, rel, gen string, seen map[string]bool) error {
	if st, err := sys.Lstat(rel); err != nil || !st.Mode().IsRegular() {
		s.Absent++ // the runtime counts it "listed but not present"
		return nil
	}
	data, err := sys.ReadFile(rel)
	if err != nil {
		return err
	}
	arm := guestSlice(codesig.Slices(data))
	if arm == nil {
		s.Native++
		return nil
	}
	u, err := codesig.UUID(arm)
	if err != nil || u == nil {
		return fmt.Errorf("its arm64 slice has no LC_UUID")
	}
	uuid := hex.EncodeToString(u)
	if seen[uuid] {
		s.Again++
		return nil
	}
	seen[uuid] = true
	off, size, signed, err := codesig.SignatureRange(arm)
	if err != nil {
		return err
	}
	if !signed || size == 0 || uint64(off)+uint64(size) > uint64(len(arm)) {
		s.Unsigned++
		return nil
	}
	sig, err := codesig.Parse(arm[off : off+size])
	if err != nil {
		return fmt.Errorf("its signature: %w", err)
	}
	h, err := header(sys, uuid)
	if errors.Is(err, fs.ErrNotExist) {
		s.Missing = append(s.Missing, Program{rel, uuid, "no cache"})
		return nil
	}
	if err != nil {
		return err
	}
	if why := h.differs(uuid, gen, sig.HashType, sig.CDHash); why != "" {
		s.Stale = append(s.Stale, Program{rel, uuid, why})
		return nil
	}
	s.Valid++
	return nil
}

// guestSlice is the slice hao runs and binds a cache to, as hao-runtime's hao_macho_choose_slice picks it: plain
// arm64e (no capability bits but the ABI's 0x80000000) before an arm64e with others (arm64e.x1), before arm64; the
// first of its rank. Nil without an arm64 slice.
func guestSlice(slices []codesig.Slice) []byte {
	const mask, arm64e = 0xff000000, 2
	best, rank := []byte(nil), 0
	for _, sl := range slices {
		if sl.CPU != codesig.CPUARM64 {
			continue
		}
		r := 1
		if sl.Sub&^mask == arm64e {
			r = 2
			if caps := sl.Sub & mask; caps == 0 || caps == 0x80000000 {
				r = 3
			}
		}
		if r > rank {
			best, rank = sl.Data, r
		}
	}
	return best
}

// Header is the part of a cache's header that says what it belongs to.
type Header []byte

func header(sys *os.Root, uuid string) (Header, error) {
	f, err := sys.Open(path.Join(Dir, uuid+".aot"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s.aot is not a file", uuid)
	}
	h := make([]byte, headerSize)
	if _, err := io.ReadFull(f, h); err != nil {
		return Header(h[:0]), nil // too short: stale
	}
	return h, nil
}

// differs says why the cache with header H is not the one for the guest UUID signed with the cdhash CDHASH of hash type
// HASHTYPE, under the libhao GEN; "" when it is.
func (h Header) differs(uuid, gen string, hashType uint8, cdhash []byte) string {
	le := binary.LittleEndian
	switch {
	case len(h) < headerSize || string(h[:8]) != "HAOAOT2\x00" || le.Uint32(h[8:]) != 10 || le.Uint32(h[12:]) != headerSize:
		return "not a cache of this format"
	case hex.EncodeToString(h[16:32]) != uuid:
		return "made for another program"
	case hex.EncodeToString(h[32:48]) != gen:
		return "made by another libhao"
	case le.Uint32(h[96:]) != idCDHash:
		return "not bound to a cdhash"
	case le.Uint64(h[136:])&^cpuBaseline != 0:
		return "made for a newer CPU"
	case le.Uint32(h[100:]) != uint32(hashType) || !bytes.Equal(h[104:124], cdhash):
		return fmt.Sprintf("bound to cdhash %x, the program is signed %x", h[104:124], cdhash)
	}
	return ""
}

// libhaoUUID is the LC_UUID of the System's libhao: the generator every cache must name.
func libhaoUUID(sys *os.Root) (string, error) {
	mo, err := sys.ReadFile(path.Join(Lib, "libhao.dylib"))
	if err != nil {
		return "", err
	}
	for _, sl := range codesig.Slices(mo) {
		if sl.CPU == codesig.CPUX8664 {
			if u, err := codesig.UUID(sl.Data); err == nil && u != nil {
				return hex.EncodeToString(u), nil
			}
		}
	}
	return "", errors.New(Lib + "/libhao.dylib has no x86_64 LC_UUID")
}

// Install puts the caches the generator wrote into FROM (a folder of root's) into the System in place of the old ones:
// each a new file renamed over the old, as the runtime replaces its caches, with the generator's mode. An old mapped-code
// pair of a program made again goes: it belonged to the old cache.
func Install(sys *os.Root, from string, made []Program) error {
	src, err := os.OpenRoot(from)
	if err != nil {
		return err
	}
	defer src.Close()
	for _, p := range made {
		name := p.UUID + ".aot"
		data, err := src.ReadFile(name)
		if err != nil {
			return fmt.Errorf("%s: the generator wrote no %s: %w", p.Path, name, err)
		}
		st, err := src.Stat(name)
		if err != nil {
			return err
		}
		tmp := path.Join(Dir, "."+name+".new")
		_ = sys.Remove(tmp)
		f, err := sys.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm()&0o755)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
		if err := sys.Chmod(tmp, st.Mode().Perm()&0o755); err != nil {
			return err
		}
		for _, old := range []string{p.UUID + ".aot9", p.UUID + ".aot9.sha256"} {
			if err := sys.Remove(path.Join(Dir, old)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := sys.Rename(tmp, path.Join(Dir, name)); err != nil {
			return err
		}
	}
	return nil
}
