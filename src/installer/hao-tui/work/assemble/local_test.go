package assemble

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/kit/files"
)

func stagedKit(t *testing.T) *Kit {
	t.Helper()
	dir := t.TempDir()
	put := func(name, text string, mode os.FileMode) {
		p := filepath.Join(dir, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(text), mode))
	}
	kit, err := os.ReadFile("testdata/kit/kit.json")
	must(t, err)
	put("kit.json", string(kit), 0o644)
	put("overlay-plan.json", `{"format":1,"steps":[]}`, 0644)
	put("py/bin/python3.12", "#!/bin/sh\n", 0o755)
	put("py/lib/python3.12/site-packages/pkg.py", "x = 1\n", 0o644)
	put("assembly-source/recovery-tools.py", "tools\n", 0o644)
	put("assembly-source/fl", "fl\n", 0o755)
	put("site/oclp.py", "site\n", 0o644)
	put("hooks/01-darwin27-kernel/kc-hook.sh", "hook\n", 0o755)
	put("hooks/01-darwin27-kernel/inputs/small", "small\n", 0o644)
	put("hooks/02-golden-gate-userspace/inputs/golden_gate_userspace/filesystem.dmg", "25 GB\n", 0o644)
	put("hooks/02-golden-gate-userspace/read-from-share.txt", "golden_gate_userspace   # the macOS 27 images\n\n", 0o644)
	put("post/04-hao-opencore/apply.sh", "post\n", 0o755)
	must(t, os.Symlink("kc-hook.sh", filepath.Join(dir, "hooks/01-darwin27-kernel/link")))
	must(t, files.Record(t.Context(), nil, dir))
	k, err := ReadKit(dir)
	must(t, err)
	return k
}

type background struct{ calls []Call }

func (b *background) Run(_ context.Context, c Call) ([]byte, error) {
	b.calls = append(b.calls, c)
	return nil, nil
}

func TestLocalIsMadeFreshFromTheKit(t *testing.T) {
	k := stagedKit(t)
	dir := filepath.Join(t.TempDir(), "HAO 1", "local") // a second drive mounts with a space in its name
	bin := t.TempDir()                                  // a PATH without install, shasum, cmp and readlink, as in a Recovery
	must(t, os.MkdirAll(filepath.Join(dir, "hooks/stale"), 0o755))
	must(t, os.MkdirAll(filepath.Join(dir, "work-before"), 0o755))
	r := &background{}
	s := Staging{Kit: k, Local: dir, Runner: r, Environ: []string{"PATH=" + bin, "HOME=/var/root", "TMPDIR=/tmp", "PYTHONPATH=/elsewhere"}, Machine: "arm64"}
	var local *Local
	must(t, inStep(t, func(ctx context.Context, rep *work.Report) (err error) {
		local, err = s.Stage(ctx, rep)
		return err
	}))
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(local.Dir)) })
	if strings.Contains(local.Dir, " ") || !strings.HasPrefix(local.Dir, "/private/var/tmp/hao-local.") {
		t.Fatalf("LOCAL: %q", local.Dir)
	}
	if real, _ := filepath.EvalSymlinks(local.Dir); real != mustEval(t, dir) {
		t.Fatalf("LOCAL is %s, not the folder that was given", real)
	}
	for name, want := range map[string]string{"py/bin/python3.12": "#!/bin/sh\n", "source/fl": "fl\n", "site/oclp.py": "site\n",
		"hooks/01-darwin27-kernel/inputs/small": "small\n", "post/04-hao-opencore/apply.sh": "post\n",
		"py/lib/python3.12/site-packages/sitecustomize.py": "import sys\nsys.dont_write_bytecode = True\n"} {
		if got := read(t, local.Dir, name); got != want {
			t.Errorf("%s: %q", name, got)
		}
	}
	if st, _ := os.Stat(filepath.Join(local.Dir, "source/fl")); st.Mode().Perm() != 0o755 {
		t.Errorf("the mode of source/fl: %v", st.Mode())
	}
	if link, _ := os.Readlink(filepath.Join(local.Dir, "hooks/01-darwin27-kernel/link")); link != "kc-hook.sh" {
		t.Errorf("a link in the kit: %q", link)
	}
	// the input a recipe declares read-only is not copied: a link to where it is in the kit
	shared := filepath.Join(local.Dir, "hooks/02-golden-gate-userspace/inputs/golden_gate_userspace")
	if link, _ := os.Readlink(shared); link != filepath.Join(k.Dir, "hooks/02-golden-gate-userspace/inputs/golden_gate_userspace") {
		t.Errorf("the shared input: %q", link)
	}
	if _, err := os.Stat(filepath.Join(local.Dir, "hooks/stale")); err == nil {
		t.Error("what an earlier run left in hooks is still there")
	}
	if _, err := os.Stat(filepath.Join(local.Dir, "work-before")); err != nil {
		t.Error("an earlier run's work folder is gone")
	}
	wrapper := read(t, local.Dir, "recovery-bin/shasum")
	if wrapper != "#!/bin/sh\nexec \""+local.Dir+"/py/bin/python3.12\" -I -B \""+local.Dir+"/source/recovery-tools.py\" shasum \"$@\"\n" {
		t.Errorf("the wrapper: %q", wrapper)
	}
	want := []string{"HOME=/var/root", "PATH=" + local.Dir + "/recovery-bin:" + bin + ":" + local.Dir + "/py/bin", "PYTHONDONTWRITEBYTECODE=1",
		"PYTHONPATH=" + local.Dir + "/site", "TMPDIR=" + local.Dir + "/tmp"}
	if got := slices.Sorted(slices.Values(local.Environ)); !slices.Equal(got, want) {
		t.Errorf("environment: %v", got)
	}
	if len(r.calls) != 1 || !r.calls[0].Background || r.calls[0].Argv[0] != "caffeinate" || r.calls[0].Argv[1] != "-dimsu" || r.calls[0].Argv[2] != "-w" {
		t.Errorf("staying awake: %+v", r.calls)
	}
	// the kit renders into it
	c, err := k.Render(Rendering{Local: local.Dir})
	must(t, err)
	must(t, c.WriteConfig(filepath.Join(local.Dir, "config.json")))
	if c.Python != local.Dir+"/py/bin/python3.12" {
		t.Errorf("python: %s", c.Python)
	}
	// a kit without this machine's Python, and an input that points out of its recipe
	s.Machine, s.Local = "x86_64", local.Dir
	if err := inStep(t, func(ctx context.Context, rep *work.Report) error { _, err := s.Stage(ctx, rep); return err }); err == nil ||
		!strings.Contains(err.Error(), "the kit has no py-x86_64/ CPython") {
		t.Errorf("without py-x86_64: %v", err)
	}
	s.Machine = "arm64"
	must(t, os.WriteFile(filepath.Join(k.Dir, "hooks/01-darwin27-kernel/read-from-share.txt"), []byte("../../../etc\n"), 0o644))
	must(t, os.Remove(filepath.Join(k.Dir, files.ListName)))
	must(t, files.Record(t.Context(), nil, k.Dir))
	if err := inStep(t, func(ctx context.Context, rep *work.Report) error { _, err := s.Stage(ctx, rep); return err }); err == nil ||
		!strings.Contains(err.Error(), "names an input outside its recipe") {
		t.Errorf("an input out of its recipe: %v", err)
	}
}

func mustEval(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	must(t, err)
	return real
}

func TestDamagedKitStopsBeforeLocalProgramsAndBuild(t *testing.T) {
	k := stagedKit(t)
	local := filepath.Join(t.TempDir(), "local")
	must(t, os.WriteFile(filepath.Join(k.Dir, "py/bin/python3.12"), []byte("changed"), 0755))
	r := &background{}
	s := Staging{Kit: k, Local: local, Runner: r}
	err := inStep(t, func(ctx context.Context, rep *work.Report) error { _, err := s.Stage(ctx, rep); return err })
	if err == nil || len(r.calls) != 0 {
		t.Fatalf("stage returned %v after %d programs", err, len(r.calls))
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Fatalf("unsafe local created: %v", err)
	}
	b, f, ran := loopBuild(t)
	b.Config, err = k.Render(Rendering{Local: local, NoCryptexCache: true})
	must(t, err)
	b.CheckKit = nil
	err = began(t, b)
	if err == nil || !strings.Contains(err.Error(), "differ from the list") || len(f.calls) != 0 || len(*ran) != 0 {
		t.Fatalf("build returned %v after %d calls and %v", err, len(f.calls), *ran)
	}
}

func TestRecoveryAwakeUsesVerifiedPrivateCopies(t *testing.T) {
	k := stagedKit(t)
	local := t.TempDir()
	old := places["caffeinate"]
	places["caffeinate"] = filepath.Join(local, "absent")
	t.Cleanup(func() { places["caffeinate"] = old })
	r := &background{}
	s := Staging{Kit: k, Local: local, Runner: r, Machine: "arm64"}
	must(t, inStep(t, func(ctx context.Context, rep *work.Report) error { _, err := s.Stage(ctx, rep); return err }))
	if len(r.calls) != 1 {
		t.Fatal(r.calls)
	}
	args := r.calls[0].Argv
	if len(args) < 5 || args[0] != filepath.Join(local, "py/bin/python3.12") || args[3] != filepath.Join(local, "source/recovery-tools.py") {
		t.Fatal(args)
	}
}

func TestOwnershipExceptionIsLimitedToBootedInstallerRecovery(t *testing.T) {
	stick := t.TempDir()
	dir := filepath.Join(stick, "kit")
	must(t, os.Mkdir(dir, 0755))
	for _, tc := range []struct {
		uid            int
		dir, stick     string
		recovery, want bool
	}{
		{0, dir, stick, true, true}, {1, dir, stick, true, false}, {0, dir, stick, false, false},
		{0, t.TempDir(), stick, true, false}, {0, dir, "", true, false},
	} {
		if got := installerRecovery(tc.dir, tc.stick, tc.uid, func() bool { return tc.recovery }); got != tc.want {
			t.Fatalf("%+v: %t", tc, got)
		}
	}
}
