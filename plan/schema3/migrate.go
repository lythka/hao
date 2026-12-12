package schema3

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/lythka/hao/core/delta"
	mk "github.com/lythka/hao/plan/make"
	"github.com/lythka/hao/plan/patch"
)

// CategoryForRecipe returns the target monorepo patches/<category>/ directory for a legacy recipe.
func CategoryForRecipe(name, stage, pack string) string {
	if stage == StageRecovery {
		return "recovery"
	}
	switch name {
	case "hao-opencore", "opencore-mbp92", "opencore-generic", "opencore-user", "opencore-base":
		return "efi"
	case "darwin27-kernel", "golden-gate-fat-kext-mount":
		return "kernel"
	}
	switch {
	case strings.Contains(name, "shared-cache"),
		strings.Contains(name, "cryptex"),
		strings.Contains(name, "rosetta"),
		strings.Contains(name, "dyld"),
		strings.Contains(name, "live-text"):
		return "cryptex"
	case strings.Contains(name, "metal"),
		strings.Contains(name, "hd4000"),
		strings.Contains(name, "shader"),
		strings.Contains(name, "hello"),
		strings.Contains(name, "av1"):
		return "metal"
	case strings.Contains(name, "wifi"),
		strings.Contains(name, "corespotlight"),
		strings.Contains(name, "windowserver"),
		strings.Contains(name, "display"),
		strings.Contains(name, "model-gates"),
		strings.Contains(name, "trackpad"):
		return "intel"
	default:
		return "system"
	}
}

type legacyPatchJSON struct {
	Stage      string            `json:"stage"`
	Status     string            `json:"status"`
	Pack       string            `json:"pack"`
	Variant    string            `json:"variant"`
	Replaces   string            `json:"replaces"`
	Optional   string            `json:"optional"`
	NeedsAny   string            `json:"needs_any"`
	Inputs     []string          `json:"inputs"`
	Applies    json.RawMessage   `json:"applies"`
	Requires   *legacyRequires   `json:"requires"`
	Files      []legacyFileEntry `json:"files"`
	TargetStep *legacyTargetStep `json:"target_step"`
	ProvenOn   []ProofRecord     `json:"proven_on"`
}

type legacyRequires struct {
	OS       json.RawMessage `json:"os"`
	Donor    json.RawMessage `json:"donor"`
	CPU      json.RawMessage `json:"cpu"`
	GPU      json.RawMessage `json:"gpu"`
	Firmware json.RawMessage `json:"firmware"`
}

type legacyFileEntry struct {
	Path    string          `json:"path"`
	Changes json.RawMessage `json:"changes"`
	Edits   json.RawMessage `json:"edits"`
	Tree    bool            `json:"tree"`
	Unpack  bool            `json:"unpack"`
	Exclude []string        `json:"exclude"`
	Content string          `json:"content"`
	Reason  string          `json:"reason"`
	Source  string          `json:"source"`
	Layer   string          `json:"layer"`
	After   []string        `json:"after"`
	Origin  *struct {
		Kind   string `json:"kind"`
		Name   string `json:"name"`
		Row    string `json:"row"`
		File   string `json:"file"`
		Source string `json:"source"`
		Note   string `json:"note"`
	} `json:"origin"`
	Input *struct {
		Kind string `json:"kind"`
		Path string `json:"path"`
	} `json:"input"`
	Install *struct {
		Mode       string   `json:"mode"`
		Owner      string   `json:"owner"`
		Flags      []string `json:"flags"`
		DropXattrs []string `json:"drop_xattrs"`
	} `json:"install"`
}

type legacyTargetStep struct {
	Script string   `json:"script"`
	Reads  []string `json:"reads"`
	Writes []string `json:"writes"`
	Why    string   `json:"why"`
}

// ConvertLegacyRecipe converts one legacy patches/<name>/ directory into a validated schema: 3 Patch,
// returning the patch and its target category directory ("system", "kernel", "cryptex", "metal", "intel", "efi", "recovery").
func ConvertLegacyRecipe(repoRoot, recipeName string) (*Patch, string, error) {
	recipeDir := filepath.Join(repoRoot, "patches", recipeName)
	raw, err := os.ReadFile(filepath.Join(recipeDir, "patch.json"))
	if err != nil {
		return nil, "", fmt.Errorf("%s: read patch.json: %w", recipeName, err)
	}
	var lp legacyPatchJSON
	if err := json.Unmarshal(raw, &lp); err != nil {
		return nil, "", fmt.Errorf("%s: parse patch.json: %w", recipeName, err)
	}

	cat := CategoryForRecipe(recipeName, lp.Stage, lp.Pack)
	stage := lp.Stage
	var part delta.Part
	if cat == "efi" {
		stage = StageEFI
		part = delta.PartEFI
	} else if stage == StageRecovery {
		part = delta.PartRecovery
	}

	status := mapLegacyStatus(lp.Status)
	pack := lp.Pack
	if pack == "" {
		if stage == StageRecovery {
			pack = "recovery"
		} else {
			pack = "base"
		}
	}

	summary := extractSummary(filepath.Join(recipeDir, "README.md"), recipeName)
	req, err := convertRequires(lp.Requires, lp.Applies)
	if err != nil {
		return nil, "", fmt.Errorf("%s: requires: %w", recipeName, err)
	}

	p := &Patch{
		Schema:   SchemaVersion,
		ID:       recipeName,
		Version:  1,
		Summary:  summary,
		Status:   status,
		Pack:     pack,
		Stage:    stage,
		Part:     part,
		Variant:  lp.Variant,
		Replaces: lp.Replaces,
		Optional: lp.Optional,
		NeedsAny: lp.NeedsAny,
		Requires: req,
		ProvenOn: lp.ProvenOn,
	}

	// Preserve ordering dependencies from EFI base or file-level after hints.
	afterSeen := map[string]bool{}
	addAfter := func(dep, reason string) {
		if dep == "" || dep == recipeName || afterSeen[dep] {
			return
		}
		afterSeen[dep] = true
		p.After = append(p.After, AfterDep{Patch: dep, Reason: reason})
	}
	if cat == "efi" {
		addAfter("opencore-base", "Requires standard OpenCore EFI layout and base config.plist")
	}
	if recipeName == "opencore-user" {
		addAfter("hao-opencore", "Layered on top of hao-opencore kernel repairs and HaoExec")
	}
	if recipeName == "hao-opencore" {
		addAfter("opencore-mbp92", "Hao OpenCore binds kernel repairs after platform OpenCore")
		addAfter("opencore-generic", "Hao OpenCore binds kernel repairs after generic OpenCore")
	}

	editByPath := map[string]int{}
	lateIDs := map[string]int{}
	nextLateID := func(base string) string {
		clean := sanitizeID(base)
		if clean == "" {
			clean = "late-op"
		}
		n := lateIDs[clean]
		lateIDs[clean] = n + 1
		if n == 0 {
			return clean
		}
		return fmt.Sprintf("%s-%d", clean, n+1)
	}

	for _, f := range lp.Files {
		for _, dep := range f.After {
			switch dep {
			case "usr/lib/hao/install.json":
				addAfter("hao-runtime", "Requires hao-runtime stub embedding to write usr/lib/hao/install.json first")
			case "overlays":
				addAfter("golden-gate-control-center-guards", "Captures final code identities after System binary edits complete")
			default:
				if rePatchID.MatchString(dep) {
					addAfter(dep, "Declared file ordering dependency on "+f.Path)
				}
			}
		}

		specRels := parseStringOrSlice(f.Changes)
		specRels = append(specRels, parseStringOrSlice(f.Edits)...)

		if len(specRels) == 0 {
			// Whole-file or tree install.
			item := convertInstallItem(recipeName, f)
			p.Install = append(p.Install, item)
			continue
		}

		for _, rel := range specRels {
			spRaw, err := os.ReadFile(filepath.Join(recipeDir, rel))
			if err != nil {
				return nil, "", fmt.Errorf("%s: read %s: %w", recipeName, rel, err)
			}
			sp, err := mk.ReadSpec(spRaw)
			if err != nil {
				return nil, "", fmt.Errorf("%s: parse %s: %w", recipeName, rel, err)
			}

			if sp.Kind == patch.KindLate && sp.Late != nil {
				if staticEd := extractStaticOpenCoreEdits(sp); staticEd != nil {
					if idx, exists := editByPath[staticEd.Path]; exists {
						p.Edit[idx].Ops = append(p.Edit[idx].Ops, staticEd.Ops...)
					} else {
						editByPath[staticEd.Path] = len(p.Edit)
						p.Edit = append(p.Edit, *staticEd)
					}
				}
				lo, err := convertLegacyLateSpec(recipeName, rel, sp, nextLateID)
				if err != nil {
					return nil, "", fmt.Errorf("%s: %s: %w", recipeName, rel, err)
				}
				p.Late = append(p.Late, lo)
				continue
			}

			ed, err := convertLegacyEditSpec(sp, f)
			if err != nil {
				return nil, "", fmt.Errorf("%s: %s: %w", recipeName, rel, err)
			}
			if idx, exists := editByPath[ed.Path]; exists {
				// Merge ops onto existing EditTarget for the same path.
				p.Edit[idx].Ops = append(p.Edit[idx].Ops, ed.Ops...)
				if p.Edit[idx].Sign == nil && ed.Sign != nil {
					p.Edit[idx].Sign = ed.Sign
				}
			} else {
				editByPath[ed.Path] = len(p.Edit)
				p.Edit = append(p.Edit, ed)
			}
		}
	}

	// Translate legacy target_step shell hooks into declarative Group 1 or Group 2 typed ops.
	if lp.TargetStep != nil {
		applyTargetStepMigration(p, lp, nextLateID)
	}

	// Ensure at least one action exists even for metadata-only or placeholder recipes.
	if len(p.Mkdir) == 0 && len(p.Install) == 0 && len(p.Edit) == 0 && len(p.Remove) == 0 && len(p.Late) == 0 {
		p.Mkdir = append(p.Mkdir, MkdirItem{
			Path:   "usr/local/share/hao/" + recipeName,
			Mode:   "0755",
			Owner:  "root:wheel",
			Reason: "Marker directory for " + recipeName,
		})
	}

	if err := p.Validate(); err != nil {
		return nil, "", fmt.Errorf("%s: migrated patch failed validation: %w", recipeName, err)
	}
	return p, cat, nil
}

func mapLegacyStatus(s string) delta.Status {
	switch s {
	case "product":
		return delta.StatusTested
	case "experiment":
		return delta.StatusExperimental
	default:
		return delta.StatusDev
	}
}

func extractSummary(readmePath, fallback string) string {
	f, err := os.Open(readmePath)
	if err != nil {
		return "Migrated recipe " + fallback
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "|") {
			continue
		}
		if len(line) > 200 {
			line = line[:197] + "..."
		}
		return line
	}
	return "Migrated recipe " + fallback
}

func convertRequires(req *legacyRequires, applies json.RawMessage) (Requires, error) {
	anyC := Constraint{Any: true}
	out := Requires{OS: anyC, Donor: anyC, CPU: anyC, GPU: anyC, Firmware: anyC}
	if req != nil {
		var err error
		if len(bytes.TrimSpace(req.OS)) > 0 {
			if err = out.OS.UnmarshalJSON(req.OS); err != nil {
				return out, fmt.Errorf("os: %w", err)
			}
		}
		if len(bytes.TrimSpace(req.Donor)) > 0 {
			if err = out.Donor.UnmarshalJSON(req.Donor); err != nil {
				return out, fmt.Errorf("donor: %w", err)
			}
		}
		if len(bytes.TrimSpace(req.CPU)) > 0 {
			if err = out.CPU.UnmarshalJSON(req.CPU); err != nil {
				return out, fmt.Errorf("cpu: %w", err)
			}
		}
		if len(bytes.TrimSpace(req.GPU)) > 0 {
			if err = out.GPU.UnmarshalJSON(req.GPU); err != nil {
				return out, fmt.Errorf("gpu: %w", err)
			}
		}
		if len(bytes.TrimSpace(req.Firmware)) > 0 {
			if err = out.Firmware.UnmarshalJSON(req.Firmware); err != nil {
				return out, fmt.Errorf("firmware: %w", err)
			}
		}
		return out, nil
	}
	if len(bytes.TrimSpace(applies)) > 0 && string(bytes.TrimSpace(applies)) != `"any"` {
		var a struct {
			Builds []string `json:"builds"`
		}
		if json.Unmarshal(applies, &a) == nil && len(a.Builds) > 0 {
			out.Donor = Constraint{Values: a.Builds}
		}
	}
	return out, nil
}

func parseStringOrSlice(raw json.RawMessage) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil && s != "" {
			return []string{s}
		}
		return nil
	}
	var list []string
	if json.Unmarshal(trimmed, &list) == nil {
		return list
	}
	return nil
}

func convertInstallItem(recipeName string, f legacyFileEntry) InstallItem {
	origin := Origin{Kind: "hao"}
	from := "generated:" + recipeName + "/" + f.Path
	if f.Origin != nil {
		if f.Origin.Kind != "" {
			origin.Kind = f.Origin.Kind
		}
		origin.Name = f.Origin.Name
		origin.Row = f.Origin.Row
		origin.Source = f.Origin.Source
		if origin.Source == "" && f.Origin.File != "" {
			origin.Source = "patches/" + recipeName + "/" + f.Origin.File
		}
		origin.Note = f.Origin.Note

		switch {
		case f.Origin.Row != "" && f.Source != "":
			from = "artifact:" + f.Origin.Row + "/" + f.Source
		case f.Origin.Row != "":
			from = "artifact:" + f.Origin.Row
		case f.Origin.File != "":
			from = "file:patches/" + recipeName + "/" + f.Origin.File
		case f.Origin.Kind == "tahoe":
			from = "tahoe:" + f.Path
		case f.Origin.Kind == "oclp":
			from = "oclp:" + f.Path
		case f.Origin.Kind == "apple":
			from = "apple:" + f.Path
		}
	}

	item := InstallItem{
		To:      f.Path,
		From:    from,
		Origin:  origin,
		Tree:    f.Tree,
		Unpack:  f.Unpack,
		Exclude: f.Exclude,
		Content: f.Content,
		Reason:  f.Reason,
	}
	if f.Install != nil {
		item.Mode = f.Install.Mode
		item.Owner = f.Install.Owner
		item.Flags = f.Install.Flags
		item.DropXattrs = f.Install.DropXattrs
	}
	return item
}

func convertLegacyEditSpec(sp *mk.Spec, f legacyFileEntry) (EditTarget, error) {
	origin := Origin{
		Kind: sp.Origin["kind"],
		Name: sp.Origin["name"],
		Row:  sp.Origin["row"],
		Note: sp.Origin["note"],
	}
	if origin.Kind == "" {
		origin.Kind = "apple"
	}

	ed := EditTarget{
		Path:       sp.Path,
		Arch:       sp.Arch,
		WhenTarget: sp.WhenTarget,
		Origin:     origin,
		Sign:       sp.Sign,
		Holds:      sp.Holds,
		HoldsWhy:   sp.HoldsWhy,
	}
	if f.Input != nil && f.Input.Kind != "" && f.Input.Path != "" {
		ed.InputFrom = f.Input.Kind + ":" + f.Input.Path
	}
	if f.Install != nil {
		ed.Install = &InstallAttrs{
			Mode:  f.Install.Mode,
			Owner: f.Install.Owner,
			Flags: f.Install.Flags,
		}
	}

	isDSC := strings.Contains(sp.Path, "dyld_shared_cache")
	for _, e := range sp.Edits {
		switch e.Kind {
		case "literal":
			opName := "bytes.replace"
			if isDSC {
				opName = "dsc.replace"
			}
			argsObj := bytesReplaceArgs{
				Find:        e.Find,
				Replace:     e.Replace,
				Mask:        e.Mask,
				ReplaceMask: e.ReplaceMask,
				Count:       e.Count,
				At:          e.At,
				Base:        e.Base,
				Limit:       e.Limit,
				Section:     e.Section,
			}
			argsRaw, err := json.Marshal(argsObj)
			if err != nil {
				return ed, err
			}
			ed.Ops = append(ed.Ops, EditOp{
				ID:       e.ID,
				Op:       opName,
				Args:     argsRaw,
				Reason:   e.Reason,
				Evidence: e.Evidence,
			})
		case "matcher":
			argsObj := bytesReplaceArgs{
				Fn:       e.Fn,
				Resolved: e.Resolved,
			}
			argsRaw, err := json.Marshal(argsObj)
			if err != nil {
				return ed, err
			}
			ed.Ops = append(ed.Ops, EditOp{
				ID:       e.ID,
				Op:       "dsc.replace",
				Args:     argsRaw,
				Reason:   e.Reason,
				Evidence: e.Evidence,
			})
		case "op":
			ed.Ops = append(ed.Ops, EditOp{
				ID:         e.ID,
				Op:         e.Op,
				Args:       e.Args,
				ArgReasons: e.ArgReasons,
				Reason:     e.Reason,
				Evidence:   e.Evidence,
			})
		default:
			return ed, fmt.Errorf("unsupported legacy edit kind %q on %s", e.Kind, e.ID)
		}
	}
	return ed, nil
}

func convertLegacyLateSpec(recipeName, rel string, sp *mk.Spec, nextID func(string) string) (LateOp, error) {
	c := sp.Late
	reason := ""
	if len(sp.Edits) > 0 {
		var parts []string
		for _, e := range sp.Edits {
			parts = append(parts, e.Reason)
		}
		reason = strings.Join(parts, "; ")
	}
	if reason == "" {
		reason = "Typed late operation migrated from " + rel
	}
	baseID := strings.TrimSuffix(filepath.Base(rel), ".json")
	args := make(map[string]any, len(c.Args))
	for k, v := range c.Args {
		args[k] = v
	}

	var op string
	switch c.Name {
	case "kc.link":
		op = LateKCLink
	case "cryptex.build":
		op = LateCryptexRebuild
	case "cryptex.stub":
		op = LateHaoEmbedStubs
	case "identities.record":
		op = LateHaoRecordIdentities
	case "hao.stamp":
		op = LateHaoStamp
	case "kc.bind", "opencore.config":
		op = LateOCBindKernelRepairs
	default:
		return LateOp{}, fmt.Errorf("unmapped legacy late function %q", c.Name)
	}

	return LateOp{
		ID:     nextID(baseID),
		Op:     op,
		Path:   sp.Path,
		Args:   args,
		Reason: reason,
	}, nil
}

// applyTargetStepMigration ensures every one of the 18 legacy target_step shell hooks is
// represented as a declarative Group 1 edit or typed Group 2 late op, eliminating shell hooks.
func applyTargetStepMigration(p *Patch, lp legacyPatchJSON, nextID func(string) string) {
	hasLateOp := func(op string) bool {
		for _, lo := range p.Late {
			if lo.Op == op {
				return true
			}
		}
		return false
	}

	hasEditPath := func(path string) bool {
		for _, ed := range p.Edit {
			if ed.Path == path {
				return true
			}
		}
		return false
	}

	switch p.ID {
	case "dev-capture":
		if hasEditPath("EFI/OC/config.plist") {
			return
		}
		// Replaces apply.sh: sets SIP bit 0x4 (task-for-pid) in EFI/OC/config.plist declaratively.
		args, _ := json.Marshal(map[string]any{
			"key":   []any{"NVRAM", "Add", "7C436110-AB2A-4BBB-A880-FE41995C9F82", "csr-active-config"},
			"value": map[string]any{"$data": "BwgAAA=="}, // 0x00000807 = 0x803 | 0x4
		})
		p.Edit = append(p.Edit, EditTarget{
			Path:   "EFI/OC/config.plist",
			Origin: Origin{Kind: "opencore", Name: "OpenCore config.plist"},
			Ops: []EditOp{{
				ID:     "enable-sip-task-for-pid",
				Op:     "opencore.set",
				Args:   args,
				Reason: "Set SIP bit 0x4 (task-for-pid) so dev-capture swift-inspect can attach",
			}},
		})
	case "dev-diagnostics":
		if hasEditPath("EFI/OC/config.plist") {
			return
		}
		// Replaces apply.sh: sets OpenCore debug log target, display level, and SIP 0x827 declaratively.
		targetArgs, _ := json.Marshal(map[string]any{"key": []any{"Misc", "Debug", "Target"}, "value": 0x41})
		levelArgs, _ := json.Marshal(map[string]any{"key": []any{"Misc", "Debug", "DisplayLevel"}, "value": 0x40})
		csrArgs, _ := json.Marshal(map[string]any{
			"key":   []any{"NVRAM", "Add", "7C436110-AB2A-4BBB-A880-FE41995C9F82", "csr-active-config"},
			"value": map[string]any{"$data": "JwgAAA=="}, // 0x00000827 = 0x803 | 0x24
		})
		p.Edit = append(p.Edit, EditTarget{
			Path:   "EFI/OC/config.plist",
			Origin: Origin{Kind: "opencore", Name: "OpenCore config.plist"},
			Ops: []EditOp{
				{
					ID:     "opencore-debug-target",
					Op:     "opencore.set",
					Args:   targetArgs,
					Reason: "Enable OpenCore file logging on ESP (0x41, no screen output)",
				},
				{
					ID:     "opencore-debug-level",
					Op:     "opencore.set",
					Args:   levelArgs,
					Reason: "Enable OpenCore info log lines (0x40)",
				},
				{
					ID:     "enable-sip-dtrace",
					Op:     "opencore.set",
					Args:   csrArgs,
					Reason: "Set SIP bits 0x24 (task-for-pid + unrestricted DTrace) for dev benchmarks",
				},
			},
		})
	case "hao-runtime", "hao-runtime-fold", "hao-runtime-fold-catalog":
		row := strings.ReplaceAll(p.ID, "-", "_")
		if !hasLateOp(LateHaoEmbedStubs) {
			p.Late = append(p.Late, LateOp{
				ID:   nextID("embed-system-stubs"),
				Op:   LateHaoEmbedStubs,
				Path: "usr/lib/hao/install.json",
				Args: map[string]any{
					"row":            row,
					"manifest":       "embed/manifest.json",
					"verify_unbound": true,
				},
				Reason: "Embed x86_64 launcher stubs into arm64-only System binaries and record install.json",
			})
		}
		if !hasLateOp(LateAOTBuild) {
			p.Late = append(p.Late, LateOp{
				ID:   nextID("aot-cache-build"),
				Op:   LateAOTBuild,
				Path: "private/var/db/hao",
				Args: map[string]any{
					"parallel": true,
				},
				Reason: "Pre-build AOT translation caches for translated arm64 binaries",
			})
		}
	case "golden-gate-control-center-guards":
		if !hasLateOp(LateHaoEmbedStubs) {
			p.Late = append(p.Late, LateOp{
				ID:   nextID("rebind-control-center-stub"),
				Op:   LateHaoEmbedStubs,
				Path: "System/Library/CoreServices/ControlCenter.app/Contents/MacOS/ControlCenter",
				Args: map[string]any{
					"row":            "hao_runtime",
					"manifest":       "embed/manifest.json",
					"verify_unbound": true,
				},
				Reason: "Rebind ControlCenter x86_64 launcher stub to guarded arm64e slice",
			})
		}
	case "golden-gate-native-identities":
		if !hasLateOp(LateHaoRecordIdentities) {
			progs := make([]any, 0, len(lp.TargetStep.Writes))
			for _, w := range lp.TargetStep.Writes {
				if patch.PlainPath(w) {
					progs = append(progs, w)
				}
			}
			if len(progs) == 0 {
				progs = []any{"System/Library/CoreServices/golden-gate-native-identities.json"}
			}
			p.Late = append(p.Late, LateOp{
				ID:     nextID("record-native-identities"),
				Op:     LateHaoRecordIdentities,
				Path:   "usr/lib/hao/native-identities.json",
				Args:   map[string]any{"programs": progs},
				Reason: "Record code identities of re-signed System binaries for hao-runtime",
			})
		}
	case "golden-gate-shared-cache", "golden-gate-shared-cache-catalog", "golden-gate-shared-cache-install":
		if !hasLateOp(LateCryptexRebuild) {
			step := "rebuild-fold"
			if p.ID == "golden-gate-shared-cache-catalog" {
				step = "rebuild-fold-catalog"
			} else if p.ID == "golden-gate-shared-cache-install" {
				step = "install-rebuilt-cache"
			}
			p.Late = append(p.Late, LateOp{
				ID:   nextID("cryptex-rebuild"),
				Op:   LateCryptexRebuild,
				Path: "System/Volumes/Preboot/Cryptexes/OS/System/Library/dyld/dyld_shared_cache_x86_64",
				Args: map[string]any{
					"cryptex": "os",
					"step":    step,
				},
				Reason: "Rebuild OS cryptex x86_64 dyld shared cache with folded providers and swmd",
			})
		}
	case "golden-gate-live-text-service":
		if !hasLateOp(LateCryptexRebuild) {
			p.Late = append(p.Late, LateOp{
				ID:   nextID("live-text-cryptex"),
				Op:   LateCryptexRebuild,
				Path: "System/Library/CoreServices/golden-gate-live-text-service.json",
				Args: map[string]any{
					"cryptex": "os",
					"step":    "live-text-bind",
				},
				Reason: "Bind Live Text x86_64 service shim against rebuilt OS cryptex shared cache",
			})
		}
	}
}

// extractStaticOpenCoreEdits lifts pure-data plist.set / opencore.set / opencore.kernel-add
// edits out of a legacy opencore.config late spec into direct Group 1 EditTarget ops on
// EFI/OC/config.plist, keeping dynamic BootKC bindings in Group 2 oc.bind-kernel-repairs.
func extractStaticOpenCoreEdits(sp *mk.Spec) *EditTarget {
	if sp.Late == nil || sp.Late.Name != "opencore.config" || sp.Path != "EFI/OC/config.plist" {
		return nil
	}
	var ops []EditOp
	for _, e := range sp.Edits {
		if e.Kind != "op" {
			continue
		}
		if e.Op != "plist.set" && e.Op != "opencore.set" && e.Op != "opencore.kernel-add" {
			continue
		}
		var m map[string]any
		dec := json.NewDecoder(bytes.NewReader(e.Args))
		dec.UseNumber()
		if err := dec.Decode(&m); err != nil {
			continue
		}
		// Skip edits whose values depend on dynamic kernel_collection / tool computation or placeholders.
		if _, has := m["kernel_collection"]; has {
			continue
		}
		if _, has := m["value_from"]; has {
			continue
		}
		if _, has := m["when"]; has {
			continue
		}
		if rawKeys, has := m["keys"]; has {
			// Skip multi-key dynamic opencore.set summaries.
			if kl, ok := rawKeys.([]any); !ok || len(kl) != 1 {
				continue
			} else if s, ok := kl[0].(string); ok {
				parts := strings.Split(s, ".")
				keyAny := make([]any, len(parts))
				for i, p := range parts {
					keyAny[i] = p
				}
				m["key"] = keyAny
				delete(m, "keys")
			}
		}
		if rawKey, has := m["key"]; has {
			if kl, ok := rawKey.([]any); ok && len(kl) > 0 && kl[0] == "#hao" {
				continue
			}
		}
		delete(m, "tool")
		if e.Op == "opencore.kernel-add" {
			// Skip placeholder descriptive bundle lists.
			if rawB, has := m["bundles"]; has {
				if bl, ok := rawB.([]any); ok {
					skip := false
					for _, x := range bl {
						if s, ok := x.(string); ok && strings.Contains(s, " ") {
							skip = true
						}
					}
					if skip {
						continue
					}
				}
			}
			// Remove redundant BundlePath inside entry when bundles has 1 entry (patch.ParseChanges convention).
			if rawEntry, ok := m["entry"].(map[string]any); ok {
				delete(rawEntry, "BundlePath")
			}
		}
		cleanArgs, err := json.Marshal(m)
		if err != nil {
			continue
		}
		op := EditOp{
			ID:         e.ID,
			Op:         e.Op,
			Args:       cleanArgs,
			ArgReasons: e.ArgReasons,
			Reason:     e.Reason,
			Evidence:   e.Evidence,
		}
		// Verify this single op passes schema3 validation before lifting.
		probe := EditTarget{
			Path:   sp.Path,
			Origin: Origin{Kind: "opencore", Name: "OpenCore config.plist"},
			Ops:    []EditOp{op},
		}
		if _, err := ConvertEditToMakeSpec(&Patch{ID: "probe"}, probe); err != nil {
			continue
		}
		ops = append(ops, op)
	}
	if len(ops) == 0 {
		return nil
	}
	return &EditTarget{
		Path:   sp.Path,
		Origin: Origin{Kind: "opencore", Name: "OpenCore config.plist"},
		Ops:    ops,
	}
}

func sanitizeID(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	prevDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// LegacyRecipeNames lists all legacy patches/<name>/ directories containing patch.json.
func LegacyRecipeNames(repoRoot string) ([]string, error) {
	patchesDir := filepath.Join(repoRoot, "patches")
	entries, err := os.ReadDir(patchesDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(patchesDir, e.Name(), "patch.json")); err == nil {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out, nil
}
