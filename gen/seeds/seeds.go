// Package seeds implements offline font registry catalog and User Template container stub
// generation (LSDataContainerPersonalityInfo) directly from an assembled System volume using
// a declarative request list (release/cache-requests/seeds.json).
//
// Replaces harvested font_registry_golden_gate and user_template_golden_gate blobs across
// any (os, donor, target) combination.
package seeds

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"howett.net/plist"
)

// SchemaVersion is the schema integer for release/cache-requests/seeds.json.
const SchemaVersion = 1

// RequestList is one declarative font & user-template seed request list.
type RequestList struct {
	Schema             int             `json:"schema"`
	Kind               string          `json:"kind"`
	Summary            string          `json:"summary"`
	FontDirs           []string        `json:"font_dirs"`
	UserTemplateRoot   string          `json:"user_template_root"`
	ExcludedContainers []string        `json:"excluded_containers,omitempty"`
	Containers         []ContainerSpec `json:"containers"`
}

// ContainerSpec declares one User Template container stub to synthesize locally.
type ContainerSpec struct {
	Identifier  string `json:"identifier"`
	Group       bool   `json:"group,omitempty"`
	Personality string `json:"personality"`
	Reason      string `json:"reason"`
}

// GeneratedFile describes one output file written into the target Data volume.
type GeneratedFile struct {
	RelPath string
	SHA256  string
	Size    int64
	Reason  string
}

// FontRecord captures one font file discovered in System/Library/Fonts.
type FontRecord struct {
	SystemPath string `json:"system_path"`
	Size       int64  `json:"size"`
	MtimeUnix  int64  `json:"mtime_unix"`
	SHA256     string `json:"sha256"`
}

// FontRegistrySeed is the deterministic local font registry seed derived from systemRoot.
type FontRegistrySeed struct {
	Schema int          `json:"schema"`
	Fonts  []FontRecord `json:"fonts"`
	Digest string       `json:"digest"`
}

// LoadRequestList reads and validates release/cache-requests/seeds.json.
func LoadRequestList(path string) (*RequestList, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var req RequestList
	if err := dec.Decode(&req); err != nil {
		return nil, fmt.Errorf("parse seeds request list %s: %w", path, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("parse seeds request list %s: trailing data", path)
	}
	if err := req.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &req, nil
}

// Validate enforces schema, kind, font dirs, and ensures no excluded container is requested.
func (r *RequestList) Validate() error {
	if r.Schema != SchemaVersion {
		return fmt.Errorf("schema must be %d, got %d", SchemaVersion, r.Schema)
	}
	if r.Kind != "seeds" {
		return fmt.Errorf("kind must be \"seeds\", got %q", r.Kind)
	}
	if len(r.FontDirs) == 0 {
		return errors.New("font_dirs must be non-empty")
	}
	for _, fd := range r.FontDirs {
		if strings.TrimSpace(fd) == "" || strings.HasPrefix(fd, "/") || strings.Contains(fd, "..") {
			return fmt.Errorf("invalid font_dir %q", fd)
		}
	}
	if strings.TrimSpace(r.UserTemplateRoot) == "" || strings.HasPrefix(r.UserTemplateRoot, "/") || strings.Contains(r.UserTemplateRoot, "..") {
		return fmt.Errorf("invalid user_template_root %q", r.UserTemplateRoot)
	}
	seen := map[string]bool{}
	for i, c := range r.Containers {
		if strings.TrimSpace(c.Identifier) == "" || strings.Contains(c.Identifier, "/") || strings.Contains(c.Identifier, "..") {
			return fmt.Errorf("containers[%d]: invalid identifier %q", i, c.Identifier)
		}
		if seen[c.Identifier] {
			return fmt.Errorf("containers[%d]: duplicate identifier %q", i, c.Identifier)
		}
		seen[c.Identifier] = true
		if slices.Contains(r.ExcludedContainers, c.Identifier) {
			return fmt.Errorf("containers[%d]: %q is in excluded_containers", i, c.Identifier)
		}
		if strings.TrimSpace(c.Personality) == "" {
			return fmt.Errorf("containers[%d] (%s): personality is required", i, c.Identifier)
		}
	}
	return nil
}

// Generate scans systemRoot's font directories and synthesizes:
//  1. A deterministic font registry seed at Library/Application Support/PerUserSeed/fonts/fontregistry.seed.json
//  2. Deterministic User Template container metadata plists (with LSDataContainerPersonalityInfo)
//     under dataRoot/<UserTemplateRoot>/{Containers,Group Containers}/<identifier>/
func Generate(ctx context.Context, req *RequestList, systemRoot, dataRoot string) ([]GeneratedFile, *FontRegistrySeed, error) {
	if err := req.Validate(); err != nil {
		return nil, nil, err
	}

	var generated []GeneratedFile

	// 1. Scan System fonts deterministically (deduplicated when FontDirs nest, e.g. Fonts + Fonts/Supplemental).
	var fonts []FontRecord
	seenFont := map[string]bool{}
	for _, fd := range req.FontDirs {
		absDir := filepath.Join(systemRoot, filepath.FromSlash(fd))
		if _, err := os.Stat(absDir); os.IsNotExist(err) {
			continue
		}
		err := filepath.WalkDir(absDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(d.Name()))
			switch ext {
			case ".ttf", ".ttc", ".otf", ".otc", ".dfont":
			default:
				return nil
			}
			rel, err := filepath.Rel(systemRoot, p)
			if err != nil {
				return err
			}
			relSlash := filepath.ToSlash(rel)
			if seenFont[relSlash] {
				return nil
			}
			seenFont[relSlash] = true
			info, err := d.Info()
			if err != nil {
				return err
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			fonts = append(fonts, FontRecord{
				SystemPath: relSlash,
				Size:       int64(len(raw)),
				MtimeUnix:  info.ModTime().UTC().Unix(),
				SHA256:     hex.EncodeToString(sum[:]),
			})
			return nil
		})
		if err != nil {
			return nil, nil, fmt.Errorf("walk font dir %s: %w", fd, err)
		}
	}
	sort.Slice(fonts, func(i, j int) bool { return fonts[i].SystemPath < fonts[j].SystemPath })

	fontSeed := &FontRegistrySeed{
		Schema: SchemaVersion,
		Fonts:  fonts,
	}
	noDig, err := json.Marshal(fontSeed)
	if err != nil {
		return nil, nil, err
	}
	fsSum := sha256.Sum256(noDig)
	fontSeed.Digest = hex.EncodeToString(fsSum[:])

	fontRaw, err := json.MarshalIndent(fontSeed, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	fontRaw = append(fontRaw, '\n')
	fontRel := "Library/Application Support/PerUserSeed/fonts/fontregistry.seed.json"
	fontAbs := filepath.Join(dataRoot, filepath.FromSlash(fontRel))
	if err := os.MkdirAll(filepath.Dir(fontAbs), 0o755); err != nil {
		return nil, nil, err
	}
	if err := os.WriteFile(fontAbs, fontRaw, 0o644); err != nil {
		return nil, nil, err
	}
	fontFileSum := sha256.Sum256(fontRaw)
	generated = append(generated, GeneratedFile{
		RelPath: fontRel,
		SHA256:  hex.EncodeToString(fontFileSum[:]),
		Size:    int64(len(fontRaw)),
		Reason:  "locally generated font registry seed from assembled System/Library/Fonts",
	})

	// 2. Synthesize declarative User Template container stubs with LSDataContainerPersonalityInfo.
	containers := append([]ContainerSpec(nil), req.Containers...)
	sort.Slice(containers, func(i, j int) bool { return containers[i].Identifier < containers[j].Identifier })

	for _, c := range containers {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		bucket := "Containers"
		if c.Group {
			bucket = "Group Containers"
		}
		metaRel := filepath.ToSlash(filepath.Join(req.UserTemplateRoot, bucket, c.Identifier, ".com.apple.containermanagerd.metadata.plist"))
		metaAbs := filepath.Join(dataRoot, filepath.FromSlash(metaRel))
		if err := os.MkdirAll(filepath.Dir(metaAbs), 0o755); err != nil {
			return nil, nil, err
		}
		// Ensure Data/ subdirectory exists for container stub layout.
		if err := os.MkdirAll(filepath.Join(filepath.Dir(metaAbs), "Data"), 0o755); err != nil {
			return nil, nil, err
		}
		metaDoc := map[string]any{
			"MCMMetadataIdentifier":    c.Identifier,
			"MCMMetadataSchemaVersion": int64(2),
			"MCMMetadataInfo": map[string]any{
				"LSDataContainerPersonalityInfo": map[string]any{
					"Personality": c.Personality,
					"GeneratedBy": "hao/gen/seeds",
				},
			},
		}
		plistBytes, err := plist.MarshalIndent(metaDoc, plist.XMLFormat, "\t")
		if err != nil {
			return nil, nil, fmt.Errorf("marshal container metadata for %s: %w", c.Identifier, err)
		}
		if err := os.WriteFile(metaAbs, plistBytes, 0o644); err != nil {
			return nil, nil, err
		}
		sum := sha256.Sum256(plistBytes)
		generated = append(generated, GeneratedFile{
			RelPath: metaRel,
			SHA256:  hex.EncodeToString(sum[:]),
			Size:    int64(len(plistBytes)),
			Reason:  c.Reason,
		})
	}

	sort.Slice(generated, func(i, j int) bool { return generated[i].RelPath < generated[j].RelPath })
	return generated, fontSeed, nil
}
