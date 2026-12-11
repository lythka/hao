package targetcli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/lythka/hao/internal/engine/delta"
)

// VerifyProblem describes one file mismatch found by `hao verify`.
type VerifyProblem struct {
	Path    string `json:"path"`
	Source  string `json:"source"`
	Problem string `json:"problem"` // missing | content | outside | removed-still-present | drift
	Want    string `json:"want,omitempty"`
	Have    string `json:"have,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// VerifyResult summarizes a read-only `hao verify` run.
type VerifyResult struct {
	Mode     string          `json:"mode"` // delta | manifests
	OK       int             `json:"ok"`
	Seeded   int             `json:"seeded"`
	Problems []VerifyProblem `json:"problems,omitempty"`
	Parts    map[string]int  `json:"parts,omitempty"`
}

// VerifyOptions configures `hao verify`.
type VerifyOptions struct {
	Root     string // target volume root (default "/")
	StateDir string // optional override for <root>/private/var/db/hao
	Sources  []string
}

type legacyManifest struct {
	Format int `json:"format"`
	Pack   string `json:"pack"`
	Files  map[string]struct {
		SHA256  string `json:"sha256"`
		Content string `json:"content"`
		Reason  string `json:"reason"`
	} `json:"files"`
}

// VerifyRoot verifies an installed volume against either 7-part delta.json ledgers
// (under <state>/deltas/*.delta.json, with stock.json checkpoint when present) or
// legacy manifest.json files (under <state>/manifests/*.json or explicit Sources).
// Every file is opened with O_NOFOLLOW and checked to reside strictly inside root.
func VerifyRoot(ctx context.Context, opt VerifyOptions) (*VerifyResult, error) {
	root := opt.Root
	if root == "" {
		root = "/"
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve root %s: %w", root, err)
	}
	stateDir := opt.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(realRoot, "private", "var", "db", "hao")
	}

	// Prefer 7-part delta.json ledgers when no explicit legacy manifest sources are given.
	if len(opt.Sources) == 0 {
		deltasDir := filepath.Join(stateDir, "deltas")
		if entries, err := os.ReadDir(deltasDir); err == nil {
			var deltaPaths []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".delta.json") {
					deltaPaths = append(deltaPaths, filepath.Join(deltasDir, e.Name()))
				}
			}
			if len(deltaPaths) > 0 {
				sort.Strings(deltaPaths)
				return verifyDeltas(ctx, realRoot, deltasDir, deltaPaths)
			}
		}
	}

	return verifyLegacyManifests(ctx, realRoot, stateDir, opt.Sources)
}

func verifyDeltas(ctx context.Context, realRoot, deltasDir string, deltaPaths []string) (*VerifyResult, error) {
	res := &VerifyResult{Mode: "delta", Parts: map[string]int{}}
	for _, dp := range deltaPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d, err := delta.ReadFile(dp)
		if err != nil {
			return nil, fmt.Errorf("read delta %s: %w", dp, err)
		}
		res.Parts[string(d.Part)] = len(d.Entries)

		// If a matching <part>.stock.json sits beside <part>.delta.json, run full Zero Unexplained Diffs check!
		stockPath := filepath.Join(deltasDir, string(d.Part)+".stock.json")
		if stock, err := delta.ReadStockFile(stockPath); err == nil {
			_, cpErr := delta.VerifyRoot(ctx, stock, realRoot, delta.DefaultIgnorePrefixes, d)
			if cpErr != nil {
				var drift *delta.DriftError
				if errors.As(cpErr, &drift) {
					for _, f := range drift.Report.Findings {
						res.Problems = append(res.Problems, VerifyProblem{
							Path:    f.Path,
							Source:  string(d.Part),
							Problem: string(f.Kind),
							Detail:  f.Detail,
						})
					}
					continue
				}
				return nil, cpErr
			}
			res.OK += len(d.Entries)
			continue
		}

		// Without a stock snapshot on disk, verify every declared delta entry on disk directly.
		for _, e := range d.Entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			target, ok := safeJoin(realRoot, e.Path)
			if !ok {
				res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "outside"})
				continue
			}
			if e.Verb == delta.VerbRemoved {
				if _, err := os.Lstat(target); err == nil {
					res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "removed-still-present"})
				} else {
					res.OK++
				}
				continue
			}
			if e.EffectiveKind() == delta.KindSymlink {
				got, err := os.Readlink(target)
				if err != nil {
					res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "missing"})
				} else if got != e.Target {
					res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "content", Want: e.Target, Have: got})
				} else {
					res.OK++
				}
				continue
			}
			got, status := hashNoFollow(realRoot, target)
			switch status {
			case "outside":
				res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "outside"})
			case "missing":
				res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "missing"})
			default:
				if got != e.SHA256 {
					res.Problems = append(res.Problems, VerifyProblem{Path: e.Path, Source: string(d.Part), Problem: "content", Want: e.SHA256, Have: got})
				} else {
					res.OK++
				}
			}
		}
	}
	return res, nil
}

func verifyLegacyManifests(ctx context.Context, realRoot, stateDir string, sources []string) (*VerifyResult, error) {
	var paths []string
	if len(sources) == 0 {
		sources = []string{filepath.Join(stateDir, "manifests")}
	}
	for _, s := range sources {
		st, err := os.Stat(s)
		if err != nil {
			return nil, fmt.Errorf("%s: no manifest found", s)
		}
		if !st.IsDir() {
			paths = append(paths, s)
			continue
		}
		if mp := filepath.Join(s, "manifest.json"); fileExists(mp) {
			paths = append(paths, mp)
			continue
		}
		entries, err := os.ReadDir(s)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				if mp := filepath.Join(s, e.Name(), "manifest.json"); fileExists(mp) {
					paths = append(paths, mp)
				}
			} else if strings.HasSuffix(e.Name(), ".json") {
				paths = append(paths, filepath.Join(s, e.Name()))
			}
		}
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, errors.New("no delta ledgers or pack manifests found")
	}

	res := &VerifyResult{Mode: "manifests", Parts: map[string]int{}}
	for _, mp := range paths {
		raw, err := os.ReadFile(mp)
		if err != nil {
			return nil, err
		}
		var m legacyManifest
		if err := json.Unmarshal(raw, &m); err != nil || m.Format != 1 || m.Files == nil {
			continue
		}
		pack := m.Pack
		if pack == "" {
			pack = filepath.Base(filepath.Dir(mp))
		}
		res.Parts[pack] = len(m.Files)

		fileKeys := make([]string, 0, len(m.Files))
		for k := range m.Files {
			fileKeys = append(fileKeys, k)
		}
		sort.Strings(fileKeys)

		for _, rel := range fileKeys {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			meta := m.Files[rel]
			target, ok := safeJoin(realRoot, rel)
			if !ok {
				res.Problems = append(res.Problems, VerifyProblem{Path: rel, Source: pack, Problem: "outside"})
				continue
			}
			got, status := hashNoFollow(realRoot, target)
			switch status {
			case "outside":
				res.Problems = append(res.Problems, VerifyProblem{Path: rel, Source: pack, Problem: "outside"})
			case "missing":
				res.Problems = append(res.Problems, VerifyProblem{Path: rel, Source: pack, Problem: "missing"})
			default:
				if got == meta.SHA256 {
					res.OK++
				} else if meta.Content == "seed" {
					res.OK++
					res.Seeded++
				} else {
					res.Problems = append(res.Problems, VerifyProblem{Path: rel, Source: pack, Problem: "content", Want: meta.SHA256, Have: got})
				}
			}
		}
	}
	return res, nil
}

func safeJoin(realRoot, rel string) (string, bool) {
	if rel == "" || strings.HasPrefix(rel, "/") {
		return "", false
	}
	parts := strings.Split(rel, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", false
		}
	}
	target := filepath.Join(realRoot, filepath.FromSlash(rel))
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		// Parent may not exist -> missing, not outside.
		if os.IsNotExist(err) {
			return target, true
		}
		return "", false
	}
	prefix := strings.TrimSuffix(realRoot, "/") + "/"
	if parent != realRoot && !strings.HasPrefix(parent, prefix) {
		return "", false
	}
	return target, true
}

func hashNoFollow(realRoot, target string) (hexSum string, status string) {
	fd, err := syscall.Open(target, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", "outside"
		}
		return "", "missing"
	}
	f := os.NewFile(uintptr(fd), target)
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", "missing"
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", "missing"
	}
	return hex.EncodeToString(h.Sum(nil)), "ok"
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
