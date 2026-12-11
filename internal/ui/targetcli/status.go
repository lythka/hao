// Package targetcli implements Hao's target-Mac CLI commands (status, aot, run, verify,
// update, upgrade) in native Go, replacing the legacy Python tools/hao/ target-Mac CLI and
// eliminating the bundled x86_64 CPython runtime on installed Macs.
package targetcli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lythka/hao/internal/engine/delta"
)

const (
	// DefaultStateDir holds install-record.json, deltas/, manifests/, and AOT caches on a target Mac.
	DefaultStateDir = "/private/var/db/hao"
	// DefaultLogDir holds hao command and daemon logs.
	DefaultLogDir = "/private/var/log/hao"
	// DefaultLauncher is the hao-runtime launcher binary installed on target Macs.
	DefaultLauncher = "/usr/libexec/hao"
)

// Runner abstracts external command execution for testing.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// SystemRunner runs system binaries via exec.CommandContext.
func SystemRunner(ctx context.Context, name string, args ...string) (string, error) {
	b, err := exec.CommandContext(ctx, name, args...).Output()
	return strings.TrimSpace(string(b)), err
}

// StatusInfo holds the complete read-only status snapshot of Hao on this Mac.
type StatusInfo struct {
	Hao         string            `json:"hao"`
	Where       string            `json:"where"`
	MacOS       string            `json:"macos"`
	Mac         string            `json:"mac"`
	SIP         string            `json:"sip"`
	BootArgs    string            `json:"boot_args"`
	Installed   string            `json:"installed"`
	DeltaParts  map[string]int    `json:"delta_parts,omitempty"`
	AOT         string            `json:"aot"`
	Definitions string            `json:"definitions"`
	Logs        string            `json:"logs"`
}

// StatusOptions configures GatherStatus for production or test roots.
type StatusOptions struct {
	ReleaseLabel string
	StateDir     string
	DefsDir      string
	BaselineDefs string
	LogDir       string
	Launcher     string
	Run          Runner
}

// GatherStatus collects a read-only summary of Hao, macOS, hardware, SIP, boot-args,
// install-record, 7-part delta ledgers, AOT caches, and runtime definitions.
func GatherStatus(ctx context.Context, opt StatusOptions) StatusInfo {
	run := opt.Run
	if run == nil {
		run = SystemRunner
	}
	stateDir := opt.StateDir
	if stateDir == "" {
		stateDir = DefaultStateDir
	}
	logDir := opt.LogDir
	if logDir == "" {
		logDir = DefaultLogDir
	}
	launcher := opt.Launcher
	if launcher == "" {
		if env := os.Getenv("HAO_LAUNCHER"); env != "" {
			launcher = env
		} else {
			launcher = DefaultLauncher
		}
	}
	label := opt.ReleaseLabel
	if label == "" {
		label = "dev"
	}

	out := func(name string, args ...string) string {
		s, err := run(ctx, name, args...)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(s)
	}

	where := "build-mac"
	if _, err := os.Stat(launcher); err == nil {
		where = "installed"
	}

	prodVer := out("sw_vers", "-productVersion")
	buildVer := out("sw_vers", "-buildVersion")
	macosStr := strings.TrimSpace(prodVer)
	if buildVer != "" {
		macosStr = fmt.Sprintf("%s (%s)", prodVer, buildVer)
	}

	model := out("sysctl", "-n", "hw.model")
	brand := out("sysctl", "-n", "machdep.cpu.brand_string")
	memStr := out("sysctl", "-n", "hw.memsize")
	var macParts []string
	if model != "" {
		macParts = append(macParts, model)
	}
	if brand != "" {
		macParts = append(macParts, brand)
	}
	if memBytes, err := strconv.ParseInt(memStr, 10, 64); err == nil && memBytes > 0 {
		macParts = append(macParts, fmt.Sprintf("%d GB", memBytes/(1<<30)))
	}

	sip := out("csrutil", "status")
	if sip == "" {
		sip = "unknown"
	}

	bootArgs := "(none)"
	if nv := out("nvram", "boot-args"); nv != "" {
		if _, val, ok := strings.Cut(nv, "\t"); ok && strings.TrimSpace(val) != "" {
			bootArgs = strings.TrimSpace(val)
		}
	}

	installed := "no install record"
	if raw, err := os.ReadFile(filepath.Join(stateDir, "install-record.json")); err == nil {
		var rec struct {
			Date    string   `json:"date"`
			Created string   `json:"created"`
			Release string   `json:"release"`
			Packs   []string `json:"packs"`
		}
		if json.Unmarshal(raw, &rec) == nil {
			when := rec.Date
			if when == "" {
				when = rec.Created
			}
			if when == "" {
				when = "?"
			}
			rel := rec.Release
			if rel == "" {
				rel = "?"
			}
			installed = fmt.Sprintf("%s · %s", when, rel)
			if len(rec.Packs) > 0 {
				installed += " · " + strings.Join(rec.Packs, ", ")
			}
		}
	}

	deltaParts := map[string]int{}
	for _, part := range delta.AllParts {
		dp := filepath.Join(stateDir, "deltas", string(part)+".delta.json")
		if d, err := delta.ReadFile(dp); err == nil {
			deltaParts[string(part)] = len(d.Entries)
		}
	}
	if len(deltaParts) == 0 {
		deltaParts = nil
	}

	aotSummary := AOTSummary(ctx, stateDir, run)
	defsSummary := DefsSummary(opt.DefsDir, opt.BaselineDefs, buildVer)

	return StatusInfo{
		Hao:         label,
		Where:       where,
		MacOS:       macosStr,
		Mac:         strings.Join(macParts, " · "),
		SIP:         sip,
		BootArgs:    bootArgs,
		Installed:   installed,
		DeltaParts:  deltaParts,
		AOT:         aotSummary,
		Definitions: defsSummary,
		Logs:        logDir,
	}
}

// FormatStatus writes StatusInfo as plain labelled lines or one JSON event when asJSON is true.
func FormatStatus(w io.Writer, info StatusInfo, asJSON bool) error {
	if asJSON {
		row := map[string]any{
			"ev":          "status",
			"hao":         info.Hao,
			"where":       info.Where,
			"macos":       info.MacOS,
			"mac":         info.Mac,
			"sip":         info.SIP,
			"boot_args":   info.BootArgs,
			"installed":   info.Installed,
			"aot":         info.AOT,
			"definitions": info.Definitions,
			"logs":        info.Logs,
		}
		if len(info.DeltaParts) > 0 {
			row["delta_parts"] = info.DeltaParts
		}
		raw, err := json.Marshal(row)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(raw))
		return err
	}

	rows := [][2]string{
		{"hao", info.Hao},
		{"Runs on", info.Where},
		{"macOS", info.MacOS},
		{"Mac", info.Mac},
		{"SIP", info.SIP},
		{"Boot args", info.BootArgs},
		{"Installed", info.Installed},
		{"AOT caches", info.AOT},
		{"Definitions", info.Definitions},
		{"Logs", info.Logs},
	}
	for _, r := range rows {
		fmt.Fprintf(w, "%-13s%s\n", r[0], r[1])
	}
	if len(info.DeltaParts) > 0 {
		var parts []string
		for _, p := range delta.AllParts {
			if n, ok := info.DeltaParts[string(p)]; ok {
				parts = append(parts, fmt.Sprintf("%s=%d", p, n))
			}
		}
		fmt.Fprintf(w, "%-13s%s\n", "Delta parts", strings.Join(parts, ", "))
	}
	return nil
}
