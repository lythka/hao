package patch

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files in testdata/plist are what Python's plistlib writes (make.py there): hao's lists were made by it, so a
// list read and written back must be the same bytes, and a list of one form written in the other must be the bytes
// Python gives for it.
func TestPlistAsPythonWritesIt(t *testing.T) {
	names, _ := filepath.Glob("testdata/plist/*.xml")
	if len(names) < 7 {
		t.Fatal("testdata/plist is not there")
	}
	for _, xmlPath := range names {
		name := strings.TrimSuffix(filepath.Base(xmlPath), ".xml")
		xml, _ := os.ReadFile(xmlPath)
		bin, _ := os.ReadFile(strings.TrimSuffix(xmlPath, ".xml") + ".bin")
		for form, data := range map[string][]byte{"xml": xml, "binary": bin} {
			root, binary, err := ReadPlist(data)
			if err != nil || binary != (form == "binary") {
				t.Errorf("%s %s: %v", name, form, err)
				continue
			}
			for _, to := range []bool{false, true} {
				want := xml
				if to {
					want = bin
				}
				got, err := WritePlist(root, to)
				if name == "strings" && form == "xml" && to {
					continue // XML has no carriage return: Python reads that one back as another text too
				}
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("%s: read as %s, written as binary=%v: not the bytes Python writes (%v)", name, form, to, err)
				}
			}
		}
	}
	shared, _ := os.ReadFile("testdata/plist/shared.bin")
	root, _, err := ReadPlist(shared)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := WritePlist(root, true); !bytes.Equal(got, shared) {
		t.Error("a value used twice in a binary list is not written once again")
	}
}

func TestPlistRefusals(t *testing.T) {
	bin, _ := os.ReadFile("testdata/plist/containers.bin")
	for i := range bin { // any one byte changed: an error or a list, never a crash or a loop
		for _, b := range []byte{0, 0xff, bin[i] + 1} {
			mutated := bytes.Clone(bin)
			mutated[i] = b
			if root, _, err := ReadPlist(mutated); err == nil {
				WritePlist(root, true)
			}
		}
	}
	// An array that holds itself.
	self := []byte("bplist00\xa1\x00")
	self = append(self, 8, 0, 0, 0, 0, 0, 0, 1, 1)
	self = append(self, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 10)
	if _, _, err := ReadPlist(self); err == nil || !strings.Contains(err.Error(), "holds itself") {
		t.Errorf("a list that holds itself: %v", err)
	}
	for name, text := range map[string]string{
		"not xml":       "hello",
		"empty":         "",
		"unknown tag":   `<plist version="1.0"><dict><key>a</key><script>x</script></dict></plist>`,
		"key no value":  `<plist version="1.0"><dict><key>a</key></dict></plist>`,
		"value no key":  `<plist version="1.0"><dict><string>a</string></dict></plist>`,
		"two values":    `<plist version="1.0"><string>a</string><string>b</string></plist>`,
		"bad integer":   `<plist version="1.0"><integer>12a</integer></plist>`,
		"bad data":      `<plist version="1.0"><data>!!!</data></plist>`,
		"bad date":      `<plist version="1.0"><date>yesterday</date></plist>`,
		"no plist":      `<dict/>`,
		"unclosed":      `<plist version="1.0"><dict>`,
		"deep":          `<plist version="1.0">` + strings.Repeat("<array>", 400) + strings.Repeat("</array>", 400) + `</plist>`,
		"control chars": "<plist version=\"1.0\"><string>a\x01b</string></plist>",
	} {
		if _, _, err := ReadPlist([]byte(text)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	if _, err := WritePlist("a\x01b", false); err == nil {
		t.Error("a control character was written into XML")
	}
}

func changes(t *testing.T, raw string) []Change {
	t.Helper()
	list, err := ParseChanges([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return list
}

const config = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Misc</key>
	<dict>
		<key>Debug</key>
		<dict>
			<key>Target</key>
			<integer>67</integer>
		</dict>
	</dict>
	<key>Kernel</key>
	<dict>
		<key>Add</key>
		<array>
			<dict>
				<key>BundlePath</key>
				<string>Lilu.kext</string>
				<key>Enabled</key>
				<true/>
			</dict>
			<dict>
				<key>BundlePath</key>
				<string>RSRHelper.kext</string>
				<key>Enabled</key>
				<true/>
			</dict>
			<dict>
				<key>BundlePath</key>
				<string>Old.kext</string>
				<key>Enabled</key>
				<true/>
			</dict>
		</array>
	</dict>
</dict>
</plist>
`

func TestDocChanges(t *testing.T) {
	out, err := ChangeDoc([]byte(config), changes(t, `[
		{"do":"plist.set","group":0,"key":["Misc","Debug","Target"],"value":0},
		{"do":"opencore.set","group":0,"key":["NVRAM","Add","7C436110-AB2A-4BBB-A880-FE41995C9F82","boot-args"],"value":"keepsyms=1"},
		{"do":"opencore.set","group":0,"key":["PlatformInfo","Generic","ROM"],"value":{"$data":"ESIzRFVm"}},
		{"do":"plist.set","group":0,"key":["Kernel","Add",0,"Comment"],"value":"first"},
		{"do":"opencore.kernel-add","group":0,"bundles":["VirtualSMC.kext","Old.kext"],"entry":{"Enabled":true,"Arch":"x86_64"},"after":"Lilu.kext"},
		{"do":"opencore.kernel-add","group":0,"bundles":["HaoExec.kext"],"entry":{"Enabled":true}},
		{"do":"opencore.kernel-add","group":0,"bundles":["RSRHelper.kext","NotThere.kext"],"enabled":false,"if_present":true},
		{"do":"opencore.kernel-patch","group":0,"entry":{"Comment":"hao: one","Find":{"$data":"AQI="},"Replace":{"$data":"AwQ="},"Count":1}},
		{"do":"opencore.kernel-patch","group":0,"entry":{"Comment":"hao: one","Find":{"$data":"BQY="},"Replace":{"$data":"Bwg="},"Count":1}}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	root, _, err := ReadPlist(out)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path ...any) any {
		node := root
		for _, k := range path {
			switch n := node.(type) {
			case *PlistDict:
				node, _ = n.Get(k.(string))
			case *PlistArray:
				node = n.Items[k.(int)]
			}
		}
		return node
	}
	var order []string
	for _, x := range get("Kernel", "Add").(*PlistArray).Items {
		s, _ := x.(*PlistDict).Get("BundlePath")
		order = append(order, s.(string))
	}
	if strings.Join(order, " ") != "Lilu.kext VirtualSMC.kext Old.kext RSRHelper.kext HaoExec.kext" {
		t.Errorf("Kernel.Add is %v", order)
	}
	patches := get("Kernel", "Patch").(*PlistArray).Items
	if len(patches) != 1 || !bytes.Equal(get("Kernel", "Patch", 0, "Find").([]byte), []byte{5, 6}) {
		t.Errorf("Kernel.Patch: an entry with the same Comment is replaced")
	}
	if get("Misc", "Debug", "Target") != int64(0) || get("Kernel", "Add", 3, "Enabled") != false || get("Kernel", "Add", 0, "Comment") != "first" ||
		get("NVRAM", "Add", "7C436110-AB2A-4BBB-A880-FE41995C9F82", "boot-args") != "keepsyms=1" || !bytes.Equal(get("PlatformInfo", "Generic", "ROM").([]byte), []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66}) {
		t.Errorf("values are not as set:\n%s", out)
	}
	if keys := get("Kernel", "Add", 1).(*PlistDict).Keys; strings.Join(keys, " ") != "Arch BundlePath Enabled" {
		t.Errorf("a new entry's keys are in order, not %v", keys)
	}
	if !strings.HasPrefix(string(out), config[:strings.Index(config, "<integer>67")]) {
		t.Error("what was not changed is not as it was")
	}
	for name, raw := range map[string]string{
		"no such path":       `[{"do":"plist.set","group":0,"key":["Misc","None","Target"],"value":0}]`,
		"index past the end": `[{"do":"plist.set","group":0,"key":["Kernel","Add",3],"value":0}]`,
		"name for an index":  `[{"do":"plist.set","group":0,"key":["Kernel","Add","x"],"value":0}]`,
		"same key twice":     `[{"do":"plist.set","group":0,"key":["Misc","Debug"],"value":0},{"do":"plist.set","group":0,"key":["Misc","Debug","Target"],"value":1}]`,
		"bundle not there":   `[{"do":"opencore.kernel-add","group":0,"bundles":["None.kext"],"enabled":false}]`,
		"after not there":    `[{"do":"opencore.kernel-add","group":0,"bundles":["A.kext"],"entry":{"Enabled":true},"after":"None.kext"}]`,
		"text and list":      `[{"do":"plist.set","group":0,"key":["Misc"],"value":0},{"do":"text.insert","group":0,"after":"a","text":"b"}]`,
	} {
		if _, err := ChangeDoc([]byte(config), changes(t, raw)); err == nil {
			t.Errorf("%s: changed", name)
		}
	}
	for name, raw := range map[string]string{
		"unknown change":   `[{"do":"shell.run","group":0}]`,
		"unknown part":     `[{"do":"plist.set","group":0,"key":["a"],"value":1,"mode":"0777"}]`,
		"no value":         `[{"do":"plist.set","group":0,"key":["a"]}]`,
		"null value":       `[{"do":"plist.set","group":0,"key":["a"],"value":null}]`,
		"negative index":   `[{"do":"plist.set","group":0,"key":["a",-1],"value":1}]`,
		"fraction index":   `[{"do":"plist.set","group":0,"key":["a",1.5],"value":1}]`,
		"unknown type":     `[{"do":"plist.set","group":0,"key":["a"],"value":{"$code":"x"}}]`,
		"key twice":        `[{"do":"plist.set","group":0,"key":["a"],"value":{"x":1,"x":2}}]`,
		"entry and switch": `[{"do":"opencore.kernel-add","group":0,"bundles":["A.kext"],"entry":{},"enabled":true}]`,
		"patch no comment": `[{"do":"opencore.kernel-patch","group":0,"entry":{"Find":{"$data":"AQ=="}}}]`,
		"entry with path":  `[{"do":"opencore.kernel-add","group":0,"bundles":["A.kext"],"entry":{"BundlePath":"B.kext"}}]`,
		"empty":            `[]`,
		"two lists":        `[{"do":"text.insert","group":0,"after":"a","text":"b"}][]`,
		"text on a set":    `[{"do":"plist.set","group":0,"key":["a"],"value":1,"text":"b"}]`,
	} {
		if _, err := ParseChanges([]byte(raw)); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}

func TestTextInsert(t *testing.T) {
	in := []byte("first\nsecond\nfirst again\n")
	out, err := ChangeDoc(in, changes(t, `[{"do":"text.insert","group":0,"after":"second\n","text":"added é\n","unless_present":"added"}]`))
	if err != nil || string(out) != "first\nsecond\nadded é\nfirst again\n" {
		t.Fatalf("%q %v", out, err)
	}
	again, err := ChangeDoc(out, changes(t, `[{"do":"text.insert","group":0,"after":"second\n","text":"added é\n","unless_present":"added"}]`))
	if err != nil || !bytes.Equal(again, out) {
		t.Error("unless_present: a text that is there is not added again")
	}
	if _, err := ChangeDoc(in, changes(t, `[{"do":"text.insert","group":0,"after":"first","text":"x"}]`)); err == nil {
		t.Error("an anchor that is there twice was accepted")
	}
	if _, err := ChangeDoc([]byte{0xff, 0xfe}, changes(t, `[{"do":"text.insert","group":0,"after":"a","text":"x"}]`)); err == nil {
		t.Error("a file that is not UTF-8 was accepted")
	}
}

func TestDocValueTypes(t *testing.T) {
	v, err := DocValue(json.RawMessage(`{"b":1,"a":[1.5,{"$real":2},{"$uint":"18446744073709551615"},{"$date":"2026-12-08T17:50:00Z"}],"c":true}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := WritePlist(v, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<key>b</key>\n\t<integer>1</integer>\n\t<key>a</key>", "<real>1.5</real>", "<real>2.0</real>", "<integer>18446744073709551615</integer>", "<date>2026-12-08T17:50:00Z</date>"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
}
