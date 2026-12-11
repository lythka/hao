package targetcli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/lythka/hao/internal/core/trust"
)

const (
	// DefaultDefsDir holds user-upgraded signed .haodefs runtime definitions.
	DefaultDefsDir = "/Library/Application Support/hao/definitions"
	// DefaultBaselineDefsDir holds the image's baseline .haodefs on the System volume.
	DefaultBaselineDefsDir = "/usr/lib/hao/definitions"
	defsPreviousSubdir     = "previous"
	defsSuffix             = ".haodefs"
	defsFileLimit          = 64 << 20
)

var (
	reDefsHeader = regexp.MustCompile(`^hao-defs ([0-9]{1,4}) build=([0-9A-Za-z]{4,16}) version=([0-9]{1,9})$`)
	reDefsDigest = regexp.MustCompile(`^sha256 ([0-9a-f]{64})$`)
)

// DefsHeader is the parsed, body-verified metadata of one `<build>-<version>.haodefs` file.
type DefsHeader struct {
	Format  int    `json:"format"`
	Build   string `json:"build"`
	Version int    `json:"version"`
	SHA256  string `json:"sha256"`
	Path    string `json:"path,omitempty"`
}

// CanonicalName returns the strict installed filename `<build>-<version>.haodefs`.
func (d DefsHeader) CanonicalName() string {
	return fmt.Sprintf("%s-%d%s", d.Build, d.Version, defsSuffix)
}

// ParseDefs parses and verifies a .haodefs file's header lines and internal body SHA-256.
// Line 1: `hao-defs <format> build=<build> version=<N>`
// Line 2: `sha256 <hex of everything after line 2's newline>`
func ParseDefs(raw []byte) (*DefsHeader, error) {
	if len(raw) == 0 || len(raw) > defsFileLimit {
		return nil, fmt.Errorf("definitions file size %d out of range", len(raw))
	}
	nl1 := bytes.IndexByte(raw, '\n')
	if nl1 < 0 {
		return nil, errors.New("definitions file missing header line")
	}
	line1 := strings.TrimSuffix(string(raw[:nl1]), "\r")
	m1 := reDefsHeader.FindStringSubmatch(line1)
	if m1 == nil {
		return nil, fmt.Errorf("invalid hao-defs header: %.60q", line1)
	}
	rest1 := raw[nl1+1:]
	nl2 := bytes.IndexByte(rest1, '\n')
	if nl2 < 0 {
		return nil, errors.New("definitions file missing sha256 line")
	}
	line2 := strings.TrimSuffix(string(rest1[:nl2]), "\r")
	m2 := reDefsDigest.FindStringSubmatch(line2)
	if m2 == nil {
		return nil, fmt.Errorf("invalid hao-defs sha256 line: %.60q", line2)
	}
	body := rest1[nl2+1:]
	bodySum := sha256.Sum256(body)
	if hex.EncodeToString(bodySum[:]) != m2[1] {
		return nil, fmt.Errorf("definitions body sha256 mismatch: header has %s, body has %s", m2[1], hex.EncodeToString(bodySum[:]))
	}
	formatNum, _ := strconv.Atoi(m1[1])
	verNum, _ := strconv.Atoi(m1[3])
	fullSum := sha256.Sum256(raw)
	return &DefsHeader{
		Format:  formatNum,
		Build:   m1[2],
		Version: verNum,
		SHA256:  hex.EncodeToString(fullSum[:]),
	}, nil
}

// DefsStatus describes the currently active, previous (revertible), and baseline definitions.
type DefsStatus struct {
	Build    string      `json:"build"`
	Active   *DefsHeader `json:"active,omitempty"`
	Previous *DefsHeader `json:"previous,omitempty"`
	Baseline *DefsHeader `json:"baseline,omitempty"`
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

func newestDefsIn(dir, osBuild string) *DefsHeader {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var best *DefsHeader
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), defsSuffix) {
			continue
		}
		full := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		h, err := ParseDefs(raw)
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
func InstallDefsFromFile(ctx context.Context, opt UpgradeOptions) (*DefsHeader, error) {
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

	hdr, err := ParseDefs(raw)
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

func revertDefs(defsDir, osBuild string) (*DefsHeader, error) {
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
