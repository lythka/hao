package opencore

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao/core/work"
	coreplist "github.com/lythka/hao/core/plist"
	"howett.net/plist"
)

// The cases of patches/hao-opencore/tests/test_amfi_dyld.py, with its bytes.

const amfiBase, amfiFileoff = 0xffffff8001000000, 0x1000

func unhex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

var amfiHardening = append(unhex("554889e5833d10200000007404b0015dc35de9"), 0, 0, 0, 0)

func amfiSiteBytes(rel int32) []byte {
	b := unhex("4531e4b90000000085c0740be8")
	b = binary.LittleEndian.AppendUint32(b, uint32(rel))
	return append(b, unhex("0fb6c8c1e107b87fffffff230309c88903")...)
}

// amfiImage is AMFI's __TEXT at amfiFileoff holding hardeningEnabled() at +0x100 and the site at +0x400.
func amfiImage(hardening bool, sites int, outside bool) []byte {
	text := make([]byte, 0x1000)
	if hardening {
		copy(text[0x100:], amfiHardening)
	} else {
		copy(text[0x100:], unhex("554889e531c05dc3"))
	}
	copy(text[0x400:], amfiSiteBytes(0x100-(0x400+amfiCall+5)))
	if sites == 2 {
		copy(text[0x800:], amfiSiteBytes(0x100-(0x800+amfiCall+5)))
	}
	data := make([]byte, amfiFileoff)
	if outside {
		data = append(data, make([]byte, 0x1000)...) // the site lies past AMFI's __TEXT
	}
	return append(data, text...)
}

func amfiTestMember(size uint64) *member {
	return &member{segments: []segment{{name: "__TEXT", address: amfiBase, size: size, offset: amfiFileoff, file: size}}}
}

func TestAMFISiteAnswersTrueAndNothingElseChanges(t *testing.T) {
	got, err := amfiSite(amfiImage(true, 1, false), amfiTestMember(0x1000))
	if err != nil {
		t.Fatal(err)
	}
	if got.offset != amfiFileoff+0x400 || got.target != "0xffffff8001000100" || len(got.find) != len(got.replace) {
		t.Fatalf("offset %#x target %s", got.offset, got.target)
	}
	if !bytes.Equal(got.replace[amfiCall:amfiCall+5], unhex("b0010f1f00")) || !bytes.Equal(got.find[:amfiCall], got.replace[:amfiCall]) ||
		!bytes.Equal(got.find[amfiCall+5:], got.replace[amfiCall+5:]) || !bytes.Equal(got.find[amfiCall+5:amfiCall+11], unhex("0fb6c8c1e107")) {
		t.Fatalf("find %x replace %x", got.find, got.replace)
	}
}

func TestAMFISiteRefusals(t *testing.T) {
	leaves := amfiImage(true, 1, false)
	binary.LittleEndian.PutUint32(leaves[amfiFileoff+0x400+amfiCall+1:], 0x10000)
	before := amfiImage(true, 1, false)
	binary.LittleEndian.PutUint32(before[amfiFileoff+0x400+amfiCall+1:], uint32(0xffff0000))
	for _, c := range []struct {
		name, want string
		data       []byte
		member     *member
	}{
		{"twice", "occurs 2 times", amfiImage(true, 2, false), amfiTestMember(0x1000)},
		{"not hardeningEnabled", "is not hardeningEnabled()", amfiImage(false, 1, false), amfiTestMember(0x1000)},
		{"outside AMFI", "is not in AMFI's __TEXT", amfiImage(true, 1, true), amfiTestMember(0x1000)},
		{"absent", "occurs 0 times", make([]byte, 0x3000), amfiTestMember(0x1000)},
		{"the call leaves AMFI forwards", "the site's call leaves AMFI", leaves, amfiTestMember(0x1000)},
		{"the call leaves AMFI backwards", "the site's call leaves AMFI", before, amfiTestMember(0x1000)},
		{"AMFI without __TEXT", "is not in AMFI's __TEXT", amfiImage(true, 1, false), &member{}},
		{"the site ends past __TEXT", "is not in AMFI's __TEXT", amfiImage(true, 1, false), amfiTestMember(0x420)},
	} {
		_, err := amfiSite(c.data, c.member)
		var refused amfiRefused
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestAMFIPatchIsLimitedToAMFIAndThisKernel(t *testing.T) {
	got, err := amfiSite(amfiImage(true, 1, false), amfiTestMember(0x1000))
	if err != nil {
		t.Fatal(err)
	}
	e := amfiPatch(got.find, got.replace, "27.2.0")
	want := map[string]any{"Arch": "x86_64", "Base": "", "Comment": "hao: hardened programs keep the dyld environment policy (AMFI)", "Count": uint64(1),
		"Enabled": true, "Find": got.find, "Identifier": "com.apple.driver.AppleMobileFileIntegrity", "Limit": uint64(0), "Mask": []byte{},
		"MaxKernel": "27.2.0", "MinKernel": "27.2.0", "Replace": got.replace, "ReplaceMask": []byte{}, "Skip": uint64(0)}
	if !reflect.DeepEqual(e, want) {
		t.Fatalf("%v", e)
	}
}

func TestAMFIInstallReplacesItsOwnEntryOnly(t *testing.T) {
	e := amfiPatch([]byte("find"), []byte("repl"), "27.2.0")
	other := amfiPatch([]byte("find"), []byte("repl"), "27.2.0")
	other["Comment"] = "other"
	stale := amfiPatch([]byte("old"), []byte("repl"), "27.2.0")
	config := map[string]any{"Kernel": map[string]any{"Patch": []any{other, stale}}}
	for range 2 {
		if err := amfiInstall(config, e); err != nil {
			t.Fatal(err)
		}
		if got := config["Kernel"].(map[string]any)["Patch"]; !reflect.DeepEqual(got, []any{other, e}) {
			t.Fatalf("%v", got)
		}
	}
	empty := map[string]any{}
	if err := amfiInstall(empty, e); err != nil || !reflect.DeepEqual(empty, map[string]any{"Kernel": map[string]any{"Patch": []any{e}}}) {
		t.Fatalf("%v %v", empty, err)
	}
	for _, bad := range []map[string]any{{"Kernel": "x"}, {"Kernel": map[string]any{"Patch": "x"}}, {"Kernel": map[string]any{"Patch": []any{"x"}}}} {
		if amfiInstall(bad, e) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

func TestAMFIPatchHasAReason(t *testing.T) {
	b, err := os.ReadFile("../../../internal/install/efi/opencore/data/config-reasons.json")
	if err != nil {
		t.Fatal(err)
	}
	var reasons map[string]string
	if err = json.Unmarshal(b, &reasons); err != nil {
		t.Fatal(err)
	}
	why := reasons["kernel-patch:"+amfiComment]
	if why == "" || strings.HasPrefix(why, "UNTRACED") || !strings.Contains(why, "DYLD") {
		t.Fatalf("%q", why)
	}
	// The schema: 3 declaration binds against the same boot kernel collection.
	b, err = os.ReadFile("../../../patches/efi/hao-opencore.patch.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"op": "oc.bind-kernel-repairs"`)) ||
		!bytes.Contains(b, []byte(`"kernel_collection": "`+bootCollection+`"`)) {
		t.Fatal("patches/efi/hao-opencore.patch.json declares another boot collection")
	}
}

// amfiFileset is a kernel collection of two members: the kernel, whose one segment holds VERSIONS, and AMFI with TEXT.
func amfiFileset(versions string, text []byte, names ...string) []byte {
	if names == nil {
		names = []string{amfiKernel, amfiMember}
	}
	le := binary.LittleEndian
	var cmds []byte
	entry := func(name string, offset uint64) {
		n := (32 + len(name) + 1 + 7) &^ 7
		c := make([]byte, n)
		le.PutUint32(c, 0x80000035)
		le.PutUint32(c[4:], uint32(n))
		le.PutUint64(c[16:], offset)
		le.PutUint32(c[24:], 32)
		copy(c[32:], name)
		cmds = append(cmds, c...)
	}
	member := func(segment string, addr, fileoff, size uint64, uuid byte) []byte {
		h := make([]byte, 32+72+24)
		le.PutUint32(h, 0xfeedfacf)
		le.PutUint32(h[4:], 0x1000007)
		le.PutUint32(h[16:], 2)
		le.PutUint32(h[20:], 72+24)
		le.PutUint32(h[32:], 0x19)
		le.PutUint32(h[36:], 72)
		copy(h[40:56], segment)
		le.PutUint64(h[56:], addr)
		le.PutUint64(h[64:], size)
		le.PutUint64(h[72:], fileoff)
		le.PutUint64(h[80:], size)
		le.PutUint32(h[104:], 0x1b)
		le.PutUint32(h[108:], 24)
		for i := range 16 {
			h[112+i] = uuid + byte(i)
		}
		return h
	}
	const kernelHeader, amfiHeader, kernelData, textAt = 0x400, 0x600, 0x800, 0x1000
	for i, name := range names {
		entry(name, []uint64{kernelHeader, amfiHeader}[i])
	}
	data := make([]byte, textAt+len(text))
	le.PutUint32(data, 0xfeedfacf)
	le.PutUint32(data[4:], 0x1000007)
	le.PutUint32(data[12:], 12)
	le.PutUint32(data[16:], uint32(len(names)))
	le.PutUint32(data[20:], uint32(len(cmds)))
	copy(data[32:], cmds)
	copy(data[kernelHeader:], member("__TEXT", 0xffffff8000200000, kernelData, 0x200, 0x10))
	copy(data[amfiHeader:], member("__TEXT", amfiBase, textAt, uint64(len(text)), 0xa0))
	copy(data[kernelData:], versions)
	copy(data[textAt:], text)
	return data
}

const amfiVersion = "Darwin Kernel Version 27.2.0: Mon Nov  2 2026; root:xnu/RELEASE_X86_64\x00"

func amfiConfig(t *testing.T) []byte {
	t.Helper()
	b, err := coreplist.WritePlist(map[string]any{"Kernel": map[string]any{"Patch": []any{map[string]any{"Comment": "another", "Enabled": true}},
		"Quirks": map[string]any{"PanicNoKextDump": true}}, "Misc": map[string]any{"Debug": map[string]any{"Target": uint64(3)}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAMFIDyldWritesThePatchAndTheRecord(t *testing.T) {
	text := amfiImage(true, 1, false)[amfiFileoff:]
	kc := amfiFileset(amfiVersion, text)
	b, done, err := AMFIDyld(kc, amfiConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	var record map[string]any
	if err = json.Unmarshal(done.Record, &record); err != nil {
		t.Fatal(err)
	}
	if record["amfi_uuid"] != "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf" || record["darwin_version"] != "27.2.0" || record["site_fileoff"] != "0x1400" ||
		record["hardening_enabled"] != "0xffffff8001000100" || record["operation"] != "amfi-dyld" {
		t.Fatalf("%s", done.Record)
	}
	if done.Line != "amfi_dyld: hardened programs keep the dyld environment policy (AMFI a0a1a2a3a4a5a6a7a8a9aaabacadaeaf, Darwin 27.2.0, site 0x1400)" {
		t.Fatal(done.Line)
	}
	var config map[string]any
	if _, err = plist.Unmarshal(b, &config); err != nil {
		t.Fatal(err)
	}
	patches := config["Kernel"].(map[string]any)["Patch"].([]any)
	if len(patches) != 2 || patches[0].(map[string]any)["Comment"] != "another" {
		t.Fatalf("%v", patches)
	}
	p := patches[1].(map[string]any)
	if p["Identifier"] != amfiMember || p["MinKernel"] != "27.2.0" || p["MaxKernel"] != "27.2.0" || hex.EncodeToString(p["Find"].([]byte)) != record["find"] ||
		hex.EncodeToString(p["Replace"].([]byte)) != record["replace"] {
		t.Fatalf("%v", p)
	}
	// A second run replaces its own entry: the same bytes.
	again, _, err := AMFIDyld(kc, b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, b) {
		t.Fatal("a second run changed the configuration")
	}
}

// Every refusal is a stop that says why, and gives no configuration.
func TestAMFIDyldRefusalsLeaveTheConfiguration(t *testing.T) {
	good := amfiImage(true, 1, false)[amfiFileoff:]
	config := amfiConfig(t)
	notMachO := amfiFileset(amfiVersion, good)
	notMachO[0] = 0
	arm := amfiFileset(amfiVersion, good)
	binary.LittleEndian.PutUint32(arm[4:], 0x100000c)
	cut := amfiFileset(amfiVersion, good)
	binary.LittleEndian.PutUint32(cut[36:], 4)
	for _, c := range []struct {
		name, want string
		kc         []byte
	}{
		{"the site twice", "occurs 2 times", amfiFileset(amfiVersion, amfiImage(true, 2, false)[amfiFileoff:])},
		{"the site absent", "occurs 0 times", amfiFileset(amfiVersion, make([]byte, 0x1000))},
		{"another function", "is not hardeningEnabled()", amfiFileset(amfiVersion, amfiImage(false, 1, false)[amfiFileoff:])},
		{"no AMFI", "no fileset member com.apple.driver.AppleMobileFileIntegrity", amfiFileset(amfiVersion, good, amfiKernel, "com.apple.other")},
		{"no kernel", "no com.apple.kernel fileset entry", amfiFileset(amfiVersion, good, "com.apple.other", amfiMember)},
		{"a member twice", "missing or duplicate fileset entry name", amfiFileset(amfiVersion, good, amfiKernel, amfiKernel)},
		{"a member without a name", "missing or duplicate fileset entry name", amfiFileset(amfiVersion, good, amfiKernel, "")},
		{"no Darwin version", "kernel member has 0 distinct Darwin versions", amfiFileset("", good)},
		{"two Darwin versions", "kernel member has 2 distinct Darwin versions", amfiFileset(amfiVersion+"Darwin Kernel Version 27.3.0: x", good)},
		{"not a Mach-O", "no thin x86_64 Mach-O header at 0x0", notMachO},
		{"an arm64 collection", "no thin x86_64 Mach-O header at 0x0", arm},
		{"a short load command", "bad load command size at 0x20", cut},
		{"empty", "no thin x86_64 Mach-O header at 0x0", nil},
	} {
		written, _, err := AMFIDyld(c.kc, config)
		var stop *work.Stop
		if !errors.As(err, &stop) || !strings.Contains(stop.Why, c.want) || written != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A configuration that is not a property list: an error.
	if _, _, err := AMFIDyld(amfiFileset(amfiVersion, good), []byte("not a plist")); err == nil {
		t.Fatal("accepted a broken configuration")
	}
}

func bootArgsOf(t *testing.T, old any) (string, error) {
	t.Helper()
	vars := map[string]any{"csr-active-config": []byte{3, 8, 0, 0}}
	if old != nil {
		vars["boot-args"] = old
	}
	config := map[string]any{"NVRAM": map[string]any{"Add": map[string]any{apple: vars, "other-guid": map[string]any{"untouched": "yes"}}}}
	err := BootArgs(config)
	if err == nil && (!reflect.DeepEqual(vars["csr-active-config"], []byte{3, 8, 0, 0}) || len(vars) != 2 ||
		!reflect.DeepEqual(config["NVRAM"].(map[string]any)["Add"].(map[string]any)["other-guid"], map[string]any{"untouched": "yes"})) {
		t.Fatalf("another variable changed: %v", config)
	}
	s, _ := vars["boot-args"].(string)
	return s, err
}

func TestBootArgs(t *testing.T) {
	const release = "-lilubetaall amfi_get_out_of_my_way=1 amfi_force_policy=8 auxKCAtBoot=false"
	b, err := os.ReadFile("../../../patches/efi/hao-opencore.patch.json")
	if err != nil {
		t.Fatal(err)
	}
	const declared = "keepsyms=1 -lilubetaall ipc_control_port_options=0 amfi_get_out_of_my_way=1 amfi_force_policy=8 auxKCAtBoot=false"
	if !bytes.Contains(b, []byte(`"value": "`+declared+`"`)) {
		t.Fatal("patches/efi/hao-opencore.patch.json declares other boot arguments")
	}
	for _, c := range []struct {
		old  any
		want string
	}{
		{"keepsyms=1 debug=0x100 -lilubetaall ipc_control_port_options=0 -nokcmismatchpanic", declared},
		{"keepsyms=1 -v startup_debug=1", "keepsyms=1 " + release},
		{"keepsyms=1 hao_crash=1", "keepsyms=1 " + release},
		{"keepsyms=1 -nokcmismatchpanic -pmap_pcid_disable ic_csr_internal=1", "keepsyms=1 " + release},
		{"keepsyms=1 " + release, "keepsyms=1 " + release},
		{"amfi_force_policy=8  \t keepsyms=1\n", "amfi_force_policy=8 keepsyms=1 -lilubetaall amfi_get_out_of_my_way=1 auxKCAtBoot=false"},
		{"hao_nx_stats=1 amfi_force_policy=2", "hao_nx_stats=1 amfi_force_policy=2 " + release},
		{"a\x1cb\u00a0c\u2003d", "a b c d " + release},
		{"", release},
		{nil, release},
	} {
		got, err := bootArgsOf(t, c.old)
		if err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.old, got, err)
		}
		if again, err := bootArgsOf(t, got); err != nil || again != got {
			t.Errorf("%q: a second run gives %q %v", c.old, again, err)
		}
	}
	if _, err := bootArgsOf(t, uint64(1)); err == nil {
		t.Error("accepted boot-args that are not text")
	}
	for _, bad := range []map[string]any{{}, {"NVRAM": map[string]any{}}, {"NVRAM": map[string]any{"Add": map[string]any{}}}, {"NVRAM": map[string]any{"Add": map[string]any{apple: "x"}}}} {
		if BootArgs(bad) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

// With HAO_TEST_KC_DIR and HAO_TEST_OC_CONFIG: AMFIDyld runs cleanly on real BootKC + config.plist.
func TestAMFIDyldReal(t *testing.T) {
	kc, source := os.Getenv("HAO_TEST_KC_DIR"), os.Getenv("HAO_TEST_OC_CONFIG")
	if kc == "" || source == "" {
		t.Skip("a real collection and configuration required")
	}
	config, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	collection, err := os.ReadFile(filepath.Join(kc, "BootKernelExtensions.kc"))
	if err != nil {
		t.Fatal(err)
	}
	got, done, err := AMFIDyld(collection, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || done == nil || len(done.Record) == 0 {
		t.Fatalf("empty AMFIDyld result")
	}
	t.Logf("%s", done.Record)
}

func FuzzAMFICollection(f *testing.F) {
	good := amfiImage(true, 1, false)[amfiFileoff:]
	f.Add(amfiFileset(amfiVersion, good))
	f.Add(amfiFileset("", good))
	f.Add(amfiFileset(amfiVersion, amfiImage(true, 2, false)[amfiFileoff:]))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		kc, err := readCollection(data, "")
		if err != nil {
			return
		}
		amfi, err := kc.member(amfiMember)
		if err != nil {
			return
		}
		darwin, err := kc.darwin()
		if err != nil {
			return
		}
		site, err := amfiSite(data, amfi)
		if err != nil {
			return
		}
		// Whatever is accepted is the one site, changed only in its call, for one Darwin version.
		if !darwinVersion.MatchString("Darwin Kernel Version "+darwin+":") || len(amfiSites(data)) != 1 || len(site.find) != amfiSiteLen ||
			!bytes.Equal(site.find, data[site.offset:site.offset+amfiSiteLen]) ||
			!bytes.Equal(site.replace, append(append(bytes.Clone(site.find[:amfiCall]), amfiCallTrue...), site.find[amfiCall+5:]...)) {
			t.Fatalf("accepted %x", site.find)
		}
	})
}

func FuzzBootArgs(f *testing.F) {
	f.Add("keepsyms=1 debug=0x100 -lilubetaall")
	f.Add("")
	f.Fuzz(func(t *testing.T, old string) {
		vars := map[string]any{"boot-args": old}
		config := map[string]any{"NVRAM": map[string]any{"Add": map[string]any{apple: vars}}}
		if err := BootArgs(config); err != nil {
			t.Fatal(err)
		}
		got := strings.Fields(vars["boot-args"].(string))
		for _, out := range bootArgsOut {
			for _, a := range strings.FieldsFunc(vars["boot-args"].(string), pySpace) {
				if a == out {
					t.Fatalf("%q kept %s", old, out)
				}
			}
		}
		for _, in := range bootArgsIn {
			n := 0
			for _, a := range got {
				if a == in {
					n++
				}
			}
			if n < 1 {
				t.Fatalf("%q lacks %s", old, in)
			}
		}
	})
}

// TestBootSettingsValidation verifies BootSettings rejects configs lacking required keys and is idempotent.
func TestBootSettingsValidation(t *testing.T) {
	if source := os.Getenv("HAO_TEST_OC_CONFIG"); source != "" {
		config, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		first, err := BootSettings(config)
		if err != nil {
			t.Fatal(err)
		}
		second, err := BootSettings(first)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, second) {
			t.Fatal("a second run changes the configuration")
		}
	}
	for _, lacking := range []map[string]any{{}, {"Kernel": map[string]any{"Add": []any{}}}, {"Kernel": map[string]any{"Add": []any{}}, "NVRAM": map[string]any{"Add": map[string]any{apple: map[string]any{}}}}} {
		b, _ := coreplist.WritePlist(lacking, false)
		if _, err := BootSettings(b); err == nil {
			t.Errorf("accepted %v", lacking)
		}
	}
}
