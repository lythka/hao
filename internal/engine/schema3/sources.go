package schema3

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/internal/engine/patch"
)

// KitSource resolves schema: 3 "from" URIs against staged kit directories,
// repository files, input artifact rows (including "archive.tar!member"),
// donors, generated outputs, and an optional verified patches.haop Pack.
type KitSource struct {
	// RepoRoot resolves "file:<rel>" references (confined via os.OpenRoot).
	RepoRoot string
	// Artifacts maps input row name (e.g. "hd4000_planes") to its local file or directory path.
	Artifacts map[string]string
	// Donors maps donor name (e.g. "tahoe", "kdk", "oclp") to its local root directory.
	Donors map[string]string
	// Generated maps generator/patch name to its local output directory.
	Generated map[string]string
	// Pack optionally provides pre-compiled file bytes from patches.haop.
	Pack *patch.Pack
	// Fallback is consulted if none of the structured roots match.
	Fallback SourceResolver
}

// Resolve fetches raw bytes for a schema: 3 "from" reference.
func (k *KitSource) Resolve(from string) ([]byte, error) {
	scheme, rest, ok := strings.Cut(from, ":")
	if !ok || rest == "" {
		return nil, fmt.Errorf("malformed source reference %q", from)
	}
	switch scheme {
	case "file":
		if k.RepoRoot == "" {
			break
		}
		return readConfined(k.RepoRoot, rest)
	case "artifact":
		row, sub, hasSub := strings.Cut(rest, "/")
		base, found := k.Artifacts[row]
		if !found {
			break
		}
		if !hasSub {
			return os.ReadFile(base)
		}
		if archRel, member, hasBang := strings.Cut(sub, "!"); hasBang {
			archBytes, err := readConfined(base, archRel)
			if err != nil {
				return nil, fmt.Errorf("artifact %s archive %s: %w", row, archRel, err)
			}
			return readTarMemberBytes(archBytes, member)
		}
		return readConfined(base, sub)
	case "donor", "tahoe", "oclp", "opencore", "apple":
		key, sub, hasSub := strings.Cut(rest, "/")
		if base, ok := k.Donors[key]; ok && hasSub {
			return readConfined(base, sub)
		}
		if base, ok := k.Donors[scheme]; ok {
			return readConfined(base, rest)
		}
	case "generated":
		key, sub, hasSub := strings.Cut(rest, "/")
		if base, ok := k.Generated[key]; ok && hasSub {
			return readConfined(base, sub)
		}
	}
	if k.Fallback != nil {
		return k.Fallback.Resolve(from)
	}
	return nil, fmt.Errorf("source %q could not be resolved", from)
}

func readConfined(rootDir, rel string) ([]byte, error) {
	clean := strings.TrimLeft(filepath.ToSlash(rel), "/")
	if err := CheckRelPath(clean); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.ReadFile(clean)
}

func readTarMemberBytes(tarData []byte, member string) ([]byte, error) {
	want := strings.TrimPrefix(path.Clean("/"+strings.TrimLeft(member, "/")), "/")
	tr := tar.NewReader(strings.NewReader(string(tarData)))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar member %q: %w", member, err)
		}
		got := strings.TrimPrefix(path.Clean("/"+strings.TrimLeft(hdr.Name, "./")), "/")
		if got == want {
			if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
				return nil, fmt.Errorf("tar member %q is not a regular file", member)
			}
			return io.ReadAll(tr)
		}
	}
	return nil, fmt.Errorf("tar member %q not found", member)
}
