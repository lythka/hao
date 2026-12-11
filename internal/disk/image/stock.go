package image

import (
	"bytes"
	"context"
	"fmt"
	"strings"
)

// forbiddenStockMarkers identify Intel/Tahoe/OCLP/OpenCore/hao-runtime artifacts that MUST NEVER
// appear in a stock IPSW-only build (Standard A3).
var forbiddenStockMarkers = []string{
	"EFI/OC",
	"OpenCore",
	"OpenCore-Patcher",
	"usr/libexec/hao",
	"usr/lib/hao",
	"private/var/db/hao",
	"CoreWiFiTahoe",
	"Lilu.kext",
	"WhateverGreen.kext",
	"VirtualSMC.kext",
	"RSRRepair",
}

// StockAudit summarizes the verified volumes of a stock IPSW-only build.
type StockAudit struct {
	SystemEntries int
	DataEntries   int
	Leaks         []string
}

// VerifyStockZeroIntelLeakage walks the assembled stock System and Data roots via ListVolume
// and fails if any Tahoe donor, Intel/OCLP overlay, OpenCore EFI, or hao-runtime path leaked in.
func VerifyStockZeroIntelLeakage(ctx context.Context, systemDir, dataDir string) (StockAudit, error) {
	var audit StockAudit
	scan := func(label, dir string) (int, error) {
		var buf bytes.Buffer
		if err := ListVolume(ctx, dir, &buf, nil); err != nil {
			return 0, fmt.Errorf("list %s volume: %w", label, err)
		}
		entries, err := ReadList(&buf)
		if err != nil {
			return 0, fmt.Errorf("read %s list: %w", label, err)
		}
		for _, e := range entries {
			if e.Error != "" {
				return 0, fmt.Errorf("%s:%s: list error: %s", label, e.Path, e.Error)
			}
			for _, bad := range forbiddenStockMarkers {
				if strings.Contains(e.Path, bad) {
					audit.Leaks = append(audit.Leaks, fmt.Sprintf("%s:%s (matches %q)", label, e.Path, bad))
				}
			}
		}
		return len(entries), nil
	}
	var err error
	if audit.SystemEntries, err = scan("system", systemDir); err != nil {
		return audit, err
	}
	if audit.DataEntries, err = scan("data", dataDir); err != nil {
		return audit, err
	}
	if len(audit.Leaks) > 0 {
		return audit, fmt.Errorf("stock IPSW-only build leaked %d non-stock paths: %s", len(audit.Leaks), strings.Join(audit.Leaks, "; "))
	}
	return audit, nil
}
