package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// CutOptions configures Cut, the Go release cutter that validates required row closure,
// emits release.json (schema 2), packs deterministic bundles when artifacts exist in Top/store,
// writes and verifies SHA256SUMS, and optionally signs with ssh-keygen (-n hao-release).
type CutOptions struct {
	Top          string            // repository root containing release/inputs/*.json and store/
	Tag          string            // release version tag (e.g. v0.1.0-beta.1)
	Commit       string            // git commit SHA
	Assembly     string            // assembly name (for provenance in CutResult)
	RequiredRows []string          // canonical required rows (from kit.RequiredRows)
	CacheReqs    []CacheRequestRef // declarative local cache request manifests
	StageDir     string            // optional output directory to write release.json, bundles, and SHA256SUMS
	SignKey      string            // optional OpenSSH Ed25519 private key path for ssh-keygen -Y sign
	AllowMissing bool              // allow staging even when store/ lacks some class=="ours" payload files
}

// CutResult summarizes a completed Go release cut.
type CutResult struct {
	Manifest     *ReleaseManifestV2 `json:"manifest"`
	RequiredRows int                `json:"required_rows"`
	StagedFiles  []string           `json:"staged_files,omitempty"`
	MissingFiles []string           `json:"missing_files,omitempty"`
	Signed       bool               `json:"signed"`
}

// ValidateClosure verifies that every row in requiredRows is declared in rows and has a valid
// delivery class (ours, made-on-mac, download, or in-checkout). Returns the full sorted list
// of missing or non-deliverable rows at once so callers never discover omissions one-by-one.
func ValidateClosure(requiredRows []string, rows []*InputRow) []string {
	byName := make(map[string]*InputRow, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}
	var problems []string
	for _, name := range requiredRows {
		r, ok := byName[name]
		if !ok {
			problems = append(problems, name+" (no release/inputs/"+name+".json manifest)")
			continue
		}
		switch r.Class {
		case ClassOurs, ClassMadeOnMac, ClassDownload, ClassInCheckout:
			// deliverable
		default:
			problems = append(problems, fmt.Sprintf("%s (class=%s is not deliverable in a release)", name, r.Class))
		}
	}
	slices.Sort(problems)
	return problems
}

// Cut validates required row closure against release/inputs/*.json, builds the schema-2
// release manifest, and (when StageDir is set) writes bundles, release.json, SHA256SUMS,
// verifies SHA256SUMS, and optionally signs release.json + SHA256SUMS.
func Cut(ctx context.Context, opts CutOptions) (*CutResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Top) == "" {
		return nil, errors.New("top repository path is required")
	}
	if strings.TrimSpace(opts.Tag) == "" {
		return nil, errors.New("release tag is required")
	}
	rows, err := DiscoverInputs(filepath.Join(opts.Top, "release", "inputs"))
	if err != nil {
		return nil, err
	}
	if bad := ValidateClosure(opts.RequiredRows, rows); len(bad) > 0 {
		return nil, fmt.Errorf("release closure incomplete (%d problem(s)): %s", len(bad), strings.Join(bad, "; "))
	}

	// Restrict to the closure + transitive made-on-mac inputs when RequiredRows is provided;
	// otherwise include all discovered inputs.
	selected := rows
	if len(opts.RequiredRows) > 0 {
		selected = selectClosureRows(opts.RequiredRows, rows)
	}
	manifest, err := PlanRelease(opts.Tag, opts.Commit, selected, opts.CacheReqs)
	if err != nil {
		return nil, err
	}
	res := &CutResult{
		Manifest:     manifest,
		RequiredRows: len(opts.RequiredRows),
	}
	if opts.StageDir == "" {
		return res, nil
	}

	if err := os.MkdirAll(opts.StageDir, 0o755); err != nil {
		return nil, fmt.Errorf("create stage dir: %w", err)
	}
	byName := make(map[string]*InputRow, len(rows))
	for _, r := range rows {
		byName[r.Name] = r
	}

	sums := map[string]string{}
	for i := range manifest.Bundles {
		b := &manifest.Bundles[i]
		if len(b.Rows) == 0 {
			continue
		}
		var members []ArchiveFile
		for _, rowName := range b.Rows {
			r := byName[rowName]
			foundPath := resolveStorePath(opts.Top, r)
			if foundPath == "" {
				res.MissingFiles = append(res.MissingFiles, rowName)
				continue
			}
			collected, err := collectRowFiles(rowName, foundPath)
			if err != nil {
				return nil, fmt.Errorf("collect %s: %w", rowName, err)
			}
			members = append(members, collected...)
		}
		if len(members) == 0 {
			continue
		}
		outPath := filepath.Join(opts.StageDir, b.Filename)
		sum, size, err := WriteDeterministicTarZst(outPath, members)
		if err != nil {
			return nil, fmt.Errorf("pack bundle %s: %w", b.Name, err)
		}
		b.SHA256 = sum
		b.Size = size
		sums[b.Filename] = sum
		res.StagedFiles = append(res.StagedFiles, b.Filename)
	}
	slices.Sort(res.MissingFiles)
	if len(res.MissingFiles) > 0 && !opts.AllowMissing {
		return nil, fmt.Errorf("missing %d ours payload(s) in store (pass --allow-missing for partial dev cut): %s",
			len(res.MissingFiles), strings.Join(res.MissingFiles, ", "))
	}

	relBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	relBytes = append(relBytes, '\n')
	relPath := filepath.Join(opts.StageDir, "release.json")
	if err := os.WriteFile(relPath, relBytes, 0o644); err != nil {
		return nil, err
	}
	relSum := sha256.Sum256(relBytes)
	sums["release.json"] = hex.EncodeToString(relSum[:])
	res.StagedFiles = append(res.StagedFiles, "release.json")

	sumsBytes := []byte(FormatSHA256SUMS(sums))
	sumsPath := filepath.Join(opts.StageDir, "SHA256SUMS")
	if err := os.WriteFile(sumsPath, sumsBytes, 0o644); err != nil {
		return nil, err
	}
	if err := VerifySHA256SUMS(opts.StageDir, sumsBytes); err != nil {
		return nil, fmt.Errorf("verify staged SHA256SUMS: %w", err)
	}
	res.StagedFiles = append(res.StagedFiles, "SHA256SUMS")
	slices.Sort(res.StagedFiles)

	if opts.SignKey != "" {
		for _, target := range []string{relPath, sumsPath} {
			cmd := exec.CommandContext(ctx, "ssh-keygen", "-Y", "sign", "-f", opts.SignKey, "-n", "hao-release", target)
			if out, err := cmd.CombinedOutput(); err != nil {
				return nil, fmt.Errorf("sign %s: %w\n%s", filepath.Base(target), err, strings.TrimSpace(string(out)))
			}
			res.StagedFiles = append(res.StagedFiles, filepath.Base(target)+".sig")
		}
		slices.Sort(res.StagedFiles)
		res.Signed = true
	}
	return res, nil
}

func selectClosureRows(required []string, all []*InputRow) []*InputRow {
	byName := make(map[string]*InputRow, len(all))
	for _, r := range all {
		byName[r.Name] = r
	}
	seen := map[string]bool{}
	queue := append([]string(nil), required...)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		r, ok := byName[cur]
		if !ok {
			continue
		}
		seen[cur] = true
		for _, dep := range r.Inputs {
			if !seen[dep] {
				queue = append(queue, dep)
			}
		}
	}
	var out []*InputRow
	for _, r := range all {
		if seen[r.Name] {
			out = append(out, r)
		}
	}
	return out
}

func resolveStorePath(top string, r *InputRow) string {
	if r == nil {
		return ""
	}
	// Prefer golden/* pins, then common, then any other pin key in sorted order.
	keys := make([]string, 0, len(r.Pins))
	for k := range r.Pins {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	ordered := make([]string, 0, len(keys))
	for _, k := range keys {
		if strings.HasPrefix(k, "golden/") {
			ordered = append(ordered, k)
		}
	}
	if slices.Contains(keys, "common") {
		ordered = append(ordered, "common")
	}
	for _, k := range keys {
		if !slices.Contains(ordered, k) {
			ordered = append(ordered, k)
		}
	}
	for _, k := range ordered {
		p := r.Pins[k].Path
		if p == "" {
			continue
		}
		full := p
		if !filepath.IsAbs(full) {
			full = filepath.Join(top, p)
		}
		if _, err := os.Stat(full); err == nil {
			return full
		}
	}
	return ""
}

func collectRowFiles(rowName, path string) ([]ArchiveFile, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return []ArchiveFile{{
			Path:       filepath.ToSlash(filepath.Join(rowName, filepath.Base(path))),
			Data:       data,
			Executable: info.Mode().Perm()&0o111 != 0,
		}}, nil
	}
	var out []ArchiveFile
	err = filepath.Walk(path, func(p string, fi os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if fi.IsDir() || !fi.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		// Never pack volatile build.json metadata into release bundles.
		if rel == "build.json" {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			return err
		}
		out = append(out, ArchiveFile{
			Path:       filepath.ToSlash(filepath.Join(rowName, rel)),
			Data:       data,
			Executable: fi.Mode().Perm()&0o111 != 0,
		})
		return nil
	})
	return out, err
}
