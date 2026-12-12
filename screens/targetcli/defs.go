package targetcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/lythka/hao/plan/trust"
)

const (
	// DefaultDefsDir holds user-upgraded signed .haodefs runtime definitions.
	DefaultDefsDir = "/Library/Application Support/hao/definitions"
	// DefaultBaselineDefsDir holds the image's baseline .haodefs on the System volume.
	DefaultBaselineDefsDir = "/usr/lib/hao/definitions"
	defsPreviousSubdir     = "previous"
)

// DefsStatus describes the currently active, previous (revertible), and baseline definitions.
type DefsStatus struct {
	Build    string            `json:"build"`
	Active   *trust.DefsHeader `json:"active,omitempty"`
	Previous *trust.DefsHeader `json:"previous,omitempty"`
	Baseline *trust.DefsHeader `json:"baseline,omitempty"`
}

// InspectDefs inspects active, previous, and baseline .haodefs for osBuild (or any build if empty).
func InspectDefs(defsDir, baselineDir, osBuild string) DefsStatus {
	if defsDir == "" {
		defsDir = DefaultDefsDir
	}
	if baselineDir == "" {
		baselineDir = DefaultBaselineDefsDir
	}
	return DefsStatus{
		Build:    osBuild,
		Active:   newestDefsIn(defsDir, osBuild),
		Previous: newestDefsIn(filepath.Join(defsDir, defsPreviousSubdir), osBuild),
		Baseline: newestDefsIn(baselineDir, osBuild),
	}
}

// DefsSummary returns a concise one-line status string for `hao status`.
func DefsSummary(defsDir, baselineDir, osBuild string) string {
	st := InspectDefs(defsDir, baselineDir, osBuild)
	switch {
	case st.Active != nil:
		return fmt.Sprintf("%s v%d (upgraded)", st.Active.Build, st.Active.Version)
	case st.Baseline != nil:
		return fmt.Sprintf("%s v%d (baseline)", st.Baseline.Build, st.Baseline.Version)
	default:
		return "none installed"
	}
}

func newestDefsIn(dir, osBuild string) *trust.DefsHeader {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var best *trust.DefsHeader
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), trust.DefsSuffix) {
			continue
		}
		full := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		h, err := trust.ParseDefs(raw)
		if err != nil {
			continue
		}
		if osBuild != "" && h.Build != osBuild {
			continue
		}
		h.Path = full
		if best == nil || h.Version > best.Version {
			best = h
		}
	}
	return best
}

// UpgradeOptions configures `hao upgrade --from FILE` or `hao upgrade --revert`.
type UpgradeOptions struct {
	FromFile    string
	SigFile     string // default: FromFile + ".sig"
	Revert      bool
	DefsDir     string
	BaselineDir string
	OSBuild     string
	Keys        trust.Keys
	Launcher    string
	EUID        int
	Run         Runner
}

// InstallDefsFromFile verifies a signed .haodefs file (SSHSIG in namespace "hao-definitions"),
// checks header + body SHA-256 + target OS build, validates via `<launcher> --defs-check`
// when launcher is present, preserves any current active file under previous/, and atomically
// installs `<build>-<version>.haodefs`.
func InstallDefsFromFile(ctx context.Context, opt UpgradeOptions) (*trust.DefsHeader, error) {
	if opt.EUID != 0 {
		return nil, fmt.Errorf("%w: run as sudo hao upgrade", ErrNeedRoot)
	}
	defsDir := opt.DefsDir
	if defsDir == "" {
		defsDir = DefaultDefsDir
	}
	if opt.Revert {
		return revertDefs(defsDir, opt.OSBuild)
	}
	if opt.FromFile == "" {
		return nil, errors.New("hao upgrade requires --from FILE or --revert")
	}
	raw, err := os.ReadFile(opt.FromFile)
	if err != nil {
		return nil, fmt.Errorf("read definitions %s: %w", opt.FromFile, err)
	}
	sigPath := opt.SigFile
	if sigPath == "" {
		sigPath = opt.FromFile + ".sig"
	}
	sigRaw, err := os.ReadFile(sigPath)
	if err != nil {
		return nil, fmt.Errorf("read signature %s: %w", sigPath, err)
	}
	if len(opt.Keys) == 0 {
		return nil, errors.New("no trusted signing keys loaded")
	}
	if _, err := trust.VerifyNamespace(raw, sigRaw, opt.Keys, trust.NamespaceDefinitions); err != nil {
		return nil, fmt.Errorf("definitions signature rejected: %w", err)
	}

	hdr, err := trust.ParseDefs(raw)
	if err != nil {
		return nil, err
	}
	if opt.OSBuild != "" && hdr.Build != opt.OSBuild {
		return nil, fmt.Errorf("definitions are for build %s, this Mac runs %s", hdr.Build, opt.OSBuild)
	}

	if err := os.MkdirAll(defsDir, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(defsDir, ".hao-defs-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	// Validate with the installed runtime launcher when available.
	launcher := opt.Launcher
	if launcher == "" {
		launcher = DefaultLauncher
	}
	if st, err := os.Stat(launcher); err == nil && !st.IsDir() && st.Mode().Perm()&0o111 != 0 {
		run := opt.Run
		if run == nil {
			run = SystemRunner
		}
		if out, err := run(ctx, launcher, "--defs-check", tmpPath); err != nil {
			return nil, fmt.Errorf("runtime --defs-check refused %s: %w (%s)", hdr.CanonicalName(), err, out)
		}
	}

	// Archive current active definitions for this build into previous/ (keep one).
	prevDir := filepath.Join(defsDir, defsPreviousSubdir)
	if cur := newestDefsIn(defsDir, hdr.Build); cur != nil && cur.Path != "" {
		if err := os.MkdirAll(prevDir, 0o755); err != nil {
			return nil, err
		}
		// Clean any older previous file for this build.
		if oldPrev := newestDefsIn(prevDir, hdr.Build); oldPrev != nil {
			_ = os.Remove(oldPrev.Path)
		}
		if err := os.Rename(cur.Path, filepath.Join(prevDir, filepath.Base(cur.Path))); err != nil {
			return nil, err
		}
	}

	dest := filepath.Join(defsDir, hdr.CanonicalName())
	if err := os.Rename(tmpPath, dest); err != nil {
		return nil, err
	}
	hdr.Path = dest
	return hdr, nil
}

func revertDefs(defsDir, osBuild string) (*trust.DefsHeader, error) {
	prevDir := filepath.Join(defsDir, defsPreviousSubdir)
	prev := newestDefsIn(prevDir, osBuild)
	cur := newestDefsIn(defsDir, osBuild)

	if prev == nil {
		if cur == nil {
			return nil, errors.New("no upgraded or previous definitions to revert")
		}
		// Remove upgraded file to return to baseline on System volume.
		if err := os.Remove(cur.Path); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if cur != nil {
		if err := os.Remove(cur.Path); err != nil {
			return nil, err
		}
	}
	dest := filepath.Join(defsDir, filepath.Base(prev.Path))
	if err := os.Rename(prev.Path, dest); err != nil {
		return nil, err
	}
	prev.Path = dest
	return prev, nil
}
