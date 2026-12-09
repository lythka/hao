package assemble

import (
	"errors"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

func TestAssemblePreflightCatchesMissingRosettaBeforeLayout(t *testing.T) {
	b, w := firstLayers(t)
	b.darwin = 27
	b.Config.kitDir = "/kit"
	b.Config = b.Config.with("hooks", []any{
		pyjson.New().Set("name", "darwin27-kernel").Set("folder", "/staged/k").Set("kc_hook", "/staged/k/kc-hook.sh"),
	})
	w.config = b.Config
	w.fail = func(a []string) bool { return has(a, "arch", "-x86_64") }
	err := began(t, b)
	var stop *work.Stop
	if !errors.As(err, &stop) || !strings.Contains(stop.What, "Rosetta") {
		t.Fatalf("expected Rosetta Stop, got %v", err)
	}
	if index(joined(w.calls), "hdiutil attach") >= 0 || index(joined(w.calls), "diskutil partitionDisk") >= 0 {
		t.Fatalf("layout ran despite preflight failure:\n%s", strings.Join(joined(w.calls), "\n"))
	}
}
