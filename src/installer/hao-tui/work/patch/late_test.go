package patch

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

func TestLateListIsClosedAndWellFormed(t *testing.T) {
	list := LateFuncs()
	names := []string{}
	for _, s := range list {
		names = append(names, s.Name)
		if s.About == "" || len(s.Args) == 0 {
			t.Errorf("%s: says nothing about itself", s.Name)
		}
		seen := map[string]bool{}
		for _, a := range s.Args {
			if a.Kind < ArgText || a.Kind > ArgChanges || seen[a.Name] {
				t.Errorf("%s: argument %s", s.Name, a.Name)
			}
			seen[a.Name] = true
			if (a.Reads || a.Writes) && a.Kind != ArgPath && a.Kind != ArgPaths {
				t.Errorf("%s: %s is read or written and is not a path", s.Name, a.Name)
			}
		}
		for _, p := range append(slices.Clone(s.Reads), s.Writes...) {
			if !PlainPath(p) {
				t.Errorf("%s: %q is not a plain path", s.Name, p)
			}
		}
	}
	if !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != len(names) {
		t.Errorf("the names are not in order, each once: %v", names)
	}
	want := []string{"cryptex.build", "cryptex.stub", "hao.stamp", "identities.record", "installed.check", "kc.bind", "kc.link", "opencore.config", "sign.adhoc"}
	if !slices.Equal(names, want) {
		t.Errorf("the closed list changed: %v. A new late function is code that runs as root on a user's Mac: change this test with it", names)
	}
	list[0].Name = "changed"
	if LateFuncs()[0].Name == "changed" {
		t.Error("the list can be changed from outside")
	}
}

func TestLateCalls(t *testing.T) {
	good := map[string]map[string]any{
		"kc.link":           {"collection": "boot", "arch": "x86_64"},
		"kc.bind":           {"kernel_collection": bootKC, "add": []any{"IntelCommpage.kext"}},
		"hao.stamp":         {"kernel_collection": bootKC, "section": "__DATA,__hao_identity"},
		"cryptex.build":     {"cryptex": "os", "step": "resign-cache-4k-pages", "reads": []any{"usr/lib/a", "usr/lib/b"}},
		"cryptex.stub":      {"identifier": "com.apple.Safari.History", "stub": "stubs/c952.stub", "stub_sha256": work.SHA256(srcA), "source_sha256": work.SHA256(srcB), "result_sha256": work.SHA256(nil)},
		"opencore.config":   {"changes": `[{"do":"opencore.set","group":0,"key":["Misc","Debug","Target"],"value":0}]`, "kernel_collection": bootKC},
		"sign.adhoc":        {"preserve": []any{"identifier", "entitlements"}, "entitlements_from": "System/Library/x"},
		"identities.record": {"programs": []any{"usr/libexec/a"}},
		"installed.check":   {"paths": []any{"usr/lib/dyld"}, "sha256": []any{work.SHA256(srcA)}},
	}
	for name, args := range good {
		c := LateCall{Name: name, Args: args}
		if err := c.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := LateCall{Name: "cryptex.build", Args: good["cryptex.build"]}
	if got := c.Reads(); !slices.Equal(got, []string{"usr/lib/a", "usr/lib/b"}) {
		t.Errorf("reads %v", got)
	}
	bad := map[string]LateCall{
		"unknown name":        {Name: "shell", Args: map[string]any{}},
		"number for a name":   {Name: "kc.link", Args: map[string]any{"collection": json.Number("1"), "arch": "x86_64"}},
		"name with a slash":   {Name: "kc.link", Args: map[string]any{"collection": "../boot", "arch": "x86_64"}},
		"empty list":          {Name: "identities.record", Args: map[string]any{"programs": []any{}}},
		"list with a number":  {Name: "identities.record", Args: map[string]any{"programs": []any{json.Number("1")}}},
		"absolute path":       {Name: "hao.stamp", Args: map[string]any{"kernel_collection": "/" + bootKC, "section": "a,b"}},
		"sha256 too short":    {Name: "cryptex.stub", Args: map[string]any{"identifier": "a", "stub": "a", "stub_sha256": "00", "source_sha256": work.SHA256(nil), "result_sha256": work.SHA256(nil)}},
		"changes not changes": {Name: "opencore.config", Args: map[string]any{"changes": `[{"do":"shell.run","group":0}]`}},
		"changes not text":    {Name: "opencore.config", Args: map[string]any{"changes": []any{"x"}}},
		"object argument":     {Name: "kc.link", Args: map[string]any{"collection": map[string]any{"a": 1}, "arch": "x86_64"}},
	}
	for name, c := range bad {
		if err := c.Check(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
