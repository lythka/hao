// Package kernel links or installs the three Darwin 27 kernel collection files.
package kernel

import (
	"bytes"
	"context"
	"debug/macho"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/lythka/hao/core/producer"
	"github.com/lythka/hao/core/work"
)

const collections = "System/Library/KernelCollections"
const buildDir = ".darwin27-kc-build"
const kernelPath = "System/Library/Kernels/kernel"

var names = []string{"BootKernelExtensions.kc", "BootKernelExtensions.kc.elides", "SystemKernelExtensions.kc"}

// Members reads LC_FILESET_ENTRY identifiers without loading an entire collection.
func Members(f io.ReaderAt) ([]string, error) {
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

// digest is the sha256 of P. Unlike work.HashFile it follows a link that stays inside the root.
func digest(ctx context.Context, r *os.Root, p string) (string, error) {
	f, err := r.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum, _, err := work.Hash(ctx, f, nil)
	return sum, err
}

func install(from *os.Root, src string, to *os.Root, dst string, mode os.FileMode) error {
	f, err := from.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = to.MkdirAll(path.Dir(dst), 0755); err != nil {
		return err
	}
	tmp := dst + ".hao-tmp"
	if err = to.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := to.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer to.Remove(tmp)
	_, err = io.Copy(out, f)
	if err == nil {
		err = out.Chmod(mode)
	}
	closeErr := out.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	return to.Rename(tmp, dst)
}

func checkPrelinked(ctx context.Context, h *os.Root, kernel string) error {
	b, err := h.ReadFile("prelinked/prelinked.json")
	if err != nil {
		return err
	}
	var m struct {
		Files  map[string]string
		Kernel string `json:"kernel_sha256"`
	}
	if err = json.Unmarshal(b, &m); err != nil {
		return err
	}
	if m.Kernel != kernel || len(m.Files) != len(names) {
		return errors.New("prelinked kernel or inventory differs")
	}
	for _, name := range names {
		got, err := digest(ctx, h, path.Join("prelinked", name))
		if err != nil {
			return err
		}
		if got != m.Files[name] {
			return fmt.Errorf("prelinked digest differs for %s", name)
		}
	}
	return nil
}

// intelTool selects the Intel slice and makes it load the staged Tahoe builder.
func intelTool(data []byte) ([]byte, error) {
	if len(data) < 8 {
		return nil, io.ErrUnexpectedEOF
	}
	be := binary.BigEndian
	magic := be.Uint32(data)
	if magic == 0xcafebabe || magic == 0xcafebabf {
		width := 20
		if magic == 0xcafebabf {
			width = 32
		}
		n := uint64(be.Uint32(data[4:]))
		if n > uint64((len(data)-8)/width) {
			return nil, errors.New("short universal kmutil header")
		}
		var thin []byte
		for i := range int(n) {
			entry := data[8+i*width:]
			if be.Uint32(entry) != uint32(macho.CpuAmd64) {
				continue
			}
			off, size := uint64(be.Uint32(entry[8:])), uint64(be.Uint32(entry[12:]))
			if width == 32 {
				off, size = be.Uint64(entry[8:]), be.Uint64(entry[16:])
			}
			if off > uint64(len(data)) || size > uint64(len(data))-off {
				return nil, errors.New("invalid Intel slice bounds")
			}
			thin = data[off : off+size]
			break
		}
		data = thin
	}
	f, err := macho.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if f.Cpu != macho.CpuAmd64 {
		return nil, errors.New("no Intel kmutil")
	}
	pos, count := 32, 0
	for _, load := range f.Loads {
		b := load.Raw()
		switch f.ByteOrder.Uint32(b) {
		case 0xc, 0x80000018, 0x8000001f, 0x80000023:
			if len(b) < 24 {
				return nil, errors.New("short dylib command")
			}
			i := int(f.ByteOrder.Uint32(b[8:]))
			if i < 24 || i >= len(b) {
				return nil, errors.New("invalid dylib name")
			}
			if name, _, _ := bytes.Cut(b[i:], []byte{0}); string(name) == "/usr/lib/libKernelCollectionBuilder.dylib" {
				out := data[pos+i : pos+len(b)]
				clear(out)
				copy(out, "@executable_path/kcbuilder.dylib")
				count++
			}
		}
		pos += len(b)
	}
	if count != 1 {
		return nil, errors.New("expected one Tahoe builder dependency")
	}
	return data, nil
}

// parseDarwinMajor returns the major version from a kern.osrelease string such as "27.2.0", or 0 if unparseable.
func parseDarwinMajor(rel string) int {
	head, _, _ := strings.Cut(strings.TrimSpace(rel), ".")
	n, err := strconv.Atoi(head)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func hostDarwinMajor() int {
	rel, err := unix.Sysctl("kern.osrelease")
	if err != nil {
		return 0
	}
	return parseDarwinMajor(rel)
}

// needsTahoeBuilder reports whether Tahoe's x86_64 libKernelCollectionBuilder.dylib must be loaded instead of the
// running OS's: Intel hosts (macOS 27 Recovery/runtime) and Apple silicon hosts on macOS 27+ (Darwin 26+), whose
// system builder refuses -a x86_64. Tahoe arm64 (Darwin 25) links natively without Rosetta.
func needsTahoeBuilder(arch string, darwinMajor int) bool {
	return arch == "amd64" || darwinMajor >= 26
}

type Run func(context.Context, string, ...string) error

func build(ctx context.Context, sys, h *os.Root, run Run) error {
	dir, err := os.MkdirTemp("", "hao-kmutil-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	w, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer w.Close()
	b, err := h.ReadFile("inputs/tahoe_kmutil")
	if err != nil {
		return err
	}
	if needsTahoeBuilder(runtime.GOARCH, hostDarwinMajor()) {
		b, err = intelTool(b)
		if err != nil {
			return err
		}
		if err = install(h, "inputs/tahoe_kc_builder", w, "kcbuilder.dylib", 0644); err != nil {
			return err
		}
		if err = run(ctx, "codesign", "-s", "-", "-f", filepath.Join(dir, "kcbuilder.dylib")); err != nil {
			return err
		}
	}
	if err = w.WriteFile("kmutil", b, 0755); err != nil {
		return err
	}
	tool := filepath.Join(dir, "kmutil")
	if err = run(ctx, "codesign", "-s", "-", "-f", tool); err != nil {
		return err
	}
	base := []string{"-a", "x86_64", "--allow-missing-kdk", "-R", sys.Name(), "-k", filepath.Join(sys.Name(), kernelPath), "-V", "release", "-B", "/" + buildDir + "/" + names[0]}
	if err = run(ctx, tool, append([]string{"create", "-n", "boot"}, base...)...); err != nil {
		return err
	}
	f, err := sys.Open(path.Join(buildDir, names[0]))
	if err != nil {
		return err
	}
	ids, err := Members(f)
	f.Close()
	if err != nil {
		return err
	}
	ids = slices.DeleteFunc(ids, func(s string) bool { return s == "com.apple.kernel" })
	if len(ids) == 0 {
		return errors.New("BootKC contains no kexts")
	}
	if err = sys.WriteFile(path.Join(buildDir, names[1]), []byte(strings.Join(ids, "\n")+"\n"), 0644); err != nil {
		return err
	}
	args := append([]string{"create", "-n", "sys"}, base...)
	args = append(args, "-S", "/"+buildDir+"/"+names[2])
	for _, id := range ids {
		args = append(args, "--elide-identifier", id)
	}
	return run(ctx, tool, args...)
}

// StageLink validates the target kernel against the kit kernel and stages either the verified
// prelinked collections (under stageDir/System/Library/KernelCollections/) or the patched
// kmutil toolchain (under stageDir/tool/) without touching System or Preboot.
func StageLink(ctx context.Context, sys, h *os.Root, group, stageDir string) (*producer.KernelLinkPlan, error) {
	if group == "" || group == "." || group == ".." || path.Base(group) != group {
		return nil, errors.New("invalid preboot group")
	}
	want, err := digest(ctx, h, "inputs/darwin27_kernel")
	if err != nil {
		return nil, err
	}
	got, err := digest(ctx, sys, kernelPath)
	if err != nil {
		return nil, err
	}
	if want != got {
		return nil, errors.New("target kernel differs from kit kernel")
	}
	plan := &producer.KernelLinkPlan{
		Group:          group,
		KernelPath:     kernelPath,
		CollectionsDir: collections,
		BuildDir:       buildDir,
		Names:          slices.Clone(names),
		BootNames:      slices.Clone(names[:2]),
	}
	if _, err = h.Stat("prelinked/prelinked.json"); err == nil {
		if err = checkPrelinked(ctx, h, got); err != nil {
			return nil, err
		}
		stageRoot, err := os.OpenRoot(stageDir)
		if err != nil {
			return nil, err
		}
		defer stageRoot.Close()
		for _, name := range names {
			if err := install(h, path.Join("prelinked", name), stageRoot, path.Join(collections, name), 0644); err != nil {
				return nil, err
			}
		}
		plan.Prelinked = true
		return plan, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	toolDir := filepath.Join(stageDir, "tool")
	if err := os.MkdirAll(toolDir, 0o755); err != nil {
		return nil, err
	}
	w, err := os.OpenRoot(toolDir)
	if err != nil {
		return nil, err
	}
	defer w.Close()
	b, err := h.ReadFile("inputs/tahoe_kmutil")
	if err != nil {
		return nil, err
	}
	if needsTahoeBuilder(runtime.GOARCH, hostDarwinMajor()) {
		plan.NeedsTahoeBuilder = true
		b, err = intelTool(b)
		if err != nil {
			return nil, err
		}
		if err = install(h, "inputs/tahoe_kc_builder", w, "kcbuilder.dylib", 0644); err != nil {
			return nil, err
		}
	}
	if err = w.WriteFile("kmutil", b, 0755); err != nil {
		return nil, err
	}
	return plan, nil
}

// Link checks the kernel and installs verified prelinked or newly linked collections on both roots.
func Link(ctx context.Context, sys, pre, h *os.Root, group string, run Run) error {
	if group == "" || group == "." || group == ".." || path.Base(group) != group {
		return errors.New("invalid preboot group")
	}
	want, err := digest(ctx, h, "inputs/darwin27_kernel")
	if err != nil {
		return err
	}
	got, err := digest(ctx, sys, kernelPath)
	if err != nil {
		return err
	}
	if want != got {
		return errors.New("target kernel differs from kit kernel")
	}
	from, dir := h, "prelinked"
	if _, err = h.Stat("prelinked/prelinked.json"); err == nil {
		if err = checkPrelinked(ctx, h, got); err != nil {
			return err
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err = sys.RemoveAll(buildDir); err != nil {
			return err
		}
		if err = sys.Mkdir(buildDir, 0755); err != nil {
			return err
		}
		defer sys.RemoveAll(buildDir)
		if err = build(ctx, sys, h, run); err != nil {
			return err
		}
		from, dir = sys, buildDir
	} else {
		return err
	}
	for i, name := range names {
		src := path.Join(dir, name)
		if err = install(from, src, sys, path.Join(collections, name), 0644); err != nil {
			return err
		}
		if i < 2 {
			if err = install(from, src, pre, path.Join(group, "boot", collections, name), 0644); err != nil {
				return err
			}
		}
	}
	return nil
}
