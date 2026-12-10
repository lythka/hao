package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// HostPins mirrors tools/hao/data/host.json for CI and release readiness checks.
type HostPins struct {
	Python struct {
		Build string `json:"build"`
		Kit   string `json:"kit"`
	} `json:"python"`
	Go struct {
		Min    string `json:"min"`
		Pinned string `json:"pinned"`
	} `json:"go"`
	Xcode           string `json:"xcode"`
	HostMacOSTested string `json:"host_macos_tested"`
}

func defaultHostPins() HostPins {
	var p HostPins
	p.Python.Build = "3.14"
	p.Python.Kit = "3.12"
	p.Go.Min = "1.26.0"
	p.Go.Pinned = "1.27.4"
	p.Xcode = "27.2"
	p.HostMacOSTested = "26.0"
	return p
}

// LoadHostPins loads host.json from the checkout (falling back to built-in pins if absent).
func LoadHostPins(top string) HostPins {
	p := defaultHostPins()
	for _, rel := range []string{filepath.Join("ci", "host.json"), filepath.Join("tools", "hao", "data", "host.json")} {
		if b, err := os.ReadFile(filepath.Join(top, rel)); err == nil {
			var parsed HostPins
			if json.Unmarshal(b, &parsed) == nil {
				if parsed.Python.Build != "" {
					p.Python.Build = parsed.Python.Build
				}
				if parsed.Python.Kit != "" {
					p.Python.Kit = parsed.Python.Kit
				}
				if parsed.Go.Min != "" {
					p.Go.Min = parsed.Go.Min
				}
				if parsed.Go.Pinned != "" {
					p.Go.Pinned = parsed.Go.Pinned
				}
				if parsed.Xcode != "" {
					p.Xcode = parsed.Xcode
				}
				if parsed.HostMacOSTested != "" {
					p.HostMacOSTested = parsed.HostMacOSTested
				}
				return p
			}
		}
	}
	return p
}

var (
	reShebangPy = regexp.MustCompile(`^#!\s*(?:/usr/bin/env\s+)?(\S*python[0-9.]*)`)
	reGoVer     = regexp.MustCompile(`\bgo(\d+\.\d+(?:\.\d+)?)`)
	reVerNums   = regexp.MustCompile(`\d+`)
)

func parseVerTuple(s string) [3]int {
	var out [3]int
	parts := reVerNums.FindAllString(s, 3)
	for i, part := range parts {
		out[i], _ = strconv.Atoi(part)
	}
	return out
}

func verLess(a, b string) bool {
	ta, tb := parseVerTuple(a), parseVerTuple(b)
	for i := range 3 {
		if ta[i] != tb[i] {
			return ta[i] < tb[i]
		}
	}
	return false
}

func verEqual(a, b string) bool {
	return parseVerTuple(a) == parseVerTuple(b)
}

// CIDoctor runs the read-only host readiness checks for CI (purpose="ci") or a release proof (purpose="release").
// It covers python, shebangs, go, xcode/metal, and macos with the same rules as tools/hao/src/doctor.py.
func CIDoctor(ctx context.Context, h Host, top, purpose string) []Check {
	return ciDoctor(ctx, h, top, purpose, exec.LookPath)
}

func ciDoctor(ctx context.Context, h Host, top, purpose string, lookPath func(string) (string, error)) []Check {
	pins := LoadHostPins(top)
	var out []Check
	out = append(out, checkCIPython(ctx, h, pins, lookPath)...)
	out = append(out, checkCIShebangs(ctx, h, top, pins))
	out = append(out, checkCIGo(ctx, h, purpose, pins))
	out = append(out, checkCIXcode(ctx, h, purpose, pins)...)
	out = append(out, checkCIMacOS(ctx, h, pins))
	return out
}

func checkCIPython(ctx context.Context, h Host, pins HostPins, lookPath func(string) (string, error)) []Check {
	want := pins.Python.Build
	name := "python" + want
	found, err := lookPath(name)
	if err != nil || found == "" {
		return []Check{{
			Name:   "python",
			State:  Fail,
			Detail: fmt.Sprintf("%s is not on PATH (the build tools run it)", name),
			Fix:    fmt.Sprintf("install Python %s from python.org", want),
		}}
	}
	verOut, err := h.Run(ctx, found, "--version")
	if err != nil {
		return []Check{{
			Name:   "python",
			State:  Fail,
			Detail: fmt.Sprintf("%s --version failed: %v", found, err),
			Fix:    fmt.Sprintf("install Python %s from python.org", want),
		}}
	}
	nums := reVerNums.FindAllString(string(verOut), 3)
	if len(nums) < 2 || nums[0]+"."+nums[1] != want {
		have := strings.TrimSpace(string(verOut))
		return []Check{{
			Name:   "python",
			State:  Fail,
			Detail: fmt.Sprintf("%s reports %s; this place needs Python %s", found, have, want),
			Fix:    fmt.Sprintf("install Python %s from python.org", want),
		}}
	}
	return []Check{
		{Name: "python", State: OK, Detail: "Python " + strings.Join(nums, ".")},
		{Name: "python", State: OK, Detail: "the build tools run " + found},
	}
}

func checkCIShebangs(ctx context.Context, h Host, top string, pins HostPins) Check {
	want := "python" + pins.Python.Build
	out, err := h.Run(ctx, "/usr/bin/git", "-C", top, "ls-files")
	if err != nil {
		return Check{Name: "shebangs", State: Warn, Detail: "not a checkout: not checked"}
	}
	other := map[string]int{}
	for _, rel := range strings.Fields(string(out)) {
		f, err := os.Open(filepath.Join(top, rel))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		var first string
		if sc.Scan() {
			first = strings.TrimSpace(sc.Text())
		}
		_ = f.Close()
		if m := reShebangPy.FindStringSubmatch(first); len(m) > 1 && !strings.HasSuffix(m[1], want) {
			other[m[1]]++
		}
	}
	if len(other) == 0 {
		return Check{Name: "shebangs", State: OK, Detail: "every Python script names " + want}
	}
	type pair struct {
		k string
		n int
	}
	pairs := make([]pair, 0, len(other))
	for k, n := range other {
		pairs = append(pairs, pair{k, n})
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if a.n != b.n {
			return b.n - a.n
		}
		return strings.Compare(a.k, b.k)
	})
	parts := make([]string, len(pairs))
	for i, kv := range pairs {
		parts[i] = fmt.Sprintf("%d name %s", kv.n, kv.k)
	}
	return Check{
		Name:   "shebangs",
		State:  Warn,
		Detail: fmt.Sprintf("%s (pinned: %s)", strings.Join(parts, ", "), want),
		Fix:    fmt.Sprintf(`scripts run as "python%s -I SCRIPT" are unaffected; see each script's first line`, pins.Python.Build),
	}
}

func checkCIGo(ctx context.Context, h Host, purpose string, pins HostPins) Check {
	if pins.Go.Min == "" && pins.Go.Pinned == "" {
		return Check{Name: "go", State: OK, Detail: "go pin not configured"}
	}
	out, err := h.Run(ctx, "go", "version")
	have := ""
	if err == nil {
		if m := reGoVer.FindStringSubmatch(string(out)); len(m) > 1 {
			have = m[1]
		}
	}
	if have == "" {
		return Check{
			Name:   "go",
			State:  Fail,
			Detail: "no Go toolchain (go version failed)",
			Fix:    fmt.Sprintf("install Go %s (https://go.dev/dl/)", pins.Go.Pinned),
		}
	}
	if verLess(have, pins.Go.Min) {
		return Check{
			Name:   "go",
			State:  Fail,
			Detail: fmt.Sprintf("Go %s; go.mod requires %s or later", have, pins.Go.Min),
			Fix:    fmt.Sprintf("install Go %s (https://go.dev/dl/)", pins.Go.Pinned),
		}
	}
	if !verEqual(have, pins.Go.Pinned) {
		st := Warn
		if purpose == "release" {
			st = Fail
		}
		return Check{
			Name:   "go",
			State:  st,
			Detail: fmt.Sprintf("Go %s; release builds pin %s", have, pins.Go.Pinned),
			Fix:    fmt.Sprintf("install Go %s for a release proof", pins.Go.Pinned),
		}
	}
	return Check{Name: "go", State: OK, Detail: "Go " + have}
}

func checkCIXcode(ctx context.Context, h Host, purpose string, pins HostPins) []Check {
	need := purpose == "release" || purpose == "create-installer"
	failOrWarn := Warn
	if need {
		failOrWarn = Fail
	}
	out, err := h.Run(ctx, "/usr/bin/xcodebuild", "-version")
	have := ""
	if err == nil {
		first, _, _ := strings.Cut(string(out), "\n")
		have = strings.TrimSpace(strings.TrimPrefix(first, "Xcode "))
	}
	if have == "" {
		return []Check{{
			Name:   "xcode",
			State:  failOrWarn,
			Detail: "no Xcode (xcodebuild -version failed)",
			Fix:    fmt.Sprintf("install Xcode %s and its Metal toolchain (Xcode > Settings > Components)", pins.Xcode),
		}}
	}
	var res []Check
	if !verEqual(have, pins.Xcode) {
		st := Warn
		if purpose == "release" {
			st = Fail
		}
		res = append(res, Check{
			Name:   "xcode",
			State:  st,
			Detail: fmt.Sprintf("Xcode %s; the Metal rows are compared byte for byte at %s", have, pins.Xcode),
			Fix:    fmt.Sprintf("install Xcode %s for a release proof", pins.Xcode),
		})
	} else {
		res = append(res, Check{Name: "xcode", State: OK, Detail: "Xcode " + have})
	}
	if _, err := h.Run(ctx, "/usr/bin/xcrun", "--no-cache", "--find", "metal"); err != nil {
		res = append(res, Check{
			Name:   "xcode",
			State:  failOrWarn,
			Detail: "no Metal toolchain (xcrun --find metal failed)",
			Fix:    "Xcode > Settings > Components: Metal Toolchain",
		})
	}
	return res
}

func checkCIMacOS(ctx context.Context, h Host, pins HostPins) Check {
	out, err := h.Run(ctx, "sw_vers", "-productVersion")
	if err != nil {
		return Check{Name: "macos", State: Warn, Detail: "not macOS: not checked"}
	}
	have := strings.TrimSpace(string(out))
	if verLess(have, pins.HostMacOSTested) {
		return Check{
			Name:   "macos",
			State:  Warn,
			Detail: fmt.Sprintf("macOS %s; builds were made on %s and later", have, pins.HostMacOSTested),
		}
	}
	return Check{Name: "macos", State: OK, Detail: "macOS " + have}
}
