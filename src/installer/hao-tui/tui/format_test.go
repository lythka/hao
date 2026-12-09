package tui

import (
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work"
)

// A step that counts libraries or shaders says so; one that counts bytes is as it was.
func TestAnAmountInItsUnit(t *testing.T) {
	for want, v := range map[string]work.StepView{
		"3.1 of 18.4 GB":                    {Done: 3_100_000_000, Total: 18_400_000_000},
		"1,216 of 3,400 libraries":          {Done: 1216, Total: 3400, Unit: "libraries"},
		"0 of 999 shaders":                  {Total: 999, Unit: "shaders"},
		"1,000,000 of 12,345,678 functions": {Done: 1_000_000, Total: 12_345_678, Unit: "functions"},
	} {
		if got := amountOf(v); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
