package assemble

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/engine"
)

// testdata/kit is made by pipeline/kit.py (testdata/record_kit.py): a kit.json from golden-run's own configuration, and
// what kit.py renders from it. This renderer has to write the same bytes.

const (
	kitRoot   = "/Volumes/HAO/kit"
	localRoot = "/Volumes/Work/hao"
)

func fixtureKit(t *testing.T) *Kit {
	t.Helper()
	k, err := ReadKit("testdata/kit")
	must(t, err)
	k.Dir = kitRoot
	return k
}

func TestRenderWritesWhatKitPyWrites(t *testing.T) {
	id := fixtureIdentity
	for name, r := range map[string]Rendering{
		"image":    {},
		"disk":     {Disk: "disk9", ConfirmDisk: "disk9", Identity: &id},
		"external": {Disk: "/dev/disk9", ConfirmDisk: "disk9", Policy: engine.External},
		"finish":   {Finish: []string{"firmlinks", "snapshot"}},
		"nocache":  {NoCryptexCache: true},
	} {
		r.Local = localRoot
		c, err := fixtureKit(t).Render(r)
		must(t, err)
		want, err := os.ReadFile("testdata/kit/render-" + name + ".json")
		must(t, err)
		if got := c.JSON(); !bytes.Equal(got, want) {
			t.Errorf("%s: the configuration differs from kit.py's:\n%s", name, got)
		}
	}
}

func TestRenderMovesEveryPath(t *testing.T) {
	c, err := fixtureKit(t).Render(Rendering{Local: localRoot + "/"})
	must(t, err)
	if c.Image != localRoot+"/target.img" || c.Python != localRoot+"/py/bin/python3.12" {
		t.Fatalf("image %q python %q", c.Image, c.Python)
	}
	if c.Environment["HAO_TARGET_DATA"] != kitRoot+"/target-data.json" || c.Environment["HAO_TARGET_MODEL"] != "MacBookPro9,2" {
		t.Fatalf("the target is not in the environment: %v", c.Environment)
	}
	if strings.Contains(string(c.JSON()), "${") {
		t.Fatal("a placeholder is left")
	}
	if len(c.Hooks) != 3 || c.Hooks[0].Name != "darwin27-kernel" || len(c.Posts) != 1 || c.Overlays == nil || c.Hardware == nil {
		t.Fatalf("hooks %v posts %v", c.Hooks, c.Posts)
	}
	if got := c.sources()[:3]; got[0] != localRoot+"/work" || got[1] != c.Python || got[2] != c.Payload {
		t.Fatalf("sources: %v", got)
	}
}

func TestRenderRefusals(t *testing.T) {
	id := fixtureIdentity
	for name, r := range map[string]Rendering{
		"a disk without its confirmation":  {Local: "/l", Disk: "disk9"},
		"an unknown policy":                {Local: "/l", Disk: "disk9", ConfirmDisk: "disk9", Policy: "any"},
		"an identity without a disk":       {Local: "/l", Identity: &id},
		"finish steps with a disk":         {Local: "/l", Disk: "disk9", ConfirmDisk: "disk9", Finish: []string{"snapshot"}},
		"LOCAL that is the kit":            {Local: kitRoot},
		"LOCAL inside the kit":             {Local: kitRoot + "/work"},
		"LOCAL inside the kit, with slash": {Local: kitRoot + "/work/"},
	} {
		if c, err := fixtureKit(t).Render(r); err == nil {
			t.Errorf("%s was rendered: %s", name, c.JSON())
		}
	}
	c, err := fixtureKit(t).Render(Rendering{Local: "/l", Disk: "disk9", ConfirmDisk: "disk9"})
	must(t, err)
	if c.DiskPolicy != "internal" || c.Image != "" || c.Identity != nil || c.raw.has("image") {
		t.Fatalf("a disk configuration: %s", c.JSON())
	}
}

func TestKitSchemaAndLinks(t *testing.T) {
	dir := t.TempDir()
	write := func(text string) {
		must(t, os.WriteFile(filepath.Join(dir, "kit.json"), []byte(text), 0o644))
	}
	write(`{"schema": 99, "config": {}}`)
	if _, err := ReadKit(dir); err == nil || !strings.Contains(err.Error(), "schema 99") {
		t.Fatalf("schema 99: %v", err)
	}
	write(`{"schema": 1}`)
	if _, err := ReadKit(dir); err == nil {
		t.Fatal("a kit without a configuration was read")
	}
	// kit.json as a link, even to a good file, is not followed
	good, err := os.ReadFile("testdata/kit/kit.json")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "real.json"), good, 0o644))
	must(t, os.Remove(filepath.Join(dir, "kit.json")))
	must(t, os.Symlink("real.json", filepath.Join(dir, "kit.json")))
	if _, err := ReadKit(dir); err == nil {
		t.Fatal("a kit.json that is a link was read")
	}
	if _, err := ReadKit(filepath.Join(dir, "none")); err == nil {
		t.Fatal("a folder that is not there was read")
	}
}

func TestIdentityFile(t *testing.T) {
	for _, bad := range []string{"null", "{}", "[]", `{"media": "x"}`, `{"media":"m","size":1,"bus":"b","path":"p","partitions":[],"more":1}`} {
		if _, err := ParseIdentity([]byte(bad)); err == nil {
			t.Errorf("%s was taken as a disk identity", bad)
		}
	}
	data, err := os.ReadFile("testdata/kit/identity.json")
	must(t, err)
	id, err := ParseIdentity(data)
	must(t, err)
	if id.Media != fixtureIdentity.Media || id.Size != fixtureIdentity.Size || id.Bus != "SATA" || len(id.Partitions) != 2 {
		t.Fatalf("identity: %+v", id)
	}
}

func TestWriteConfigNeverThroughALink(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "elsewhere.json")
	must(t, os.WriteFile(keep, []byte("keep"), 0o644))
	out := filepath.Join(dir, "config.json")
	must(t, os.Symlink(keep, out))
	c, err := fixtureKit(t).Render(Rendering{Local: localRoot})
	must(t, err)
	must(t, c.WriteConfig(out))
	if got, _ := os.ReadFile(keep); string(got) != "keep" {
		t.Fatalf("the link's target was written: %s", got)
	}
	if st, err := os.Lstat(out); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("config.json is no new file: %v", err)
	}
	again, err := os.ReadFile(out)
	must(t, err)
	back, err := ParseConfig(again)
	must(t, err)
	if !bytes.Equal(back.JSON(), c.JSON()) {
		t.Fatal("the configuration does not read back as it was written")
	}
}

func TestPythonDir(t *testing.T) {
	if d, _ := PythonDir("x86_64"); d != "py-x86_64" {
		t.Fatal(d)
	}
	if d, _ := PythonDir("arm64"); d != "py" {
		t.Fatal(d)
	}
	if _, err := PythonDir("ppc"); err == nil {
		t.Fatal("a kit Python for ppc")
	}
}

func TestDumpsIsPythons(t *testing.T) {
	// json.dumps({'b': [1, 2.5, True, None, 'é\n"\\\x7f😀'], 'a': {}, 'c': []}, sort_keys=True) and with indent=1
	v, err := decodeJSON([]byte(`{"b": [1, 2.5, true, null, "é\n\"\\\u007f😀"], "a": {}, "c": []}`))
	must(t, err)
	want := `{"a": {}, "b": [1, 2.5, true, null, "\u00e9\n\"\\` + "\x7f" + `\ud83d\ude00"], "c": []}`
	if got := string(dumps(v, -1, true)); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	want = "{\n \"b\": [\n  1,\n  2.5,\n  true,\n  null,\n  \"\\u00e9\\n\\\"\\\\\x7f\\ud83d\\ude00\"\n ],\n \"a\": {},\n \"c\": []\n}"
	if got := string(dumps(v, 1, false)); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}
