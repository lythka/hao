package cryptex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/step/cryptex/cachefix"
)

const group = "11111111-2222-3333-4444-555555555555"

// thin is a small Mach-O of one architecture.
func thin(cpu uint32, fill byte) string {
	b := make([]byte, 64)
	for i := range b {
		b[i] = fill
	}
	copy(b, "\xcf\xfa\xed\xfe")
	littleEndian.PutUint32(b[4:], cpu)
	littleEndian.PutUint32(b[8:], 3)
	return string(b)
}

// userspace makes a target, a recipe folder and the step for them. STORE is the folder of a store, or empty.
func userspace(t *testing.T, w *world, store string) (*Userspace, string) {
	t.Helper()
	base := t.TempDir()
	system, preboot, recipe, temp := filepath.Join(base, "system"), filepath.Join(base, "preboot"), filepath.Join(base, "recipe"), filepath.Join(base, "temp")
	current := filepath.Join(preboot, group, "cryptex1/current")
	for path, body := range map[string]string{
		filepath.Join(system, versionPlist):                                  "<plist/>",
		filepath.Join(system, coreWiFi):                                      "tahoe",
		filepath.Join(current, "os.dmg"):                                     "the earlier OS image",
		filepath.Join(current, "os.clone.dmg"):                               "the earlier OS image",
		filepath.Join(current, "app.dmg"):                                    "the earlier App image",
		filepath.Join(recipe, "inputs/golden_gate_userspace/userspace.json"): `{"unit": "u", "build": "26B131", "components": {"os": {"size": 1}}}`,
		filepath.Join(recipe, "prespecialization-26B131.json"):               `{"cache_uuid": "` + strings.Repeat("AB", 16) + `", "overridden": [], "descriptor_slots_dropped": {"a": 2}, "blocked": {"apple_entries": 0}, "files": {}}`,
	} {
		put(t, path, body)
	}
	if err := os.MkdirAll(temp, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(recipe, "inputs/golden_gate_userspace")
	w.image(filepath.Join(payload, "os.dmg"), map[string]string{
		"System/Library/dyld/dyld_shared_cache_arm64e": "arm",
		"usr/bin/tool":   thin(0x100000c, 1),
		"usr/bin/script": "#!/bin/sh\n",
		"usr/lib/link":   "->tool",
	})
	// RosettaOS has the x86_64 family: a cache file with no images, enough for the gate to read
	cache := make([]byte, 0x400)
	copy(cache, "dyld_v1  x86_64")
	w.image(filepath.Join(payload, "rosetta.dmg"), map[string]string{
		"System/Library/dyld/dyld_shared_cache_x86_64": string(cache),
		"usr/bin/tool":      thin(0x1000007, 2),
		"usr/bin/script":    "#!/bin/sh\nother\n",
		"usr/libexec/intel": "only in RosettaOS",
		".hidden":           "not copied",
	})
	w.image(filepath.Join(payload, "app.dmg"), map[string]string{"Applications/Safari.app/Contents/MacOS/Safari": "safari"})
	w.kit = func(argv []string) ([]byte, error) {
		code := strings.Join(argv, " ")
		switch {
		case strings.Contains(code, "sys.version"):
			return []byte("3.12.14\n"), nil
		case strings.Contains(code, "cryptex_stubs.entries"):
			return []byte(answer + "2\n"), nil
		case strings.Contains(code, "cryptex_stubs.embed"):
			mount, name := argv[len(argv)-1], argv[len(argv)-2]
			put(t, filepath.Join(mount, "launchers-"+name), "embedded")
			return []byte(name + " cryptex: embedded 2 hao stubs (0 already)\n" + answer + `{"embedded": 2, "already": 0}` + "\n"), nil
		case strings.Contains(code, "install-driverkit"):
			put(t, filepath.Join(argv[len(argv)-1], driverKitDir, cachefix.Stem), "driverkit")
			return nil, nil
		}
		return nil, errors.New("the test's kit does not know: " + code)
	}
	root, err := os.OpenRoot(preboot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	u := &Userspace{Tools: w.tools(), System: system, Preboot: preboot, PrebootRoot: root, PrebootDevice: "preboot-uuid", Group: group,
		Recipe: recipe, DriverKit: "/donors/driverkit", DonorTool: "/kit/tahoe-donors/make", Store: store, Temp: temp,
		Target: cachefix.Target{Model: "MacBookPro9,2", Data: []byte(`{"model_gates": {"renamed": "NacBookPro9,2"}}`)},
		now:    func() time.Time { return time.Unix(1_800_000_000, 0) },
		repairs: func(_ context.Context, dyld string, counts *pyjson.Object) error {
			if !exists(filepath.Join(dyld, cachefix.Stem)) || !exists(filepath.Join(dyld, "dyld_shared_cache_arm64e")) {
				return errors.New("the repairs did not find both cache families")
			}
			counts.Set("resigned_4k", []any{cachefix.Stem})
			return nil
		}}
	return u, current
}

func TestUserspaceBuildsAndPlaces(t *testing.T) {
	w := newWorld(t)
	u, current := userspace(t, w, "")
	if err := u.Apply(context.Background(), nil); err != nil {
		t.Fatal(err, "\n", strings.Join(w.log, "\n"))
	}
	// the new OS image: SystemOS's files, the launchers, RosettaOS's additions, the merged program, the DriverKit cache
	osVolume := w.volume(filepath.Join(current, "os.dmg"))
	for rel, want := range map[string]string{
		"System/Library/dyld/dyld_shared_cache_arm64e": "arm",
		"usr/bin/script":                   "#!/bin/sh\n", // not a Mach-O: the cryptex's own stays
		"usr/libexec/intel":                "only in RosettaOS",
		"launchers-OS":                     "embedded",
		driverKitDir + "/" + cachefix.Stem: "driverkit",
	} {
		if got := read(t, filepath.Join(osVolume, rel)); got != want {
			t.Errorf("%s: %q", rel, got)
		}
	}
	tool := read(t, filepath.Join(osVolume, "usr/bin/tool"))
	if len(tool) != 2*16384+64 || !strings.HasPrefix(tool, "\xca\xfe\xba\xbe") {
		t.Errorf("the program both have is not universal: %d bytes", len(tool))
	}
	if link, err := os.Readlink(filepath.Join(osVolume, "usr/lib/link")); err != nil || link != "tool" {
		t.Error("the link was not copied as a link", link, err)
	}
	if exists(filepath.Join(osVolume, ".hidden")) {
		t.Error("a dot file of RosettaOS was copied")
	}
	if !w.sealed[filepath.Join(current, "os.dmg")] && !w.sealed[filepath.Join(current, osWorkName)] {
		t.Error("the OS image was not sealed")
	}
	if read(t, filepath.Join(current, "os.clone.dmg")) != read(t, filepath.Join(current, "os.dmg")) {
		t.Error("the clone is not the new OS image")
	}
	appVolume := w.volume(filepath.Join(current, "app.dmg"))
	if read(t, filepath.Join(appVolume, "launchers-App")) != "embedded" || read(t, filepath.Join(appVolume, "Applications/Safari.app/Contents/MacOS/Safari")) != "safari" {
		t.Error("the App image lacks its files")
	}
	for _, name := range []string{osWorkName, appWorkName, ".golden-gate-os.built.dmg", ".hao-install-clone.dmg"} {
		if exists(filepath.Join(current, name)) {
			t.Errorf("%s was left on Preboot", name)
		}
	}
	if link, _ := os.Readlink(filepath.Join(u.Preboot, "Cryptexes/Rosetta/System/Library/dyld")); link != "../../../OS/System/Library/dyld" {
		t.Error("no Rosetta cache alias", link)
	}
	for _, rel := range []string{versionPlist, "boot/" + versionPlist, "cryptex1/current/SystemVersion.plist"} {
		if read(t, filepath.Join(u.Preboot, group, rel)) != "<plist/>" {
			t.Error("no SystemVersion.plist at", rel)
		}
	}
	if entries, _ := os.ReadDir(u.Temp); len(entries) != 0 {
		t.Error("the workspace was left behind", entries)
	}
	if len(w.attached) != 0 {
		t.Error("images were left attached", w.attached)
	}
	// the record: the row's own fields first and in their order, then the step's, as the Python step writes it
	record := read(t, filepath.Join(u.System, recordPath))
	v, err := pyjson.Decode([]byte(record))
	if err != nil || !strings.HasSuffix(record, "}\n") {
		t.Fatal(err, record)
	}
	o := v.(*pyjson.Object)
	if got := strings.Join(o.Keys(), " "); got != "unit build components installation_order disabled_jobs corewifi prespecialization cryptex boot_metadata validation" {
		t.Error("record keys:", got)
	}
	if got := strings.Join(o.Obj("cryptex").Keys(), " "); got != "added_subtrees universal_files hao_stubs driverkit_x86_64 resigned_4k cache_architectures image_size seal container allocated_bytes rosetta_cache_alias app" {
		t.Error("cryptex keys:", got)
	}
	c := o.Obj("cryptex")
	if string(pyjson.Dumps(c.Get("added_subtrees"), -1, false)) != "2" || string(pyjson.Dumps(c.Get("universal_files"), -1, false)) != "1" ||
		string(pyjson.Dumps(c.Get("cache_architectures"), -1, false)) != `["arm64e", "x86_64"]` || c.Str("seal") != "Root hash: 1234" ||
		string(pyjson.Dumps(o.Get("prespecialization"), -1, false)) != `{"overridden": 0, "descriptor_slots_dropped": 2, "blocked": {"apple_entries": 0}, "ignored_without_swift": [], "gone_null_slots": []}` ||
		!strings.HasPrefix(o.Str("corewifi"), "Tahoe CoreWiFi") {
		t.Error("record:", record)
	}
}

// A stop at any command leaves Preboot's own images as they were until the new ones are complete, removes what was
// begun, detaches every image and says what state things are in.
func TestUserspaceStopsLeaveTheEarlierImages(t *testing.T) {
	w := newWorld(t)
	u, _ := userspace(t, w, "")
	if err := u.Apply(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	commands := w.log
	placing := 0
	for i, line := range commands {
		if strings.HasPrefix(line, "ditto ") && strings.HasSuffix(line, "SystemVersion.plist") && placing == 0 {
			placing = i // the first command after the new images took their places
		}
	}
	if placing == 0 {
		t.Fatal("the run never placed the images")
	}
	for i, line := range commands {
		if strings.HasPrefix(line, "say ") {
			continue
		}
		w := newWorld(t)
		w.fail = i
		u, current := userspace(t, w, "")
		err := u.Apply(context.Background(), nil)
		var stop *work.Stop
		if !errors.As(err, &stop) || stop.Left == "" || len(stop.Do) == 0 {
			t.Fatalf("command %d (%s): the failure is no stop with a state: %v", i, line, err)
		}
		detach := strings.HasPrefix(line, "hdiutil detach")
		if len(w.attached) != 0 && !detach {
			t.Errorf("command %d (%s): images left attached: %v", i, line, w.attached)
		}
		if entries, _ := os.ReadDir(u.Temp); len(entries) != 0 && !detach {
			t.Errorf("command %d (%s): the workspace was left behind", i, line)
		}
		if i < placing {
			for name, want := range map[string]string{"os.dmg": "the earlier OS image", "os.clone.dmg": "the earlier OS image", "app.dmg": "the earlier App image"} {
				if got := read(t, filepath.Join(current, name)); got != want {
					t.Errorf("command %d (%s): %s was replaced before the new images were complete", i, line, name)
				}
			}
			for _, name := range []string{osWorkName, appWorkName, ".golden-gate-os.built.dmg", ".hao-install-clone.dmg"} {
				if exists(filepath.Join(current, name)) && !detach {
					t.Errorf("command %d (%s): %s was left on Preboot", i, line, name)
				}
			}
			if exists(filepath.Join(u.System, recordPath)) {
				t.Errorf("command %d (%s): a record was written", i, line)
			}
		} else if !strings.Contains(stop.Left, "new cryptex images are on Preboot") {
			t.Errorf("command %d (%s): the state says %q", i, line, stop.Left)
		}
	}
	t.Logf("%d commands, each failed once; the images are in place before command %d", len(commands), placing)
}

func TestUserspaceRefusals(t *testing.T) {
	w := newWorld(t)
	u, current := userspace(t, w, "")
	u.Group = "../x"
	if err := u.Apply(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "invalid target volume group") {
		t.Fatal(err)
	}
	u.Group = group
	if err := os.RemoveAll(current); err != nil {
		t.Fatal(err)
	}
	if err := u.Apply(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no cryptex folder") || len(w.log) != 0 {
		t.Fatal(err, w.log)
	}
	// what an earlier run left half way is this step's own and goes first
	w = newWorld(t)
	u, current = userspace(t, w, "")
	put(t, filepath.Join(current, osWorkName), "half an image")
	put(t, filepath.Join(current, ".golden-gate-os.built.dmg"), "its first image")
	if err := u.Apply(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
}
