package assemble

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/artifact"
	"github.com/lythka/hao/core/producer"
)

// Only the test doubles allow substituting a runner. Their dispatch keys stay fixed.
type testProducer struct{ producer.Producer }

func overrideProducer(t *testing.T, name string, run func(context.Context, producer.Request) (producer.Result, error)) {
	t.Helper()
	p, _ := producer.Default().Get(name)
	fake, ok := p.(*testProducer)
	if !ok {
		t.Fatalf("missing test double for %q", name)
	}
	original := fake.Producer
	t.Cleanup(func() { fake.Producer = original })
	fake.Producer = producer.NewFunc(original.Spec(), run)
}

func init() {
	registerTestDoubles(producer.Default())
}

// registerTestDoubles registers lightweight fake producers so plan/assemble unit tests
// run without importing the producers module or root register wiring.
func registerTestDoubles(reg *producer.Registry) {
	register := func(p producer.Producer) { reg.MustRegister(&testProducer{p}) }
	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpTahoeInstall,
		Family: "inputs",
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		tr := req.Settings.(producer.TahoeInstallRequest)
		raw, err := os.ReadFile(filepath.Join(tr.ArtifactDir, "manifest.json"))
		if err != nil {
			return producer.Result{}, err
		}
		var m struct {
			Entries []struct {
				Role       string            `json:"role"`
				Path       string            `json:"path"`
				Kind       string            `json:"kind"`
				Mode       string            `json:"mode"`
				Flags      string            `json:"flags"`
				LinkTarget string            `json:"link_target"`
				Xattrs     map[string]string `json:"xattrs"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return producer.Result{}, err
		}
		for _, e := range m.Entries {
			if e.Role != tr.Role {
				continue
			}
			dst := filepath.Join(tr.TargetRoot.Name(), filepath.FromSlash(e.Path))
			switch e.Kind {
			case "directory":
				if err := os.MkdirAll(dst, 0o755); err != nil {
					return producer.Result{}, err
				}
			case "symlink":
				_ = os.Remove(dst)
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return producer.Result{}, err
				}
				if err := os.Symlink(e.LinkTarget, dst); err != nil {
					return producer.Result{}, err
				}
			case "file":
				src := filepath.Join(tr.ArtifactDir, "payload", e.Role, filepath.FromSlash(e.Path))
				b, err := os.ReadFile(src)
				if err != nil {
					return producer.Result{}, err
				}
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return producer.Result{}, err
				}
				_ = os.Remove(dst)
				if err := os.WriteFile(dst, b, 0o644); err != nil {
					return producer.Result{}, err
				}
				if e.Mode != "" {
					if mode, err := strconv.ParseUint(e.Mode, 8, 32); err == nil {
						_ = os.Chmod(dst, fs.FileMode(mode))
					}
				}
				for k, hexVal := range e.Xattrs {
					if val, err := hex.DecodeString(hexVal); err == nil {
						_ = unix.Setxattr(dst, k, val, 0)
					}
				}
				if e.Flags != "" {
					if flags, err := strconv.ParseUint(e.Flags, 16, 32); err == nil && flags != 0 {
						_ = unix.Chflags(dst, int(flags))
					}
				}
			}
		}
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpHardwareIntelKDK,
		Family: "inputs",
		Pure:   true,
		Reads:  []string{"kdk"},
		Writes: []string{"system"},
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		srcDir := req.Views["kdk"].Root().Name()
		err := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(srcDir, p)
			if rel == "." {
				return os.MkdirAll(req.StageDir, 0o755)
			}
			dst := filepath.Join(req.StageDir, rel)
			if d.IsDir() {
				return os.MkdirAll(dst, 0o755)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(dst, b, 0o644)
		})
		return producer.Result{Output: producer.HardwareIntelKDKResult{}}, err
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpHardwareApply,
		Family: "inputs",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{Output: producer.HardwareApplyResult{}}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:        producer.OpKernelLink,
		Family:      "kernel",
		HookRecipes: []string{"darwin27-kernel"},
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		hc := req.Settings.(producer.HookContext)
		if testKernelLinkHook != nil {
			testKernelLinkHook(hc)
		}
		pre := filepath.Join(hc.Folder, "prelinked")
		for _, name := range []string{"BootKernelExtensions.kc", "BootKernelExtensions.kc.elides", "SystemKernelExtensions.kc"} {
			b, err := os.ReadFile(filepath.Join(pre, name))
			if err != nil {
				continue
			}
			dsts := []string{filepath.Join(hc.SystemRoot.Name(), "System/Library/KernelCollections", name)}
			if name != "SystemKernelExtensions.kc" {
				dsts = append(dsts, filepath.Join(hc.PrebootRoot.Name(), hc.Group, "boot", "System/Library/KernelCollections", name))
			}
			for _, dst := range dsts {
				if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
					return producer.Result{}, err
				}
				if err := os.WriteFile(dst, b, 0o644); err != nil {
					return producer.Result{}, err
				}
			}
		}
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:        producer.OpCryptexSeal,
		Family:      "cryptex",
		HookRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpCryptexPreflight,
		Family: "cryptex",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpOpenCoreAudit,
		Family: "efi",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpOpenCoreDropAppleDbl,
		Family: "efi",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	register(producer.NewFunc(producer.Spec{
		Name:   producer.OpOpenCoreEarlyKexts,
		Family: "efi",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	// Stamp every test double so implementation-aware cache keys resolve deterministically.
	stamps := map[string]string{}
	for _, sp := range reg.All() {
		stamps[sp.Name] = string(artifact.DigestBytes([]byte("test-double:" + sp.Name)))
	}
	reg.SetStamps(stamps)
}
