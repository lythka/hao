package aot

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/producers/edit/codesig"
)

// The fixtures are built with clang and signed ad hoc with codesign, as work/step/identity's tests make theirs.

func sh(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Skipf("%s: %v\n%s", name, err, out)
	}
}

// system is a System folder with an x86_64 libhao, an arm64 program signed ad hoc and listed in aot-list (twice), an
// x86_64-only program and a listed path that is not there.
func system(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "p.c")
	if err := os.WriteFile(src, []byte("int main(void) { return 0; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sys := filepath.Join(dir, "System")
	for _, d := range []string{Dir, "usr/bin", "usr/libexec"} {
		if err := os.MkdirAll(filepath.Join(sys, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sh(t, "clang", "-arch", "x86_64", "-dynamiclib", src, "-o", filepath.Join(sys, Lib, "libhao.dylib"))
	sh(t, "clang", "-arch", "arm64", src, "-o", filepath.Join(sys, "usr/bin/guest"))
	sh(t, "codesign", "-f", "-s", "-", "-i", "guest", filepath.Join(sys, "usr/bin/guest"))
	sh(t, "clang", "-arch", "x86_64", src, "-o", filepath.Join(sys, "usr/bin/native"))
	if err := os.Link(filepath.Join(sys, "usr/bin/guest"), filepath.Join(sys, "usr/bin/guest2")); err != nil {
		t.Fatal(err)
	}
	list := "# programs\nusr/bin/guest\n/usr/bin/guest2\nusr/bin/native\nusr/bin/gone\n"
	if err := os.WriteFile(filepath.Join(sys, List), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(sys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, sys
}

// identity is what a cache of the program REL must name: its arm64 UUID, and its signature's hash type and cdhash.
func identity(t *testing.T, sys *os.Root, rel string) (string, uint8, []byte) {
	t.Helper()
	data, err := sys.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	mo := codesig.Slices(data)[0].Data
	u, _ := codesig.UUID(mo)
	off, size, _, _ := codesig.SignatureRange(mo)
	sig, err := codesig.Parse(mo[off : off+size])
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(u), sig.HashType, sig.CDHash
}

// cache writes a cache header for UUID made by libhao GEN and bound to CDHASH, as the generator writes it.
func cache(t *testing.T, dir, uuid, gen string, hashType uint8, cdhash []byte) string {
	t.Helper()
	h := make([]byte, headerSize+16)
	copy(h, "HAOAOT2\x00")
	binary.LittleEndian.PutUint32(h[8:], 10)
	binary.LittleEndian.PutUint32(h[12:], headerSize)
	u, _ := hex.DecodeString(uuid)
	g, _ := hex.DecodeString(gen)
	copy(h[16:], u)
	copy(h[32:], g)
	binary.LittleEndian.PutUint32(h[96:], idCDHash)
	binary.LittleEndian.PutUint32(h[100:], uint32(hashType))
	copy(h[104:], cdhash)
	binary.LittleEndian.PutUint64(h[136:], 0x3)
	p := filepath.Join(dir, uuid+".aot")
	if err := os.WriteFile(p, h, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLook(t *testing.T) {
	sys, dir := system(t)
	uuid, ht, cd := identity(t, sys, "usr/bin/guest")
	gen, err := libhaoUUID(sys)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Look(t.Context(), nil, sys)
	if err != nil {
		t.Fatal(err)
	}
	if s.Listed != 4 || len(s.Missing) != 1 || s.Missing[0].UUID != uuid || s.Native != 1 || s.Absent != 1 || s.Again != 1 || s.Valid != 0 {
		t.Fatalf("without a cache: %+v", s)
	}
	cache(t, filepath.Join(dir, Dir), uuid, gen, ht, cd)
	if s, _ = Look(t.Context(), nil, sys); s.Valid != 1 || len(s.Stale)+len(s.Missing) != 0 {
		t.Fatalf("with its cache: %+v", s)
	}
	// signed again (a recipe's new identity): the cache is bound to the old cdhash
	sh(t, "codesign", "-f", "-s", "-", "-i", "guest.again", filepath.Join(dir, "usr/bin/guest"))
	s, _ = Look(t.Context(), nil, sys)
	if len(s.Stale) != 1 || !strings.Contains(s.Stale[0].Why, "bound to cdhash "+hex.EncodeToString(cd)) || s.Stale[0].Path != "usr/bin/guest" {
		t.Fatalf("signed again: %+v", s)
	}
	// another libhao's cache, or one for a newer CPU, is stale too
	_, ht, cd = identity(t, sys, "usr/bin/guest")
	cache(t, filepath.Join(dir, Dir), uuid, strings.Repeat("0", 32), ht, cd)
	if s, _ = Look(t.Context(), nil, sys); len(s.Stale) != 1 || s.Stale[0].Why != "made by another libhao" {
		t.Fatalf("another libhao: %+v", s)
	}
	p := cache(t, filepath.Join(dir, Dir), uuid, gen, ht, cd)
	h, _ := os.ReadFile(p)
	binary.LittleEndian.PutUint64(h[136:], 0x20)
	_ = os.WriteFile(p, h, 0o644)
	if s, _ = Look(t.Context(), nil, sys); len(s.Stale) != 1 || s.Stale[0].Why != "made for a newer CPU" {
		t.Fatalf("newer CPU: %+v", s)
	}
}

func TestNoListNothingToDo(t *testing.T) {
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if s, err := Look(t.Context(), nil, r); err != nil || s.Listed != 0 {
		t.Fatalf("%+v %v", s, err)
	}
}

// OpAOTInstall stages the generator's file with its mode and emits removals for superseded .aot9 sidecars.
func TestInstall(t *testing.T) {
	sys, _ := system(t)
	uuid, ht, cd := identity(t, sys, "usr/bin/guest")
	gen, _ := libhaoUUID(sys)
	from := t.TempDir()
	made := cache(t, from, uuid, gen, ht, cd)
	_ = os.Chmod(made, 0o444)

	var inst producer.Producer
	for _, p := range Producers() {
		if p.Spec().Name == producer.OpAOTInstall {
			inst = p
		}
	}
	fromView, err := artifact.OpenDirView("scratch", from)
	if err != nil {
		t.Fatal(err)
	}
	defer fromView.Close()
	stage := t.TempDir()
	res, err := inst.Run(t.Context(), producer.Request{
		Views:    map[string]artifact.View{"scratch": fromView},
		StageDir: stage,
		Settings: producer.AOTInstallSettings{Programs: []producer.AOTProgram{{Path: "usr/bin/guest", UUID: uuid, Why: "test"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.ReadFile(made)
	got, _ := os.ReadFile(filepath.Join(stage, Dir, uuid+".aot"))
	st, _ := os.Stat(filepath.Join(stage, Dir, uuid+".aot"))
	if string(got) != string(want) || st.Mode().Perm() != 0o444 {
		t.Fatalf("staged %d bytes, mode %v", len(got), st.Mode())
	}
	if res.Delta == nil || len(res.Delta.Entries) != 3 {
		t.Fatalf("unexpected delta: %+v", res.Delta)
	}
	removals := 0
	for _, e := range res.Delta.Entries {
		if e.Verb == delta.VerbRemoved {
			removals++
		}
	}
	if removals != 2 {
		t.Fatalf("expected 2 sidecar removals, got %d", removals)
	}
	// a program the generator wrote nothing for is an error
	emptyView, _ := artifact.OpenDirView("scratch", t.TempDir())
	defer emptyView.Close()
	if _, err := inst.Run(t.Context(), producer.Request{
		Views:    map[string]artifact.View{"scratch": emptyView},
		StageDir: t.TempDir(),
		Settings: producer.AOTInstallSettings{Programs: []producer.AOTProgram{{Path: "usr/bin/guest", UUID: uuid, Why: "test"}}},
	}); err == nil || !strings.Contains(err.Error(), "wrote no") {
		t.Fatalf("want an error, got %v", err)
	}
}

// The slice is the runtime's: /usr/bin/true of a macOS 27 Mac has arm64e and arm64e.x1; hao binds arm64e.
func TestGuestSliceIsTheRuntimes(t *testing.T) {
	mk := func(sub uint32, tag byte) codesig.Slice {
		return codesig.Slice{CPU: codesig.CPUARM64, Sub: sub, Data: []byte{tag}}
	}
	x86 := codesig.Slice{CPU: codesig.CPUX8664, Sub: 3, Data: []byte{'x'}}
	for _, c := range []struct {
		in   []codesig.Slice
		want byte
	}{
		{[]codesig.Slice{x86, mk(0x80000002, 'e'), mk(0x81000002, '1')}, 'e'},
		{[]codesig.Slice{mk(0x81000002, '1'), mk(0x80000002, 'e')}, 'e'},
		{[]codesig.Slice{mk(0, 'a'), mk(0x81000002, '1')}, '1'},
		{[]codesig.Slice{mk(0, 'a'), mk(0, 'b')}, 'a'},
		{[]codesig.Slice{mk(2, 'e'), mk(0x80000002, 'f')}, 'e'},
	} {
		if got := guestSlice(c.in); len(got) != 1 || got[0] != c.want {
			t.Errorf("%v: got %q, want %q", c.in, got, c.want)
		}
	}
	if guestSlice([]codesig.Slice{x86}) != nil {
		t.Error("an x86_64-only file has no guest slice")
	}
}

// TestRealSystem surveys the System folder HAO_REAL_SYSTEM names (a mounted image, or a folder made from one) and logs
// what Look finds.
func TestRealSystem(t *testing.T) {
	dir := os.Getenv("HAO_REAL_SYSTEM")
	if dir == "" {
		t.Skip("HAO_REAL_SYSTEM names no System")
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s, err := Look(t.Context(), nil, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(s.Line())
	for _, p := range append(s.Stale, s.Missing...) {
		t.Logf("%s (%s): %s", p.Path, p.UUID, p.Why)
	}
}
