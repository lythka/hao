package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Check is one of hao doctor's answers: ok, warn (reported, not stopping) or fail (stopping), with what it found
// and, when something is wrong, what to do.
type Check struct {
	Name   string
	State  State // OK, Warn (reported, not stopping) or Fail (stopping)
	Detail string
	Fix    string
}

// CheckSpec names a check before it runs, so a screen can show every row at once and fill them as they finish.
type CheckSpec struct {
	Name, Doing string
	Run         func(ctx context.Context) Check
}

// Doctor is the checks for making the installer on this Mac, read-only, in the order the Python hao doctor runs
// them where they overlap (macOS, disk, urls) plus the release and the terminal, which this program owns.
func Doctor(h Host, r *Release, top, cache string, free int64, online bool, term TermInfo) []CheckSpec {
	return []CheckSpec{
		{"macOS", "asking sw_vers", func(ctx context.Context) Check { return checkMacOS(ctx, h, top) }},
		{"chip", "asking uname", func(ctx context.Context) Check { return checkChip(ctx, h) }},
		{"release", "reading release.json", func(context.Context) Check { return checkRelease(r) }},
		{"signature", "looking for release.json.sig", func(context.Context) Check { return checkSignature(r) }},
		{"disk", "measuring free space", func(context.Context) Check { return checkDisk(r, cache, top, free) }},
		{"downloads", "looking in the download cache", func(context.Context) Check { return checkCache(r, cache) }},
		{"network", "asking GitHub for the release", func(ctx context.Context) Check { return checkNetwork(ctx, r, online) }},
		{"terminal", "reading the terminal", func(context.Context) Check { return checkTerminal(term) }},
	}
}

// TermInfo is what the screen knows about the terminal it draws in.
type TermInfo struct {
	Program, Profile string
	Width, Height    int
	UTF8             bool
}

func checkMacOS(ctx context.Context, h Host, top string) Check {
	out, err := h.Run(ctx, "sw_vers", "-productVersion")
	if err != nil {
		return Check{"macOS", Fail, "sw_vers did not answer: " + err.Error(), "hao runs on a Mac"}
	}
	have := strings.TrimSpace(string(out))
	tested := "26.0"
	if b, err := os.ReadFile(filepath.Join(top, "tools", "hao", "data", "host.json")); err == nil {
		var host struct {
			Tested string `json:"host_macos_tested"`
		}
		if json.Unmarshal(b, &host) == nil && host.Tested != "" {
			tested = host.Tested
		}
	}
	if versionLess(have, tested) {
		return Check{"macOS", Warn, fmt.Sprintf("macOS %s; the oldest a build was made on is %s", have, tested),
			"it may work; report it with hao report if it does not"}
	}
	return Check{"macOS", OK, "macOS " + have, ""}
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func checkChip(ctx context.Context, h Host) Check {
	out, err := h.Run(ctx, "uname", "-m")
	if err != nil {
		return Check{"chip", Warn, "uname did not answer", ""}
	}
	switch strings.TrimSpace(string(out)) {
	case "arm64":
		return Check{"chip", OK, "Apple silicon: builds the installer natively", ""}
	case "x86_64":
		return Check{"chip", OK, "Intel: builds the installer, more slowly", ""}
	}
	return Check{"chip", Warn, "an unknown chip: " + strings.TrimSpace(string(out)), ""}
}

func checkRelease(r *Release) Check {
	if r == nil {
		return Check{"release", Fail, "no release.json", "pass --release PATH, or run hao from its release folder"}
	}
	d := fmt.Sprintf("%s, %s channel, %d recipes", r.Version, orDash(r.Channel), len(r.Recipes))
	if r.State != "" && r.State != "complete" {
		return Check{"release", Fail, d + "; its state is " + r.State, "use a complete release"}
	}
	if r.Prerelease {
		return Check{"release", Warn, r.Version + " is a test release", ""}
	}
	return Check{"release", OK, d, ""}
}

func checkSignature(r *Release) Check {
	switch {
	case r == nil:
		return Check{"signature", Fail, "no release to check", ""}
	case !r.Signed():
		return Check{"signature", Warn, "this release is not signed", "check its files with hao verify-release"}
	}
	return Check{"signature", Warn, "signed; this program does not check SSH signatures yet", "run hao verify-release"}
}

// SpacePlan is tools/hao/src/space.py's plan, the Mac side: the largest stage of making the installer on this Mac,
// and the margin create-installer adds before refusing.
type SpacePlan struct {
	MacPeak, Margin float64 // GB
	FetchFiles      int
	FetchBytes      int64
}

// Peak is the free space making the installer needs on this Mac, in bytes: the peak stage plus the margin.
func Peak(r *Release, cache, top string) int64 {
	p, ok := PlanSpace(r, cache, top)
	if !ok {
		return 0
	}
	return int64((p.MacPeak + p.Margin) * 1e9)
}

// OnDrive is what the installer takes on the USB drive, in bytes: macOS 27's images, the rest of the installation files, hao and
// the volume it starts from (space-plan.json, measured). 0 when it is not known.
func OnDrive(r *Release, top string) int64 {
	var d struct {
		M      map[string]float64 `json:"measured"`
		Images float64            `json:"images_gb"`
		Boot   float64            `json:"boot_partition_gb"`
	}
	b, err := os.ReadFile(filepath.Join(top, "tools", "hao", "data", "space-plan.json"))
	if r == nil || err != nil || json.Unmarshal(b, &d) != nil || d.M == nil {
		return 0
	}
	images := d.Images
	for _, m := range r.MadeOnMac {
		if m.Row == "golden_gate_userspace" && m.Size > 0 {
			images = float64(m.Size) / 1e9
		}
	}
	return int64((images + d.M["kit_rest_drive_gb"] + d.M["hao_folder_gb"] + d.Boot) * 1e9)
}

// PlanSpace ports space.plan's Mac column; ok is false when space-plan.json is missing.
func PlanSpace(r *Release, cache, top string) (SpacePlan, bool) {
	var p SpacePlan
	if r == nil {
		return p, false
	}
	b, err := os.ReadFile(filepath.Join(top, "tools", "hao", "data", "space-plan.json"))
	if err != nil {
		return p, false
	}
	var d struct {
		M        map[string]float64 `json:"measured"`
		Margin   float64            `json:"margin_gb"`
		Recovery *float64           `json:"recovery_work_gb"`
	}
	if json.Unmarshal(b, &d) != nil || d.M == nil {
		return p, false
	}
	const gb = 1e9
	m := d.M
	p.FetchFiles, p.FetchBytes = Missing(r, cache)
	var kept float64
	for _, x := range r.Downloads {
		kept += float64(x.Size) / gb
	}
	for _, a := range r.Assets {
		kept += float64(a.Size) / gb
	}
	recovery := 3.0
	if d.Recovery != nil {
		recovery = *d.Recovery
	}
	mac := kept
	stages := []float64{mac}
	mac += m["place_unpack_gb"]
	stages = append(stages, mac, mac+m["scratch_gb"])
	mac += m["made_small_gb"]
	stages = append(stages, mac+m["metallib_work_gb"],
		mac+m["donor_tree_gb"]+m["donor_rows_gb"]+m["donor_scratch_gb"]+m["scratch_gb"])
	mac += m["donor_rows_gb"]
	stages = append(stages, mac+m["kit_stage_mac_gb"], mac+m["kit_stage_mac_gb"]+recovery, mac+m["kit_stage_mac_gb"], mac)
	for _, v := range stages {
		p.MacPeak = max(p.MacPeak, v)
	}
	p.Margin = d.Margin
	return p, true
}

func checkDisk(r *Release, cache, top string, free int64) Check {
	if free == 0 {
		free = FreeBytes(top)
	}
	need := Peak(r, cache, top)
	d := fmt.Sprintf("%s free; about %s needed", HumanSize(free), HumanSize(need))
	switch {
	case free == 0:
		return Check{"disk", Warn, "free space could not be read", ""}
	case need > 0 && free < need:
		return Check{"disk", Fail, d, fmt.Sprintf("free about %s, then check again", HumanSize(need-free))}
	}
	return Check{"disk", OK, d, ""}
}

func checkCache(r *Release, cache string) Check {
	if r == nil {
		return Check{"downloads", Warn, "no release", ""}
	}
	files, bytes := Missing(r, cache)
	total := len(r.Downloads) + len(r.Assets)
	if files == 0 {
		return Check{"downloads", OK, fmt.Sprintf("all %d files are in the cache", total), ""}
	}
	return Check{"downloads", OK, fmt.Sprintf("%d of %d files to download, %s; each is checked by sha256", files, total, HumanSize(bytes)), ""}
}

func checkNetwork(ctx context.Context, r *Release, online bool) Check {
	if !online {
		return Check{"network", Warn, "not checked (offline)", "press r to check"}
	}
	if r == nil || r.Bundle == nil || r.Bundle.URL == "" {
		return Check{"network", Warn, "this release names no download address", ""}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodHead, r.Bundle.URL, nil)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Check{"network", Fail, "GitHub did not answer: " + shortErr(err), "check the connection, then press r"}
	}
	resp.Body.Close()
	ms := time.Since(start).Milliseconds()
	if resp.StatusCode >= 400 {
		return Check{"network", Fail, fmt.Sprintf("GitHub answered %d for the release bundle", resp.StatusCode), "the release may have been withdrawn"}
	}
	return Check{"network", OK, fmt.Sprintf("GitHub has the release bundle (%d ms)", ms), ""}
}

func checkTerminal(t TermInfo) Check {
	d := fmt.Sprintf("%s, %s, %d×%d", orDash(t.Program), orDash(t.Profile), t.Width, t.Height)
	switch {
	case !t.UTF8:
		return Check{"terminal", Warn, d + "; no UTF-8", "set LANG to a UTF-8 locale for the full glyphs"}
	case t.Width < 80 || t.Height < 24:
		return Check{"terminal", Warn, d, "a window of 80×24 or more shows every screen whole"}
	}
	return Check{"terminal", OK, d, ""}
}

// FreeBytes is the free space of the file system holding PATH (its nearest existing parent).
func FreeBytes(path string) int64 {
	for p := path; p != "" && p != "."; p = filepath.Dir(p) {
		if _, err := os.Stat(p); err == nil {
			return freeOf(p)
		}
		if p == "/" {
			break
		}
	}
	return freeOf("/")
}

func orDash(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 {
		return s[i+2:]
	}
	return s
}
