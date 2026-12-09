package runtime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/codesig"
)

// The cases of cryptex_stubs.embed on a small cryptex of its own: no Apple binaries.

const osPrefix = "System/Volumes/Preboot/Cryptexes/OS/"

// cryptexFixture is a payload whose manifest lists ENTRIES and a mounted OS cryptex with one program, usr/bin/prog.
type cryptexFixture struct {
	t                    *testing.T
	payload, mount       string
	guest, stub, result  []byte
	entries              []map[string]any
	inode                uint64
	manifestAfterEntries func(m map[string]any)
}

func newCryptex(t *testing.T) *cryptexFixture {
	base := t.TempDir()
	c := &cryptexFixture{t: t, payload: base + "/payload", mount: base + "/mount"}
	c.guest, c.stub = executable(codesig.CPUARM64, "2", "guest"), executable(codesig.CPUX8664, "5", "stub")
	c.result, _ = codesig.Combine(c.guest, c.stub, false)
	put(t, c.mount+"/usr/bin/prog", c.guest)
	put(t, c.payload+"/embed/stubs/prog.stub", c.stub)
	c.entries = []map[string]any{c.entry("usr/bin/prog")}
	var st syscall.Stat_t
	syscall.Stat(c.mount+"/usr/bin/prog", &st)
	c.inode = st.Ino
	return c
}

func (c *cryptexFixture) entry(rel string) map[string]any {
	return map[string]any{"path": osPrefix + rel, "stub": "stubs/prog.stub", "source_sha256": work.SHA256(c.guest), "result_sha256": work.SHA256(c.result)}
}

func (c *cryptexFixture) embed(name string) (int, int, error) {
	c.t.Helper()
	files := []any{map[string]any{"path": "usr/bin/other", "stub": "stubs/prog.stub"}} // the System's: not the cryptex's
	for _, e := range c.entries {
		files = append(files, e)
	}
	m := map[string]any{"files": files}
	if c.manifestAfterEntries != nil {
		c.manifestAfterEntries(m)
	}
	data, _ := json.Marshal(m)
	put(c.t, c.payload+"/embed/manifest.json", data)
	l, err := ReadLaunchers(c.payload)
	if err != nil {
		return 0, 0, err
	}
	return l.Embed(name, c.mount)
}

func (c *cryptexFixture) program() []byte {
	b, _ := os.ReadFile(c.mount + "/usr/bin/prog")
	return b
}

func TestCryptexLaunchers(t *testing.T) {
	c := newCryptex(t)
	c.entries = append(c.entries, c.entry("usr/bin/prog")) // listed twice: once
	n, already, err := c.embed("OS")
	var st syscall.Stat_t
	syscall.Stat(c.mount+"/usr/bin/prog", &st)
	if err != nil || n != 1 || already != 0 || !bytes.Equal(c.program(), c.result) || st.Ino != c.inode {
		t.Fatal("the launcher was not embedded in place", n, already, err)
	}
	if n, already, err = c.embed("OS"); err != nil || n != 1 || already != 1 {
		t.Fatal("a program with its launcher is not counted as embedded already", n, already, err)
	}
	// a cryptex the payload has no launchers for: nothing is read, not even the names
	c.entries[0]["stub"] = "/abs"
	if n, already, err = c.embed("App"); err != nil || n != 0 || already != 0 {
		t.Fatal(n, already, err)
	}
	if l, _ := ReadLaunchers(c.payload); len(must(l.Programs("OS"))) != 1 {
		t.Fatal("a path listed twice is one program")
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// The program is user-immutable, as an owner may make it: the flag comes off for the write and goes back on.
func TestCryptexLauncherKeepsFlags(t *testing.T) {
	c := newCryptex(t)
	prog := c.mount + "/usr/bin/prog"
	if err := unix.Chflags(prog, unix.UF_IMMUTABLE|unix.UF_HIDDEN); err != nil {
		t.Skip("cannot set uchg here:", err)
	}
	defer unix.Chflags(prog, 0)
	n, _, err := c.embed("OS")
	var st unix.Stat_t
	unix.Lstat(prog, &st)
	if err != nil || n != 1 || !bytes.Equal(c.program(), c.result) || st.Flags != unix.UF_IMMUTABLE|unix.UF_HIDDEN {
		t.Fatalf("%v %d flags %#x", err, n, st.Flags)
	}
}

func TestCryptexLauncherRefusals(t *testing.T) {
	const prog = osPrefix + "usr/bin/prog"
	cases := []struct {
		name   string
		change func(c *cryptexFixture)
		want   string
	}{
		{"missing", func(c *cryptexFixture) { os.Remove(c.mount + "/usr/bin/prog") }, prog + " (missing)"},
		{"a link", func(c *cryptexFixture) {
			os.Remove(c.mount + "/usr/bin/prog")
			os.Symlink("other", c.mount+"/usr/bin/prog")
		}, prog + " (missing)"},
		{"a folder that is a link", func(c *cryptexFixture) {
			os.Rename(c.mount+"/usr/bin", c.mount+"/usr/real")
			os.Symlink("real", c.mount+"/usr/bin")
		}, prog + " (" + prog[len(osPrefix):] + ": usr/bin is a symbolic link)"},
		{"another source", func(c *cryptexFixture) { put(c.t, c.mount+"/usr/bin/prog", executable(codesig.CPUARM64, "3", "other")) }, prog + " (source hash differs)"},
		{"another result", func(c *cryptexFixture) { c.entries[0]["result_sha256"] = work.SHA256([]byte("x")) }, prog + " (merge result differs)"},
		{"translate", func(c *cryptexFixture) { c.entries[0]["mode"] = "translate" }, prog + " (translate entries are not supported in a cryptex)"},
		{"bound outside", func(c *cryptexFixture) {
			c.entries[0]["bound"] = []any{map[string]any{"slot": -1, "file": "System/Library/Info.plist", "sha256": "x"}}
		}, prog + " (" + prog + ": System/Library/Info.plist is not in the OS cryptex)"},
		{"bound but unsigned", func(c *cryptexFixture) {
			c.entries[0]["bound"] = []any{map[string]any{"slot": -1, "file": osPrefix + "usr/bin/Info.plist", "sha256": "x"}}
		}, prog + " (stub slot -1 is empty but the manifest says bound)"},
		{"stub through a link", func(c *cryptexFixture) {
			os.Rename(c.payload+"/embed/stubs", c.payload+"/embed/real")
			os.Symlink("real", c.payload+"/embed/stubs")
		}, prog + " (stubs/prog.stub: stubs is a symbolic link)"},
		{"eleven", func(c *cryptexFixture) {
			for i := range 11 {
				c.entries = append(c.entries, c.entry(fmt.Sprintf("usr/bin/gone%02d", i)))
			}
		}, "OS cryptex: 11 of 12 hao stubs not embedded: " + osPrefix + "usr/bin/gone00 (missing); "},
		// what the Python does not catch stops the step at once
		{"an unsafe name", func(c *cryptexFixture) { c.entries[0]["stub"] = "../stub" }, "embed/manifest.json: unsafe path '../stub'"},
		{"an unsafe name elsewhere", func(c *cryptexFixture) {
			c.manifestAfterEntries = func(m map[string]any) {
				m["files"] = append(m["files"].([]any), map[string]any{"path": "/usr/bin/x", "stub": "s"})
			}
		}, "embed/manifest.json: unsafe path '/usr/bin/x'"},
		{"no stub file", func(c *cryptexFixture) { os.Remove(c.payload + "/embed/stubs/prog.stub") }, "no such file"},
		{"an x86_64 program", func(c *cryptexFixture) {
			both, _ := codesig.Combine(c.guest, executable(codesig.CPUX8664, "6", "native"), false)
			put(c.t, c.mount+"/usr/bin/prog", both)
			c.entries[0]["source_sha256"] = work.SHA256(both)
		}, prog + ": base already has an x86_64 slice"},
	}
	for _, k := range cases {
		t.Run(k.name, func(t *testing.T) {
			c := newCryptex(t)
			k.change(c)
			before := c.program()
			_, _, err := c.embed("OS")
			if err == nil || !strings.Contains(err.Error(), k.want) {
				t.Fatalf("got %v, want %q", err, k.want)
			}
			if k.name == "eleven" { // as the Python: the programs that could be embedded were, and the first ten refusals are listed
				if !bytes.Equal(c.program(), c.result) || !strings.Contains(err.Error(), "gone09") || strings.Contains(err.Error(), "gone10") {
					t.Error("not the first ten refusals, or the good program was not embedded")
				}
			} else if !bytes.Equal(c.program(), before) {
				t.Error("the program was changed")
			}
		})
	}
}

// FuzzLaunchers: a damaged manifest is refused with an error, never a fault, and nothing outside the cryptex is written.
func FuzzLaunchers(f *testing.F) {
	f.Add([]byte(`{"files": [{"path": "usr/bin/other", "stub": "stubs/prog.stub"}, {"path": "` + osPrefix + `usr/bin/prog", "stub": "stubs/prog.stub",
 "source_sha256": "a", "result_sha256": "b", "bound": [{"slot": -1, "file": "` + osPrefix + `usr/bin/Info.plist", "sha256": "x"}, "file", 3]}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		c := newCryptex(t)
		put(t, c.payload+"/embed/manifest.json", data)
		l, err := ReadLaunchers(c.payload)
		if err != nil {
			return
		}
		l.Programs("App")
		l.Embed("OS", c.mount)
	})
}
