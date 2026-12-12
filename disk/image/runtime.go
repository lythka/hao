package image

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/delta"
	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

// ApplyRuntimeEmbedPlan executes a pure RuntimeEmbedPlan staged under stageDir onto the
// mounted System root, preserving hard-link inodes for rewritten programs, SF_RESTRICTED flags,
// and root:wheel AOT directories, and recording every mutation into led.
func ApplyRuntimeEmbedPlan(ctx context.Context, stageDir, systemPath string, plan *producer.RuntimeEmbedPlan, led *delta.Ledger, patchName string) error {
	if plan == nil {
		return nil
	}
	if systemPath == "" {
		return errors.New("apply runtime embed plan: empty system path")
	}
	isRoot := os.Geteuid() == 0
	for _, f := range plan.Installs {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		rel := strings.TrimPrefix(filepath.ToSlash(f.Path), "/")
		if !delta.PlainPath(rel) {
			return fmt.Errorf("apply runtime embed plan: unsafe path %q", f.Path)
		}
		raw, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		dst := filepath.Join(systemPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if isRoot {
			_ = unix.Chflags(dst, 0)
		}
		mode := os.FileMode(f.Mode & 0o777)
		if mode == 0 {
			mode = 0o644
		}
		if err := writeFileAtomic(dst, raw, mode); err != nil {
			return err
		}
		if isRoot {
			_ = os.Chown(dst, 0, 0)
			if f.Restrict {
				_ = unix.Chflags(dst, int(flagSFRestricted))
			}
		}
		if led != nil {
			st, err := os.Lstat(dst)
			if err != nil {
				return err
			}
			if err := led.RecordInstall(delta.PartSystem, delta.Entry{
				Path: rel, Kind: delta.KindFile, SHA256: work.SHA256(raw), Size: int64(len(raw)),
				Mode: delta.PermissionMode(st.Mode()), Patch: patchName, Status: delta.StatusTested,
				Reason: "hao runtime payload file",
			}); err != nil {
				return err
			}
		}
	}
	for _, rel := range plan.Rewrites {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
		if !delta.PlainPath(rel) {
			return fmt.Errorf("apply runtime embed plan: unsafe rewrite path %q", rel)
		}
		merged, err := os.ReadFile(filepath.Join(stageDir, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		dst := filepath.Join(systemPath, filepath.FromSlash(rel))
		fd, err := unix.Open(dst, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("rewrite %s: %w", rel, err)
		}
		f := os.NewFile(uintptr(fd), dst)
		_, werr := f.WriteAt(merged, 0)
		if werr == nil {
			werr = f.Truncate(int64(len(merged)))
		}
		if err := errors.Join(werr, f.Close()); err != nil {
			return fmt.Errorf("rewrite %s: %w", rel, err)
		}
		if led != nil {
			st, err := os.Lstat(dst)
			if err != nil {
				return err
			}
			if err := led.RecordInstall(delta.PartSystem, delta.Entry{
				Path: rel, Kind: delta.KindFile, SHA256: work.SHA256(merged), Size: int64(len(merged)),
				Mode: delta.PermissionMode(st.Mode()), Patch: patchName, Status: delta.StatusTested,
				Reason: "hao runtime x86_64 launcher stub",
			}); err != nil {
				return err
			}
		}
	}
	if len(plan.Rewrites) > 0 {
		unix.Sync()
	}
	if led != nil {
		for _, rel := range plan.RewriteAliases {
			rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
			if !delta.PlainPath(rel) {
				continue
			}
			dst := filepath.Join(systemPath, filepath.FromSlash(rel))
			st, err := os.Lstat(dst)
			if err != nil {
				return fmt.Errorf("record runtime alias %s: %w", rel, err)
			}
			sum, err := work.HashFile(ctx, nil, dst, nil)
			if err != nil {
				return fmt.Errorf("record runtime alias %s: %w", rel, err)
			}
			if err := led.RecordInstall(delta.PartSystem, delta.Entry{
				Path: rel, Kind: delta.KindFile, SHA256: sum, Size: st.Size(),
				Mode: delta.PermissionMode(st.Mode()), Patch: patchName, Status: delta.StatusTested,
				Reason: "hao runtime x86_64 launcher stub",
			}); err != nil {
				return err
			}
		}
	}
	for _, rel := range plan.EnsureDirs {
		d := filepath.Join(systemPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o755)
		if isRoot {
			_ = os.Chown(d, 0, 0)
		}
	}
	for _, rel := range plan.Removals {
		rel = strings.TrimPrefix(filepath.ToSlash(rel), "/")
		if !delta.PlainPath(rel) {
			continue
		}
		_ = os.Remove(filepath.Join(systemPath, filepath.FromSlash(rel)))
		if led != nil {
			if err := led.RecordRemove(delta.PartSystem, rel, patchName, "stale AOT cache removed by hao runtime", delta.StatusTested); err != nil {
				return err
			}
		}
	}
	return plan.StopErr
}

// ApplyKernelLinkPlan executes a pure KernelLinkPlan onto mounted System and Preboot roots.
// When plan.Prelinked is false, disk/image runs the staged kmutil tool to link BootKC and SystemKC
// into plan.BuildDir, extracts BootKC members for the elides list, and cleans up plan.BuildDir
// before installing the three collections onto System and the first two onto Preboot.
func ApplyKernelLinkPlan(
	ctx context.Context,
	stageDir string,
	sys, pre *os.Root,
	plan *producer.KernelLinkPlan,
	runTool func(context.Context, string, ...string) error,
	led *delta.Ledger,
	patchName string,
) error {
	if plan == nil {
		return errors.New("apply kernel link plan: nil plan")
	}
	if !plan.Prelinked {
		toolDir := filepath.Join(stageDir, "tool")
		if plan.NeedsTahoeBuilder {
			if err := runTool(ctx, "codesign", "-s", "-", "-f", filepath.Join(toolDir, "kcbuilder.dylib")); err != nil {
				return err
			}
		}
		tool := filepath.Join(toolDir, "kmutil")
		if err := runTool(ctx, "codesign", "-s", "-", "-f", tool); err != nil {
			return err
		}
		if err := sys.RemoveAll(plan.BuildDir); err != nil {
			return err
		}
		if err := sys.Mkdir(plan.BuildDir, 0o755); err != nil {
			return err
		}
		defer sys.RemoveAll(plan.BuildDir)
		base := []string{"-a", "x86_64", "--allow-missing-kdk", "-R", sys.Name(), "-k", filepath.Join(sys.Name(), plan.KernelPath), "-V", "release", "-B", "/" + plan.BuildDir + "/" + plan.Names[0]}
		if err := runTool(ctx, tool, append([]string{"create", "-n", "boot"}, base...)...); err != nil {
			return err
		}
		f, err := sys.Open(path.Join(plan.BuildDir, plan.Names[0]))
		if err != nil {
			return err
		}
		ids, err := filesetMembers(f)
		f.Close()
		if err != nil {
			return err
		}
		ids = slices.DeleteFunc(ids, func(s string) bool { return s == "com.apple.kernel" })
		if len(ids) == 0 {
			return errors.New("BootKC contains no kexts")
		}
		if err := sys.WriteFile(path.Join(plan.BuildDir, plan.Names[1]), []byte(strings.Join(ids, "\n")+"\n"), 0o644); err != nil {
			return err
		}
		args := append([]string{"create", "-n", "sys"}, base...)
		args = append(args, "-S", "/"+plan.BuildDir+"/"+plan.Names[2])
		for _, id := range ids {
			args = append(args, "--elide-identifier", id)
		}
		if err := runTool(ctx, tool, args...); err != nil {
			return err
		}
		stageRoot, err := os.OpenRoot(stageDir)
		if err != nil {
			return err
		}
		defer stageRoot.Close()
		for _, name := range plan.Names {
			if err := copyRootFile(sys, path.Join(plan.BuildDir, name), stageRoot, path.Join(plan.CollectionsDir, name), 0o644); err != nil {
				return err
			}
		}
	}
	stageRoot, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer stageRoot.Close()
	for i, name := range plan.Names {
		rel := path.Join(plan.CollectionsDir, name)
		if err := copyRootFile(stageRoot, rel, sys, rel, 0o644); err != nil {
			return err
		}
		if i < len(plan.BootNames) && pre != nil {
			if err := copyRootFile(stageRoot, rel, pre, path.Join(plan.Group, "boot", rel), 0o644); err != nil {
				return err
			}
		}
		if led != nil {
			full := filepath.Join(sys.Name(), filepath.FromSlash(rel))
			st, err := os.Lstat(full)
			if err != nil {
				return err
			}
			sum, err := work.HashFile(ctx, nil, full, nil)
			if err != nil {
				return err
			}
			if err := led.RecordInstall(delta.PartSystem, delta.Entry{
				Path: rel, Kind: delta.KindFile, SHA256: sum, Size: st.Size(),
				Mode: delta.PermissionMode(st.Mode()), Patch: patchName, Status: delta.StatusTested,
				Reason: "linked Intel Darwin 27 kernel collection",
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyRootFile(from *os.Root, src string, to *os.Root, dst string, mode os.FileMode) error {
	f, err := from.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = to.MkdirAll(path.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".hao-tmp"
	if err = to.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := to.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer to.Remove(tmp)
	_, err = io.Copy(out, f)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return err
	}
	return to.Rename(tmp, dst)
}

func filesetMembers(f io.ReaderAt) ([]string, error) {
	var h [32]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return nil, err
	}
	u := binary.LittleEndian.Uint32
	if u(h[:]) != 0xfeedfacf || u(h[4:]) != 0x01000007 || u(h[12:]) != 12 {
		return nil, errors.New("expected x86_64 MH_FILESET")
	}
	end := int64(32) + int64(u(h[20:]))
	pos := int64(32)
	var ids []string
	for range u(h[16:]) {
		if _, err := f.ReadAt(h[:8], pos); err != nil {
			return nil, err
		}
		cmd, size := u(h[:]), int64(u(h[4:]))
		if size < 8 || pos+size > end {
			return nil, errors.New("invalid collection load command")
		}
		if cmd == 0x80000035 {
			if size < 32 {
				return nil, errors.New("short fileset entry")
			}
			if _, err := f.ReadAt(h[:4], pos+24); err != nil {
				return nil, err
			}
			name := int64(u(h[:]))
			if name < 32 || name >= size || size-name > 65536 {
				return nil, errors.New("invalid fileset name")
			}
			b := make([]byte, size-name)
			if _, err := f.ReadAt(b, pos+name); err != nil {
				return nil, err
			}
			i := bytes.IndexByte(b, 0)
			if i <= 0 || !utf8.Valid(b[:i]) {
				return nil, errors.New("invalid fileset identifier")
			}
			ids = append(ids, string(b[:i]))
		}
		pos += size
	}
	slices.Sort(ids)
	return ids, nil
}
