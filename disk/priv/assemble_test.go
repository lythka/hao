package root

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAssembleRequestValidation(t *testing.T) {
	valid := &assembleRequest{
		KitDir:       "/tmp/kit",
		LocalDir:     "/tmp/local",
		VolGroup:     "/tmp/volgroup",
		Finish:       []string{"firmlinks", "snapshot"},
		BaseCacheDir: "/tmp/base-cache",
	}
	if err := valid.check(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
	badCases := []*assembleRequest{
		nil,
		{KitDir: "relative/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit/../evil", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local\n", VolGroup: "/tmp/volgroup"},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: ""},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", Finish: []string{"firmlinks"}},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", Finish: []string{"unknown"}},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", BaseCacheDir: "relative/cache"},
		{KitDir: "/tmp/kit", LocalDir: "/tmp/local", VolGroup: "/tmp/volgroup", BaseCacheDir: "/tmp/cache/../evil"},
	}
	for i, tc := range badCases {
		if err := tc.check(); err == nil {
			t.Errorf("case %d: expected error for %+v", i, tc)
		}
	}
}

func TestChownTreeDoesNotFollowSymlinks(t *testing.T) {
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret")
	if err := os.WriteFile(outsideFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "local")
	workDir := filepath.Join(local, "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(workDir, "build.json")
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(local, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	var got []string
	chownTree(local, 501, 20, func(p string, uid, gid int) error {
		if uid != 501 || gid != 20 {
			t.Errorf("unexpected owner %d:%d for %s", uid, gid, p)
		}
		got = append(got, p)
		return nil
	})
	for _, want := range []string{local, workDir, file, link} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in chowned paths %v", want, got)
		}
	}
	if slices.Contains(got, outside) || slices.Contains(got, outsideFile) {
		t.Fatalf("chownTree followed symlink outside local: %v", got)
	}
}

func TestPlainLinesPreservesIndentAndStripsControls(t *testing.T) {
	in := "{\n  \"ok\": true,\r\n  \"esc\": \"\x1b[31mred\x1b[0m\"\n}\n"
	got := plainLines(in)
	want := []string{
		"{",
		`  "ok": true,`,
		`  "esc": "[31mred[0m"`,
		"}",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("plainLines = %#v, want %#v", got, want)
	}
	if got := plainLines("\n\r\n"); got != nil {
		t.Fatalf("plainLines(empty) = %#v, want nil", got)
	}
}
