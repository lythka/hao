// Package release implements Hao's per-row input manifests (release/inputs/<name>.json),
// the 4 coarse universal release bundles (hao, hao-runtime, hao-cryptex-tools, hao-payloads),
// and release.json (schema: 2) + SHA256SUMS verification.
package release

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// InputSchemaVersion is the schema integer for release/inputs/<name>.json.
const InputSchemaVersion = 1

// Content classes preserved from pipeline/release-classes.json.
const (
	ClassOurs         = "ours"
	ClassMadeOnMac    = "made-on-mac"
	ClassDownload     = "download"
	ClassHarvested    = "harvested"
	ClassInCheckout   = "in-checkout"
	ClassPending      = "pending"
	ClassPrivateInput = "private-input"
	ClassDevLocal     = "dev-local"
)

// AllClasses lists all 8 content classes.
var AllClasses = []string{
	ClassOurs,
	ClassMadeOnMac,
	ClassDownload,
	ClassHarvested,
	ClassInCheckout,
	ClassPending,
	ClassPrivateInput,
	ClassDevLocal,
}

// Coarse release bundle identifiers (HAO_REPO_ARCHITECTURE.md §6).
const (
	BundleCLI          = "hao"
	BundleRuntime      = "hao-runtime"
	BundleCryptexTools = "hao-cryptex-tools"
	BundlePayloads     = "hao-payloads"
)

// AllBundles lists the 4 universal coarse release bundles in canonical order.
var AllBundles = []string{
	BundleCLI,
	BundleRuntime,
	BundleCryptexTools,
	BundlePayloads,
}

var (
	reRowName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	reSHA256  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Pin captures one build-scoped or common artifact hash pin inside an InputRow.
type Pin struct {
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size,omitempty"`
	Path      string `json:"path,omitempty"`
	URL       string `json:"url,omitempty"`
	HashScope string `json:"hash_scope,omitempty"`
}

// InputRow is one self-contained release/inputs/<name>.json file.
type InputRow struct {
	Schema         int            `json:"schema"`
	Name           string         `json:"name"`
	Class          string         `json:"class"`
	Publish        string         `json:"publish,omitempty"` // "file" | "tar"
	Bundle         string         `json:"bundle,omitempty"`  // coarse bundle for class=="ours"
	Producer       string         `json:"producer,omitempty"`
	Check          string         `json:"check,omitempty"`
	Include        []string       `json:"include,omitempty"`
	Exclude        []string       `json:"exclude,omitempty"`
	Inputs         []string       `json:"inputs,omitempty"`
	MadeOnMacFiles []string       `json:"made_on_mac_files,omitempty"`
	Reason         string         `json:"reason"`
	Pins           map[string]Pin `json:"pins,omitempty"`
}

// ReadInputRow parses and validates one release/inputs/<name>.json payload.
func ReadInputRow(raw []byte) (*InputRow, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var row InputRow
	if err := dec.Decode(&row); err != nil {
		return nil, fmt.Errorf("parse input row: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("parse input row: trailing data")
	}
	if err := row.Validate(); err != nil {
		return nil, err
	}
	return &row, nil
}

// LoadInputRow reads and validates release/inputs/<name>.json from disk.
func LoadInputRow(path string) (*InputRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	row, err := ReadInputRow(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	wantName := strings.TrimSuffix(filepath.Base(path), ".json")
	if row.Name != wantName {
		return nil, fmt.Errorf("%s: row name %q does not match filename %q", path, row.Name, wantName)
	}
	return row, nil
}

// DiscoverInputs loads and validates every release/inputs/*.json file in sorted order.
func DiscoverInputs(dir string) ([]*InputRow, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []*InputRow
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		row, err := LoadInputRow(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Validate checks structural, class, bundle, and pin invariants.
func (r *InputRow) Validate() error {
	var bad []string
	add := func(format string, a ...any) { bad = append(bad, fmt.Sprintf(format, a...)) }

	if r.Schema != InputSchemaVersion {
		add("schema must be %d, got %d", InputSchemaVersion, r.Schema)
	}
	if !reRowName.MatchString(r.Name) {
		add("invalid row name %q", r.Name)
	}
	if !slices.Contains(AllClasses, r.Class) {
		add("class %q must be one of %s", r.Class, strings.Join(AllClasses, ", "))
	}
	if strings.TrimSpace(r.Reason) == "" {
		add("reason is required")
	}
	if r.Publish != "" && r.Publish != "file" && r.Publish != "tar" {
		add("publish %q must be file or tar", r.Publish)
	}
	if r.Bundle != "" && !slices.Contains(AllBundles, r.Bundle) {
		add("bundle %q must be one of %s", r.Bundle, strings.Join(AllBundles, ", "))
	}
	if r.Class == ClassOurs && r.Bundle == "" {
		add("class=ours must assign one of the 4 coarse bundles (%s)", strings.Join(AllBundles, ", "))
	}
	if (r.Class == ClassPrivateInput || r.Class == ClassDevLocal || r.Class == ClassPending || r.Class == ClassHarvested) && r.Bundle != "" {
		add("class=%s must never be assigned to a public release bundle", r.Class)
	}
	for build, pin := range r.Pins {
		if strings.TrimSpace(build) == "" {
			add("pins contains empty build key")
			continue
		}
		if pin.SHA256 != "" && pin.SHA256 != "-" && !reSHA256.MatchString(pin.SHA256) {
			add("pins[%s].sha256 %q must be 64 lowercase hex chars", build, pin.SHA256)
		}
		if pin.Size < 0 {
			add("pins[%s].size must be >= 0", build)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("invalid input row %q: %s", r.Name, strings.Join(bad, "; "))
	}
	return nil
}

// Digest returns the canonical SHA-256 of the InputRow JSON.
func (r *InputRow) Digest() (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// AssignCoarseBundle maps an "ours" row name + producer to its target coarse universal release bundle.
func AssignCoarseBundle(name, producer string) string {
	switch {
	case name == "hao_app" || name == "hao_cli" || strings.Contains(producer, "hao-app"):
		return BundleCLI
	case strings.HasPrefix(name, "hao_runtime") ||
		name == "codeid_carrier" ||
		strings.Contains(producer, "hao-runtime"):
		return BundleRuntime
	case name == "llvm_disasm" ||
		strings.HasPrefix(name, "shared_cache") ||
		strings.HasPrefix(name, "cache_rebuild") ||
		strings.HasPrefix(name, "dyld_toolchain") ||
		strings.HasPrefix(name, "swift_catalog") ||
		strings.Contains(producer, "cache-rebuild") ||
		strings.Contains(producer, "llvm-disasm"):
		return BundleCryptexTools
	default:
		return BundlePayloads
	}
}

type legacyReleaseClasses struct {
	Rows map[string]struct {
		Class          string          `json:"class"`
		Publish        string          `json:"publish"`
		Producer       string          `json:"producer"`
		Check          string          `json:"check"`
		Include        []string        `json:"include"`
		Exclude        []string        `json:"exclude"`
		Inputs         []string        `json:"inputs"`
		MadeOnMacFiles json.RawMessage `json:"made_on_mac_files"`
		Reason         string          `json:"reason"`
	} `json:"rows"`
}

// MigrateLegacyInputs consolidates pipeline/release-classes.json + pipeline/inputs/<build>/<row>
// + release/build/outputs.lock into validated per-row InputRow structs without altering any existing hash pin.
func MigrateLegacyInputs(repoRoot string) ([]*InputRow, error) {
	rcRaw, err := os.ReadFile(filepath.Join(repoRoot, "pipeline", "release-classes.json"))
	if err != nil {
		return nil, fmt.Errorf("read pipeline/release-classes.json: %w", err)
	}
	var rc legacyReleaseClasses
	if err := json.Unmarshal(rcRaw, &rc); err != nil {
		return nil, fmt.Errorf("parse pipeline/release-classes.json: %w", err)
	}

	lockSizes := parseOutputsLockSizes(filepath.Join(repoRoot, "release", "build", "outputs.lock"))
	pinsByRow, err := scanLegacyInputPins(filepath.Join(repoRoot, "pipeline", "inputs"), lockSizes)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(rc.Rows))
	for name := range rc.Rows {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]*InputRow, 0, len(names))
	for _, name := range names {
		meta := rc.Rows[name]
		var momFiles []string
		if len(bytes.TrimSpace(meta.MadeOnMacFiles)) > 0 {
			var asMap map[string]any
			var asList []string
			if json.Unmarshal(meta.MadeOnMacFiles, &asMap) == nil {
				for k := range asMap {
					momFiles = append(momFiles, k)
				}
				sort.Strings(momFiles)
			} else if json.Unmarshal(meta.MadeOnMacFiles, &asList) == nil {
				momFiles = asList
			}
		}

		bundle := ""
		if meta.Class == ClassOurs {
			bundle = AssignCoarseBundle(name, meta.Producer)
		}

		row := &InputRow{
			Schema:         InputSchemaVersion,
			Name:           name,
			Class:          meta.Class,
			Publish:        meta.Publish,
			Bundle:         bundle,
			Producer:       meta.Producer,
			Check:          meta.Check,
			Include:        meta.Include,
			Exclude:        meta.Exclude,
			Inputs:         meta.Inputs,
			MadeOnMacFiles: momFiles,
			Reason:         meta.Reason,
			Pins:           pinsByRow[name],
		}
		if err := row.Validate(); err != nil {
			return nil, fmt.Errorf("migrate %s: %w", name, err)
		}
		out = append(out, row)
	}
	return out, nil
}

func parseOutputsLockSizes(path string) map[string]int64 {
	sizes := map[string]int64{}
	f, err := os.Open(path)
	if err != nil {
		return sizes
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 && reSHA256.MatchString(fields[0]) {
			if sz, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				sizes[fields[0]] = sz
			}
		}
	}
	return sizes
}

func scanLegacyInputPins(inputsDir string, lockSizes map[string]int64) (map[string]map[string]Pin, error) {
	pins := map[string]map[string]Pin{}
	err := filepath.WalkDir(inputsDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(inputsDir, p)
		if err != nil {
			return err
		}
		buildKey := filepath.ToSlash(filepath.Dir(rel))
		rowName := d.Name()
		pin, ok := parseLegacyRowFile(p, lockSizes)
		if !ok {
			return nil
		}
		if pins[rowName] == nil {
			pins[rowName] = map[string]Pin{}
		}
		pins[rowName][buildKey] = pin
		return nil
	})
	return pins, err
}

func parseLegacyRowFile(path string, lockSizes map[string]int64) (Pin, bool) {
	f, err := os.Open(path)
	if err != nil {
		return Pin{}, false
	}
	defer f.Close()
	var pin Pin
	var found bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "# hash:") {
				rest := strings.TrimSpace(strings.TrimPrefix(line, "# hash:"))
				if flds := strings.Fields(rest); len(flds) > 0 {
					pin.HashScope = flds[0]
				}
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] == "url" && len(fields) >= 2 {
			pin.URL = fields[1]
			found = true
			continue
		}
		if fields[0] == "size" && len(fields) >= 2 {
			if sz, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				pin.Size = sz
			}
			continue
		}
		if fields[0] == "-" || reSHA256.MatchString(fields[0]) {
			if fields[0] != "-" {
				pin.SHA256 = fields[0]
				if pin.Size == 0 {
					if sz, ok := lockSizes[fields[0]]; ok {
						pin.Size = sz
					}
				}
			}
			pin.Path = strings.Join(fields[1:], " ")
			found = true
		}
	}
	return pin, found
}
