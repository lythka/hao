package cryptex

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/lythka/hao/producers/cryptex/seal/cachefix"
)

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestSpecValidation(t *testing.T) {
	valid := map[string]any{"format": 1, "build": "26B131", "source_cache_uuid": sourceUUID, "cache_uuid": strings.ToUpper(familyUUID),
		"files": map[string]any{cachefix.Stem: strings.Repeat("ab", 32), cachefix.Stem + ".01": strings.Repeat("cd", 32)},
		"rows":  rowsWith(map[string]any{"builder": "b", "catalog": "c", "guest_one": "g"}), "features": "fold-in_26B131", "space_bytes": 55000000000}
	change := func(key string, value any) map[string]any {
		out := map[string]any{}
		for k, v := range valid {
			out[k] = v
		}
		if value == nil {
			delete(out, key)
		} else {
			out[key] = value
		}
		return out
	}
	if s, err := ReadSpec(mustJSON(valid)); err != nil || s.UUID != familyUUID || s.Rows["guest_one"] != "g" || s.Space != 55000000000 || len(s.Files) != 2 {
		t.Fatal(s, err)
	}
	if s, err := ReadSpec(mustJSON(change("source_cache_uuid", "{"+sourceUUID+"}"))); err != nil || s.Source != sourceUUID {
		t.Fatalf("expected braced source_cache_uuid accepted, got %+v err=%v", s, err)
	}
	invalid := []map[string]any{
		change("format", 2),
		change("build", nil),
		change("build", "26B 131"),
		change("cache_uuid", "no uuid"),
		change("files", map[string]any{"other": "x"}),
		change("files", map[string]any{cachefix.Stem: "ABCD"}),
		change("files", map[string]any{cachefix.Stem: strings.Repeat("ab", 32), "dyld_shared_cache_arm64e": strings.Repeat("ab", 32)}),
		change("rows", map[string]any{"builder": "b"}),
		change("rows", rowsWith(map[string]any{"builder": "b", "catalog": "b"})),
		change("rows", rowsWith(map[string]any{"builder": "b", "catalog": "c", "other": "d"})),
		change("space_bytes", 1000),
		change("space_bytes", "much"),
		change("features", "a b"),
		change("features", 3),
	}
	for _, c := range invalid {
		_, err := ReadSpec(mustJSON(c))
		var h *Halt
		if !errors.As(err, &h) {
			t.Errorf("expected Halt error for invalid spec %s, got %v", mustJSON(c), err)
		}
	}
	for _, role := range nativeRoles {
		rows := rowsWith(map[string]any{"builder": "b", "catalog": "c"})
		delete(rows, role)
		var h *Halt
		if _, err := ReadSpec(mustJSON(change("rows", rows))); !errors.As(err, &h) || h.Code != 4 || h.Text != "invalid cache rebuild asset rows" {
			t.Errorf("a spec without %s: %v", role, err)
		}
	}
}

// rowsWith is ROWS and a row for each of the native worker's roles.
func rowsWith(rows map[string]any) map[string]any {
	for _, role := range nativeRoles {
		rows[role] = "row_" + role
	}
	return rows
}

func TestCodeIdentityOnHostBinaries(t *testing.T) {
	var files []string
	for _, f := range []string{"/bin/ls", "/usr/bin/ssh", "/usr/bin/codesign", "/usr/sbin/diskutil", "/bin/sh"} {
		if h, err := os.Open(f); err == nil {
			h.Close()
			files = append(files, f)
		}
	}
	if len(files) < 3 {
		t.Skip("this Mac has too few of the programs")
	}
	seen := map[string]string{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := CodeIdentity(data)
		if err != nil {
			t.Errorf("%s: CodeIdentity failed: %v", f, err)
			continue
		}
		if len(got) != 64 {
			t.Errorf("%s: expected 64-hex identity, got %q", f, got)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("%s and %s share identical CodeIdentity %s", prev, f, got)
		}
		seen[got] = f
	}
	if _, err := CodeIdentity([]byte("not a macho")); err == nil {
		t.Fatal("accepted non-Mach-O input")
	}
}
