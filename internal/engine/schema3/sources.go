package schema3

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/lythka/hao/internal/engine/patch"
)

// TargetSourceResolver optionally extends SourceResolver so directory-backed
// "artifact:<row>" references without an explicit subpath can resolve against
// the install target path (e.g. <base>/<to>, <base>/replace/<to>, <base>/<basename(to)>).
type TargetSourceResolver interface {
	ResolveFor(from, to string) ([]byte, error)
}

// ArchiveSourceResolver optionally resolves "artifact:<row>/<archive>!<member>"
// references to the local on-disk archive path and member path (for ditto/cpio unpacks).
type ArchiveSourceResolver interface {
	ArchivePath(from string) (archivePath, member string, ok bool)
}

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

	tarMu    sync.Mutex
	tarCache map[string]map[string][]byte
}

// Resolve fetches raw bytes for a schema: 3 "from" reference.
func (k *KitSource) Resolve(from string) ([]byte, error) {
	return k.ResolveFor(from, "")
}

// ArchivePath returns the local on-disk path and member path for "artifact:<row>/<arch>!<member>".
func (k *KitSource) ArchivePath(from string) (string, string, bool) {
	scheme, rest, ok := strings.Cut(from, ":")
	if !ok || scheme != "artifact" {
		return "", "", false
	}
	row, sub, hasSub := strings.Cut(rest, "/")
	if !hasSub {
		return "", "", false
	}
	archRel, member, hasBang := strings.Cut(sub, "!")
	if !hasBang {
		return "", "", false
	}
	base, found := k.Artifacts[row]
	if !found {
		return "", "", false
	}
	clean := strings.TrimLeft(filepath.ToSlash(archRel), "/")
	if err := CheckRelPath(clean); err != nil {
		return "", "", false
	}
	return filepath.Join(base, filepath.FromSlash(clean)), member, true
}

// ResolveFor fetches raw bytes for a schema: 3 "from" reference, using target path TO
// when a directory-backed artifact row has no explicit subpath.
func (k *KitSource) ResolveFor(from, to string) ([]byte, error) {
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
			st, err := os.Stat(base)
			if err != nil {
				return nil, err
			}
			if !st.IsDir() {
				return os.ReadFile(base)
			}
			if to != "" {
				cleanTo := strings.TrimLeft(filepath.ToSlash(to), "/")
				for _, cand := range []string{cleanTo, "replace/" + cleanTo, "payload/" + cleanTo, path.Base(cleanTo)} {
					if data, rerr := readConfined(base, cand); rerr == nil {
						return data, nil
					}
				}
			}
			return nil, fmt.Errorf("artifact %s (%s) is a directory and has no entry for %q", row, base, to)
		}
		if archRel, member, hasBang := strings.Cut(sub, "!"); hasBang {
			return k.readTarMemberCached(base, row, archRel, member)
		}
		return readConfined(base, sub)
	case "donor", "tahoe", "oclp", "opencore", "apple":
		key, sub, hasSub := strings.Cut(rest, "/")
		if base, ok := k.Donors[key]; ok && hasSub {
			if data, err := readConfined(base, sub); err == nil {
				return data, nil
			}
		}
		if base, ok := k.Donors[scheme]; ok {
			if data, err := readConfined(base, rest); err == nil {
				return data, nil
			}
			// OCLP hardware artifacts place files under payload/<release>/<rel>.
			if scheme == "oclp" {
				if entries, err := os.ReadDir(filepath.Join(base, "payload")); err == nil {
					for _, e := range entries {
						if !e.IsDir() {
							continue
						}
						if data, rerr := readConfined(filepath.Join(base, "payload", e.Name()), rest); rerr == nil {
							return data, nil
						}
					}
				}
			}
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

func (k *KitSource) readTarMemberCached(base, row, archRel, member string) ([]byte, error) {
	cacheKey := base + "\x00" + archRel
	k.tarMu.Lock()
	if k.tarCache == nil {
		k.tarCache = map[string]map[string][]byte{}
	}
	members, ok := k.tarCache[cacheKey]
	k.tarMu.Unlock()
	if !ok {
		archBytes, err := readConfined(base, archRel)
		if err != nil {
			return nil, fmt.Errorf("artifact %s archive %s: %w", row, archRel, err)
		}
		parsed, err := indexTarBytes(archBytes)
		if err != nil {
			return nil, fmt.Errorf("artifact %s archive %s: %w", row, archRel, err)
		}
		k.tarMu.Lock()
		k.tarCache[cacheKey] = parsed
		members = parsed
		k.tarMu.Unlock()
	}
	want := strings.TrimPrefix(path.Clean("/"+strings.TrimLeft(member, "/")), "/")
	data, found := members[want]
	if !found {
		return nil, fmt.Errorf("tar member %q not found", member)
	}
	return data, nil
}

func indexTarBytes(tarData []byte) (map[string][]byte, error) {
	out := map[string][]byte{}
	tr := tar.NewReader(strings.NewReader(string(tarData)))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			continue
		}
		name := strings.TrimPrefix(path.Clean("/"+strings.TrimLeft(hdr.Name, "./")), "/")
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		out[name] = b
	}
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
