package opencore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/apple27"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
	"howett.net/plist"
)

// The Go form of patches/hao-opencore/src/amfi_dyld.py and of the boot arguments apply.sh sets with it. With SIP's
// filesystem bit allowed AMFI counts no program as hardened, so dyld would honour DYLD_INSERT_LIBRARIES in hardened
// programs. One Kernel.Patch, bound to the linked collection's AMFI and Darwin version, makes the hardened runtime count
// again inside the dyld policy only. Nothing here is a parameter: the member, the site, the replacement and the
// arguments are the constants below.

const bootKC = "System/Library/KernelCollections/BootKernelExtensions.kc"
const amfiMember = "com.apple.driver.AppleMobileFileIntegrity"
const amfiKernel = "com.apple.kernel"
const amfiComment = "hao: hardened programs keep the dyld environment policy (AMFI)"
const amfiCall = 12 // offset of the call in the site

// xor r12d,r12d; mov ecx,0; test eax,eax; je +0xb; call hardeningEnabled; movzx ecx,al; shl ecx,7;
// mov eax,0xffffff7f; and eax,[rbx]; or eax,ecx; mov [rbx],eax   (state bit 0x80: "hardened")
var (
	amfiSiteHead = []byte{0x45, 0x31, 0xe4, 0xb9, 0, 0, 0, 0, 0x85, 0xc0, 0x74, 0x0b, 0xe8}
	amfiSiteTail = []byte{0x0f, 0xb6, 0xc8, 0xc1, 0xe1, 0x07, 0xb8, 0x7f, 0xff, 0xff, 0xff, 0x23, 0x03, 0x09, 0xc8, 0x89, 0x03}
	amfiCallTrue = []byte{0xb0, 0x01, 0x0f, 0x1f, 0x00} // mov al,1; nop dword [rax]
	// push rbp; mov rbp,rsp; cmp dword [rip+X],0; je +4; mov al,1; pop rbp; ret; pop rbp; jmp ...
	amfiEnabledHead = []byte{0x55, 0x48, 0x89, 0xe5, 0x83, 0x3d}
	amfiEnabledTail = []byte{0x00, 0x74, 0x04, 0xb0, 0x01, 0x5d, 0xc3, 0x5d}
	amfiDarwin      = regexp.MustCompile(`Darwin Kernel Version ([0-9]+\.[0-9]+\.[0-9]+):`)
)

const amfiSiteLen = 13 + 4 + 17

// amfiRefused is a refusal: the collection is not one the patch is known to fit. The configuration is unchanged.
type amfiRefused string

func (e amfiRefused) Error() string { return string(e) }

func amfiRefuse(format string, a ...any) error { return amfiRefused(fmt.Sprintf(format, a...)) }

// amfiSegment is one LC_SEGMENT_64 of a fileset member.
type amfiSegment struct{ addr, size, fileoff, filesize uint64 }

// amfiEntry is one fileset entry: its UUID and its segments in load-command order.
type amfiEntry struct {
	uuid     []byte
	names    []string
	segments map[string]amfiSegment
}

// amfiCommands lists the load commands of the thin x86_64 Mach-O header at OFFSET as (command, position, length).
func amfiCommands(data []byte, offset uint64) ([][3]uint64, error) {
	u := binary.LittleEndian.Uint32
	if offset > uint64(len(data)) || uint64(len(data))-offset < 32 || u(data[offset:]) != 0xfeedfacf || u(data[offset+4:]) != 0x1000007 {
		return nil, amfiRefuse("no thin x86_64 Mach-O header at %#x", offset)
	}
	count, size := u(data[offset+16:]), uint64(u(data[offset+20:]))
	pos, end := offset+32, offset+32+size
	var out [][3]uint64
	for range count {
		if pos+8 > uint64(len(data)) {
			return nil, amfiRefuse("bad load command size at %#x", pos)
		}
		cmd, length := u(data[pos:]), uint64(u(data[pos+4:]))
		if length < 8 || pos+length > end {
			return nil, amfiRefuse("bad load command size at %#x", pos)
		}
		out = append(out, [3]uint64{uint64(cmd), pos, length})
		pos += length
	}
	return out, nil
}

func amfiName(b []byte) (string, error) {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	if !utf8.Valid(b) {
		return "", amfiRefuse("a name in the collection is not text")
	}
	return string(b), nil
}

// amfiSlice is data[from:to] as Python slices it: cut at the end of the data.
func amfiSlice(data []byte, from, to uint64) []byte {
	n := uint64(len(data))
	from, to = min(from, n), min(to, n)
	if from >= to {
		return nil
	}
	return data[from:to]
}

func amfiReadEntry(data []byte, name string, offset uint64) (*amfiEntry, error) {
	cmds, err := amfiCommands(data, offset)
	if err != nil {
		return nil, err
	}
	e := &amfiEntry{segments: map[string]amfiSegment{}}
	for _, c := range cmds {
		p := c[1]
		switch c[0] {
		case 0x19:
			label, err := amfiName(amfiSlice(data, p+8, p+24))
			if err != nil {
				return nil, err
			}
			if _, ok := e.segments[label]; ok {
				return nil, amfiRefuse("%s: duplicate segment %s", name, label)
			}
			if p+56 > uint64(len(data)) {
				return nil, amfiRefuse("bad load command size at %#x", p)
			}
			q := binary.LittleEndian.Uint64
			e.segments[label] = amfiSegment{q(data[p+24:]), q(data[p+32:]), q(data[p+40:]), q(data[p+48:])}
			e.names = append(e.names, label)
		case 0x1b:
			e.uuid = amfiSlice(data, p+8, p+24)
		}
	}
	return e, nil
}

// amfiCollection reads the fileset entries the patch needs: AMFI and the kernel (for the Darwin version).
func amfiCollection(data []byte) (amfi *amfiEntry, darwin string, err error) {
	cmds, err := amfiCommands(data, 0)
	if err != nil {
		return nil, "", err
	}
	members := map[string]*amfiEntry{}
	for _, c := range cmds {
		if c[0] != 0x80000035 {
			continue
		}
		p, length := c[1], c[2]
		if p+28 > uint64(len(data)) {
			return nil, "", amfiRefuse("bad load command size at %#x", p)
		}
		offset := binary.LittleEndian.Uint64(data[p+16:])
		nameOffset := uint64(binary.LittleEndian.Uint32(data[p+24:]))
		name, err := amfiName(amfiSlice(data, p+nameOffset, p+length))
		if err != nil {
			return nil, "", err
		}
		if _, ok := members[name]; ok || name == "" {
			return nil, "", amfiRefuse("missing or duplicate fileset entry name")
		}
		if members[name], err = amfiReadEntry(data, name, offset); err != nil {
			return nil, "", err
		}
	}
	kernel, ok := members[amfiKernel]
	if !ok {
		return nil, "", amfiRefuse("the collection has no com.apple.kernel fileset entry")
	}
	if amfi, ok = members[amfiMember]; !ok {
		return nil, "", amfiRefuse("the collection has no fileset member %s", amfiMember)
	}
	found := map[string]bool{}
	for _, s := range kernel.segments {
		for _, m := range amfiDarwin.FindAllSubmatch(amfiSlice(data, s.fileoff, s.fileoff+min(s.filesize, uint64(len(data)))), -1) {
			found[string(m[1])] = true
		}
	}
	if len(found) != 1 {
		return nil, "", amfiRefuse("kernel member has %d distinct Darwin versions", len(found))
	}
	for v := range found {
		darwin = v
	}
	return amfi, darwin, nil
}

// amfiSites lists where the site's bytes occur, as a search that does not overlap its matches.
func amfiSites(data []byte) []int {
	var hits []int
	for at := 0; ; {
		i := bytes.Index(data[at:], amfiSiteHead)
		if i < 0 {
			return hits
		}
		at += i
		if at+amfiSiteLen <= len(data) && bytes.Equal(data[at+17:at+amfiSiteLen], amfiSiteTail) {
			hits = append(hits, at)
			at += amfiSiteLen
		} else {
			at++
		}
	}
}

type amfiBound struct {
	offset        int
	find, replace []byte
	target        string // hardeningEnabled()'s address, as Python's hex()
}

// amfiSite finds the one site in the collection and checks it: in AMFI's __TEXT, calling a function of
// hardeningEnabled()'s shape inside AMFI. The replacement differs from the site only in the five bytes of the call.
func amfiSite(data []byte, member *amfiEntry) (*amfiBound, error) {
	hits := amfiSites(data)
	if len(hits) != 1 {
		return nil, amfiRefuse("the AMFI dyld policy site occurs %d times in the collection (expected once)", len(hits))
	}
	start := uint64(hits[0])
	text := member.segments["__TEXT"]
	if start < text.fileoff || start+amfiSiteLen-text.fileoff > text.filesize {
		return nil, amfiRefuse("the AMFI dyld policy site is not in AMFI's __TEXT")
	}
	// The call's target as an offset from __TEXT's address: the addresses themselves need not fit 64 bits to compare.
	rel := int64(int32(binary.LittleEndian.Uint32(data[start+amfiCall+1:])))
	into := int64(start-text.fileoff) + amfiCall + 5 + rel
	if into < 0 || uint64(into) >= text.filesize {
		return nil, amfiRefuse("the site's call leaves AMFI")
	}
	address := new(big.Int).Add(new(big.Int).SetUint64(text.addr), big.NewInt(into))
	target := "0x" + address.Text(16)
	at := text.fileoff + uint64(into)
	fn := amfiSlice(data, at, at+19)
	if at < text.fileoff || len(fn) != 19 || !bytes.Equal(fn[:6], amfiEnabledHead) || !bytes.Equal(fn[10:18], amfiEnabledTail) ||
		fn[18] != 0xe9 && fn[18] != 0xeb {
		return nil, amfiRefuse("the site's call target %s is not hardeningEnabled()", target)
	}
	find := bytes.Clone(data[start : start+amfiSiteLen])
	replace := slices.Concat(find[:amfiCall], amfiCallTrue, find[amfiCall+5:])
	if len(replace) != len(find) {
		return nil, amfiRefuse("Replace and Find lengths differ")
	}
	return &amfiBound{int(start), find, replace, target}, nil
}

func amfiPatch(find, replace []byte, darwin string) map[string]any {
	return map[string]any{"Arch": "x86_64", "Base": "", "Comment": amfiComment, "Count": uint64(1), "Enabled": true, "Find": find,
		"Identifier": amfiMember, "Limit": uint64(0), "Mask": []byte{}, "MaxKernel": darwin, "MinKernel": darwin, "Replace": replace,
		"ReplaceMask": []byte{}, "Skip": uint64(0)}
}

// amfiInstall puts PATCH into the configuration in place of any earlier entry with its comment.
func amfiInstall(config map[string]any, patch map[string]any) error {
	if _, ok := config["Kernel"]; !ok {
		config["Kernel"] = map[string]any{}
	}
	kernel, ok := config["Kernel"].(map[string]any)
	if !ok {
		return errors.New("the configuration's Kernel is not a dictionary")
	}
	var old []any
	if v, ok := kernel["Patch"]; ok {
		if old, ok = v.([]any); !ok {
			return errors.New("the configuration's Kernel.Patch is not a list")
		}
	}
	kept := []any{}
	for _, item := range old {
		p, ok := item.(map[string]any)
		if !ok {
			return errors.New("the configuration's Kernel.Patch has an entry that is not a dictionary")
		}
		if p["Comment"] != amfiComment {
			kept = append(kept, p)
		}
	}
	kernel["Patch"] = append(kept, patch)
	return nil
}

// AMFIPolicy is what AMFIDyld did: the build's record amfi-dyld.json and the line Python printed.
type AMFIPolicy struct {
	Record []byte
	Line   string
}

// AMFIDyld adds (or replaces) the one OpenCore Kernel.Patch that makes hardened programs count as hardened in AMFI's dyld
// policy, bound to the boot collection SYS holds, in ESP's config.plist. Every check that fails leaves the configuration
// as it was.
func AMFIDyld(ctx context.Context, rep *work.Report, sys, esp *os.Root) (*AMFIPolicy, error) {
	stop := func(err error) error {
		var refused amfiRefused
		if errors.As(err, &refused) {
			return &work.Stop{What: "The boot collection does not fit the patch that keeps hardened programs protected from inserted libraries",
				Why: err.Error(), Left: "OpenCore's configuration is unchanged",
				Do: []string{"Build with the kernel and the Tahoe kernel extensions this release names"}, Err: err}
		}
		return err
	}
	data, err := amfiRead(ctx, rep, sys)
	if err != nil {
		return nil, err
	}
	member, darwin, err := amfiCollection(data)
	if err != nil {
		return nil, stop(err)
	}
	site, err := amfiSite(data, member)
	if err != nil {
		return nil, stop(err)
	}
	old, err := esp.ReadFile(Config)
	if err != nil {
		return nil, err
	}
	var config map[string]any
	if _, err = plist.Unmarshal(old, &config); err != nil {
		return nil, fmt.Errorf("OpenCore's configuration cannot be read: %w", err)
	}
	if err = amfiInstall(config, amfiPatch(site.find, site.replace, darwin)); err != nil {
		return nil, err
	}
	written, err := apple27.Plistlib(config)
	if err != nil {
		return nil, err
	}
	if err = context.Cause(ctx); err != nil {
		return nil, err
	}
	if err = esp.WriteFile(Config, written, 0644); err != nil {
		return nil, err
	}
	var uuid any
	if len(member.uuid) > 0 {
		uuid = hex.EncodeToString(member.uuid)
	}
	sum := sha256.Sum256(data)
	config256 := sha256.Sum256(written)
	offset := "0x" + strconv.FormatInt(int64(site.offset), 16)
	record, err := pyjson.Dumps(pyjson.Object{{Key: "unit", Value: "patches/hao-opencore"}, {Key: "operation", Value: "amfi-dyld"},
		{Key: "boot_kc_sha256", Value: hex.EncodeToString(sum[:])}, {Key: "amfi_uuid", Value: uuid}, {Key: "darwin_version", Value: darwin},
		{Key: "site_fileoff", Value: offset}, {Key: "hardening_enabled", Value: site.target}, {Key: "find", Value: hex.EncodeToString(site.find)},
		{Key: "replace", Value: hex.EncodeToString(site.replace)}, {Key: "config_sha256", Value: hex.EncodeToString(config256[:])}}, false)
	if err != nil {
		return nil, err
	}
	shown := "None"
	if len(member.uuid) > 0 {
		shown = hex.EncodeToString(member.uuid)
	}
	return &AMFIPolicy{Record: record, Line: fmt.Sprintf("amfi_dyld: hardened programs keep the dyld environment policy (AMFI %s, Darwin %s, site %s)", shown, darwin, offset)}, nil
}

func amfiRead(ctx context.Context, rep *work.Report, sys *os.Root) ([]byte, error) {
	f, err := sys.Open(bootKC)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if rep != nil {
		rep.Phase("Reading the boot collection", st.Size())
	}
	data := make([]byte, 0, st.Size())
	buf := make([]byte, 4<<20)
	for {
		if err = context.Cause(ctx); err != nil {
			return nil, err
		}
		n, err := f.Read(buf)
		data = append(data, buf[:n]...)
		if rep != nil && n > 0 {
			rep.Add(int64(n))
		}
		if err == io.EOF {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// The boot arguments apply.sh's configuration script takes out and puts in. amfi_get_out_of_my_way=1: hao gives each
// arm64-only program an ad hoc signed x86_64 slice with the program's own entitlements. amfi_force_policy=8: AMFI's dyld
// policy counts an entitled program as restricted again, as with SIP on; hardened programs are AMFIDyld's patch.
var (
	bootArgsOut = []string{"debug=0x100", "-v", "startup_debug=1", "hao_crash=1", "-nokcmismatchpanic", "-pmap_pcid_disable", "ic_csr_internal=1"}
	bootArgsIn  = []string{"-lilubetaall", "amfi_get_out_of_my_way=1", "amfi_force_policy=8", "auxKCAtBoot=false"}
)

// pySpace is what Python's str.split() splits at.
func pySpace(r rune) bool { return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f }

// BootArgs sets the boot arguments of a parsed config.plist as apply.sh does: the arguments of an end-user image are
// added when absent, behind those that stay, and the ones no image keeps are taken out.
func BootArgs(config map[string]any) error {
	vars := config
	for _, key := range []string{"NVRAM", "Add", apple} {
		next, ok := vars[key].(map[string]any)
		if !ok {
			return fmt.Errorf("OpenCore's configuration has no NVRAM.Add.%s", apple)
		}
		vars = next
	}
	old := ""
	if v, ok := vars["boot-args"]; ok {
		if old, ok = v.(string); !ok {
			return errors.New("the configuration's boot-args is not text")
		}
	}
	args := slices.DeleteFunc(strings.FieldsFunc(old, pySpace), func(a string) bool { return slices.Contains(bootArgsOut, a) })
	for _, a := range bootArgsIn {
		if !slices.Contains(args, a) {
			args = append(args, a)
		}
	}
	vars["boot-args"] = strings.Join(args, " ")
	return nil
}

// BootSettings changes ESP's config.plist as the program inside apply.sh does: HaoExec's Kernel.Add entry (in place of
// an earlier one), the three OCLP kexts this image does not load turned off, the boot arguments (BootArgs), and no
// OpenCore log and no Apple debug output. Every value is the one apply.sh writes; nothing is a parameter.
func BootSettings(esp *os.Root) error {
	old, err := esp.ReadFile(Config)
	if err != nil {
		return err
	}
	var config map[string]any
	if _, err = plist.Unmarshal(old, &config); err != nil {
		return fmt.Errorf("OpenCore's configuration cannot be read: %w", err)
	}
	kernel, _ := config["Kernel"].(map[string]any)
	add, ok := kernel["Add"].([]any)
	if !ok {
		return errors.New("OpenCore's configuration has no Kernel.Add")
	}
	kept := []any{}
	for _, item := range add {
		entry, ok := item.(map[string]any)
		if !ok {
			return errors.New("the configuration's Kernel.Add has an entry that is not a dictionary")
		}
		if entry["BundlePath"] != "HaoExec.kext" {
			kept = append(kept, entry)
		}
	}
	kept = append(kept, map[string]any{"Arch": "x86_64", "BundlePath": "HaoExec.kext", "Comment": "hao: route unprepared arm64-only executables, UUID-bound",
		"Enabled": true, "ExecutablePath": "Contents/MacOS/HaoExec", "PlistPath": "Contents/Info.plist", "MinKernel": "27.0.0", "MaxKernel": "27.99.99"})
	// OCLP kexts this image does not need: they stay in the ESP but are not loaded.
	for _, item := range kept {
		entry := item.(map[string]any)
		if p, _ := entry["BundlePath"].(string); p == "RSRHelper.kext" || p == "KDKlessWorkaround.kext" || p == "CatalinaIntelI210Ethernet.kext" {
			entry["Enabled"] = false
		}
	}
	kernel["Add"] = kept
	// As the program does, the variables are found before anything else is looked at.
	if err = BootArgs(config); err != nil {
		return err
	}
	misc, _ := config["Misc"].(map[string]any)
	debug, ok := misc["Debug"].(map[string]any)
	if !ok {
		return errors.New("OpenCore's configuration has no Misc.Debug")
	}
	debug["Target"] = uint64(0) // no OpenCore log in an end-user image
	debug["AppleDebug"] = false // a normal boot shows nothing but the Apple logo
	written, err := apple27.Plistlib(config)
	if err != nil {
		return err
	}
	return esp.WriteFile(Config, written, 0644)
}
