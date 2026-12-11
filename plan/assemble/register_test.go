package assemble

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

func init() {
	registerTestDoubles(producer.Default())
}

// registerTestDoubles registers lightweight fake producers so plan/assemble unit tests
// run without importing the producers module or root register wiring.
func registerTestDoubles(reg *producer.Registry) {
	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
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

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:   producer.OpHardwareIntelKDK,
		Family: "inputs",
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		kr := req.Settings.(producer.HardwareIntelKDKRequest)
		err := filepath.WalkDir(kr.ExtensionsDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(kr.ExtensionsDir, p)
			if rel == "." {
				return os.MkdirAll(kr.OutDir, 0o755)
			}
			dst := filepath.Join(kr.OutDir, rel)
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

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:   producer.OpHardwareApply,
		Family: "inputs",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{Output: producer.HardwareApplyResult{}}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:        producer.OpKernelLink,
		Family:      "kernel",
		HookRecipes: []string{"darwin27-kernel"},
	}, func(_ context.Context, req producer.Request) (producer.Result, error) {
		hc := req.Settings.(producer.HookContext)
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

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:        producer.OpCryptexSeal,
		Family:      "cryptex",
		HookRecipes: []string{"golden-gate-userspace", "golden-gate-shared-cache-install"},
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:   producer.OpCryptexPreflight,
		Family: "cryptex",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:   producer.OpOpenCoreAudit,
		Family: "efi",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
		Name:   producer.OpOpenCoreDropAppleDbl,
		Family: "efi",
	}, func(context.Context, producer.Request) (producer.Result, error) {
		return producer.Result{}, nil
	}))

	registerFakeCache := func(op, prefix string, count int) {
		reg.RegisterOrReplace(producer.NewFunc(producer.Spec{
			Name:   op,
			Family: "caches",
		}, func(_ context.Context, req producer.Request) (producer.Result, error) {
			cr := req.Settings.(producer.CacheGenRequest)
			var files []producer.CacheGenFile
			for i := range count {
				rel := fmt.Sprintf("Library/Caches/hao-test/%s-%d.dat", prefix, i)
				abs := filepath.Join(cr.DataRoot, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
					return producer.Result{}, err
				}
				data := []byte(fmt.Sprintf("%s-%d", prefix, i))
				if err := os.WriteFile(abs, data, 0o644); err != nil {
					return producer.Result{}, err
				}
				files = append(files, producer.CacheGenFile{
					RelPath: rel,
					SHA256:  work.SHA256(data),
					Size:    int64(len(data)),
					Reason:  "fake cache test output",
				})
			}
			return producer.Result{Output: producer.CacheGenResult{Files: files}}, nil
		}))
	}
	registerFakeCache(producer.OpCachesShaderRequests, "shader", 2)
	registerFakeCache(producer.OpCachesIcons, "icon", 3)
	registerFakeCache(producer.OpCachesSeeds, "seed", 6)
}
