package release

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// ReleaseSchemaVersion is the schema version for the 4-bundle release.json format.
const ReleaseSchemaVersion = 2

// BundleEntry describes one of the 4 coarse universal release deliverables.
type BundleEntry struct {
	Name     string   `json:"name"`               // hao | hao-runtime | hao-cryptex-tools | hao-payloads
	Filename string   `json:"filename"`           // e.g. hao-runtime-v1.0.0.tar.zst
	SHA256   string   `json:"sha256,omitempty"`   // populated when cut/packed
	Size     int64    `json:"size,omitempty"`     // populated when cut/packed
	Rows     []string `json:"rows"`               // sorted class=="ours" row names included in this bundle
}

// MadeOnMacEntry declares an artifact synthesized locally on the user's Mac (never published).
type MadeOnMacEntry struct {
	Name     string   `json:"name"`
	Producer string   `json:"producer"`
	Inputs   []string `json:"inputs,omitempty"`
	Reason   string   `json:"reason"`
}

// DownloadEntry declares a direct upstream Apple or third-party download pinned by SHA-256.
type DownloadEntry struct {
	Name   string         `json:"name"`
	Reason string         `json:"reason"`
	Pins   map[string]Pin `json:"pins"`
}

// CacheRequestRef pins one declarative local cache request list shipped inside hao-payloads.
type CacheRequestRef struct {
	Kind   string `json:"kind"` // shaders | icons | seeds
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ReleaseManifestV2 is the unified 4-bundle release.json (schema: 2).
// Harvested laptop cache blobs are completely retired in favor of CacheRequests executed locally
// by gen/{shaders,icons,seeds} against the assembled System volume.
type ReleaseManifestV2 struct {
	Schema        int               `json:"schema"`
	Tag           string            `json:"tag"`
	Commit        string            `json:"commit,omitempty"`
	Bundles       []BundleEntry     `json:"bundles"`
	MadeOnMac     []MadeOnMacEntry  `json:"made_on_mac"`
	Downloads     []DownloadEntry   `json:"downloads"`
	CacheRequests []CacheRequestRef `json:"cache_requests"`
}

// PlanRelease groups per-row InputRow manifests into the 4 coarse universal release bundles,
// separating made-on-mac producers and direct upstream downloads, and strictly excluding
// harvested, private-input, dev-local, and pending rows from all public release bundles.
func PlanRelease(tag, commit string, rows []*InputRow, cacheReqs []CacheRequestRef) (*ReleaseManifestV2, error) {
	if strings.TrimSpace(tag) == "" {
		return nil, errors.New("release tag is required")
	}

	bundleRows := map[string][]string{
		BundleCLI:          {},
		BundleRuntime:      {},
		BundleCryptexTools: {},
		BundlePayloads:     {},
	}
	var madeOnMac []MadeOnMacEntry
	var downloads []DownloadEntry

	for _, row := range rows {
		if err := row.Validate(); err != nil {
			return nil, err
		}
		switch row.Class {
		case ClassOurs:
			bundleRows[row.Bundle] = append(bundleRows[row.Bundle], row.Name)
		case ClassMadeOnMac:
			madeOnMac = append(madeOnMac, MadeOnMacEntry{
				Name:     row.Name,
				Producer: row.Producer,
				Inputs:   slices.Clone(row.Inputs),
				Reason:   row.Reason,
			})
		case ClassDownload:
			downloads = append(downloads, DownloadEntry{
				Name:   row.Name,
				Reason: row.Reason,
				Pins:   row.Pins,
			})
		case ClassHarvested, ClassPrivateInput, ClassDevLocal, ClassPending, ClassInCheckout:
			// Never shipped in the 4 universal release bundles:
			// - harvested caches are replaced by local gen/{shaders,icons,seeds} + CacheRequests
			// - private-input / dev-local / pending are never public
			// - in-checkout lives in git source
		}
	}

	for _, b := range AllBundles {
		sort.Strings(bundleRows[b])
	}
	sort.Slice(madeOnMac, func(i, j int) bool { return madeOnMac[i].Name < madeOnMac[j].Name })
	sort.Slice(downloads, func(i, j int) bool { return downloads[i].Name < downloads[j].Name })
	sortedReqs := slices.Clone(cacheReqs)
	sort.Slice(sortedReqs, func(i, j int) bool { return sortedReqs[i].Kind < sortedReqs[j].Kind })

	manifest := &ReleaseManifestV2{
		Schema: ReleaseSchemaVersion,
		Tag:    tag,
		Commit: commit,
		Bundles: []BundleEntry{
			{Name: BundleCLI, Filename: "hao", Rows: bundleRows[BundleCLI]},
			{Name: BundleRuntime, Filename: fmt.Sprintf("hao-runtime-%s.tar.zst", tag), Rows: bundleRows[BundleRuntime]},
			{Name: BundleCryptexTools, Filename: fmt.Sprintf("hao-cryptex-tools-%s.tar.zst", tag), Rows: bundleRows[BundleCryptexTools]},
			{Name: BundlePayloads, Filename: fmt.Sprintf("hao-payloads-%s.tar.zst", tag), Rows: bundleRows[BundlePayloads]},
		},
		MadeOnMac:     madeOnMac,
		Downloads:     downloads,
		CacheRequests: sortedReqs,
	}
	if err := manifest.Validate(); err != nil {
		return nil, err
	}
	return manifest, nil
}

// Validate enforces the 4-bundle release structure and checks that no duplicate or unknown bundles exist.
func (m *ReleaseManifestV2) Validate() error {
	if m.Schema != ReleaseSchemaVersion {
		return fmt.Errorf("release manifest schema must be %d, got %d", ReleaseSchemaVersion, m.Schema)
	}
	if strings.TrimSpace(m.Tag) == "" {
		return errors.New("release manifest tag is required")
	}
	if len(m.Bundles) != len(AllBundles) {
		return fmt.Errorf("release manifest must declare exactly %d universal bundles, got %d", len(AllBundles), len(m.Bundles))
	}
	for i, want := range AllBundles {
		b := m.Bundles[i]
		if b.Name != want {
			return fmt.Errorf("bundle[%d] must be %q, got %q", i, want, b.Name)
		}
		if strings.TrimSpace(b.Filename) == "" {
			return fmt.Errorf("bundle %q missing filename", b.Name)
		}
		if b.SHA256 != "" && !reSHA256.MatchString(b.SHA256) {
			return fmt.Errorf("bundle %q invalid sha256 %q", b.Name, b.SHA256)
		}
	}
	for _, cr := range m.CacheRequests {
		if !slices.Contains([]string{"shaders", "icons", "seeds"}, cr.Kind) {
			return fmt.Errorf("invalid cache_request kind %q", cr.Kind)
		}
		if !reSHA256.MatchString(cr.SHA256) {
			return fmt.Errorf("cache_request %q invalid sha256 %q", cr.Kind, cr.SHA256)
		}
	}
	return nil
}

// ArchiveFile is one file entry written into a deterministic tar.zst release bundle.
type ArchiveFile struct {
	Path       string
	Data       []byte
	Executable bool
}

// WriteDeterministicTarZst writes files into a reproducible, sorted, zero-mtime PAX tar.zst archive
// at outPath and returns its SHA-256 hex digest and byte size.
func WriteDeterministicTarZst(outPath string, files []ArchiveFile) (shaHex string, size int64, err error) {
	sorted := slices.Clone(files)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return "", 0, err
	}
	tw := tar.NewWriter(zw)

	dirsSeen := map[string]bool{}
	writeDirs := func(p string) error {
		dir := filepath.ToSlash(filepath.Dir(p))
		if dir == "." || dir == "" {
			return nil
		}
		parts := strings.Split(dir, "/")
		cur := ""
		for _, part := range parts {
			if cur == "" {
				cur = part
			} else {
				cur += "/" + part
			}
			if dirsSeen[cur] {
				continue
			}
			dirsSeen[cur] = true
			if err := tw.WriteHeader(&tar.Header{
				Typeflag: tar.TypeDir,
				Name:     cur + "/",
				Mode:     0o755,
				Uid:      0,
				Gid:      0,
				ModTime:  time.Unix(0, 0).UTC(),
				Format:   tar.FormatPAX,
			}); err != nil {
				return err
			}
		}
		return nil
	}

	for _, f := range sorted {
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(f.Path)), "/")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "../") {
			return "", 0, fmt.Errorf("invalid archive entry path %q", f.Path)
		}
		if err := writeDirs(clean); err != nil {
			return "", 0, err
		}
		mode := int64(0o644)
		if f.Executable {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     clean,
			Size:     int64(len(f.Data)),
			Mode:     mode,
			Uid:      0,
			Gid:      0,
			ModTime:  time.Unix(0, 0).UTC(),
			Format:   tar.FormatPAX,
		}); err != nil {
			return "", 0, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return "", 0, err
		}
	}
	if err := tw.Close(); err != nil {
		return "", 0, err
	}
	if err := zw.Close(); err != nil {
		return "", 0, err
	}

	data := buf.Bytes()
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", 0, err
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return "", 0, err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), int64(len(data)), nil
}

// FormatSHA256SUMS renders a sorted GNU/shasum-compatible SHA256SUMS file for the given files.
func FormatSHA256SUMS(entries map[string]string) string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		fmt.Fprintf(&b, "%s  %s\n", entries[name], name)
	}
	return b.String()
}

// VerifySHA256SUMS verifies every file listed in sumsContent inside dir.
func VerifySHA256SUMS(dir string, sumsContent []byte) error {
	lines := strings.Split(strings.TrimSpace(string(sumsContent)), "\n")
	if len(lines) == 0 || (len(lines) == 1 && lines[0] == "") {
		return errors.New("SHA256SUMS is empty")
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, "  ", 2)
		if len(fields) != 2 || !reSHA256.MatchString(fields[0]) {
			return fmt.Errorf("malformed SHA256SUMS line: %q", line)
		}
		wantSHA, name := fields[0], fields[1]
		if strings.Contains(name, "/") || strings.Contains(name, "..") {
			return fmt.Errorf("unsafe filename in SHA256SUMS: %q", name)
		}
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("open %s: %w", name, err)
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return fmt.Errorf("hash %s: %w", name, err)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if got != wantSHA {
			return fmt.Errorf("%s: sha256 mismatch: got %s want %s", name, got, wantSHA)
		}
	}
	return nil
}
