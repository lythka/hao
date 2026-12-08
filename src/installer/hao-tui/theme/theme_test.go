package theme

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestEveryThemeReads(t *testing.T) {
	if n := len(All()); n < 10 || n > 20 {
		t.Fatalf("%d themes; hao ships 10 to 20", n)
	}
	if Default().ID != "hao" || Default().Kind != Brand {
		t.Fatalf("the brand theme must be first, got %s", Default().ID)
	}
	seen := map[string]bool{}
	for _, th := range All() {
		if seen[th.ID] {
			t.Errorf("duplicate id %s", th.ID)
		}
		seen[th.ID] = true
		k := th.Tokens
		if Luminance(k.BG) > 0.05 {
			t.Errorf("%s: canvas %s is not dark; hao is dark only", th.ID, k.BG)
		}
		if th.Kind == Community && th.Credit == "" {
			t.Errorf("%s: a community palette needs its credit", th.ID)
		}
		for _, g := range []struct{ name, bg string }{{"canvas", k.BG}, {"surface", k.Surface}, {"overlay", k.Overlay}} {
			for _, r := range []struct {
				role, fg string
				min      float64
			}{
				{"text", k.Text, 10}, {"muted", k.Muted, 6.5}, {"accent", k.Accent, 4.5}, {"success", k.Success, 4.5},
				{"warning", k.Warning, 4.5}, {"error", k.Error, 4.5}, {"info", k.Info, 4.5}, {"secondary", k.Secondary, 4.5},
			} {
				if c := Contrast(r.fg, g.bg); c < r.min-0.005 {
					t.Errorf("%s: %s %s on %s %s is %.2f:1, needs %.1f", th.ID, r.role, r.fg, g.name, g.bg, c, r.min)
				}
			}
		}
		for _, p := range [][3]string{{"on accent", k.OnAccent, k.Accent}, {"on selection", k.OnSelection, k.Selection}} {
			if c := Contrast(p[1], p[2]); c < 4.5 {
				t.Errorf("%s: %s %s on %s is %.2f:1", th.ID, p[0], p[1], p[2], c)
			}
		}
		if c := Contrast(k.Disabled, k.DisabledBG); c < 3 {
			t.Errorf("%s: disabled is %.2f:1", th.ID, c)
		}
		if c := Contrast(k.BorderStrong, k.BG); c < 3 {
			t.Errorf("%s: strong border is %.2f:1", th.ID, c)
		}
		for i, o := range th.Origins {
			if c := Contrast(o, k.BG); c < 3 {
				t.Errorf("%s: origin %d is %.2f:1", th.ID, i, c)
			}
		}
		if len(th.Glow) < 2 {
			t.Errorf("%s: the wordmark needs two glow stops", th.ID)
		}
	}
}

func TestBrandKeepsItsValues(t *testing.T) {
	k := Default().Tokens
	for _, c := range [][2]string{{k.BG, "#101417"}, {k.Surface, "#1A1F24"}, {k.Overlay, "#232A31"}, {k.Accent, "#4CCFD6"},
		{k.Muted, "#B4BBC3"}, {k.Success, "#62D394"}, {k.Warning, "#F1C453"}, {k.Error, "#FF7A7A"}, {k.Info, "#6DB7FF"}} {
		if !strings.EqualFold(c[0], c[1]) {
			t.Errorf("brand value moved: %s, want %s", c[0], c[1])
		}
	}
	if g := HueGap(k.Accent, k.Success); g < 30 {
		t.Errorf("brand accent sits %.0f° from done green; progress and done would read alike", g)
	}
}

func TestGet(t *testing.T) {
	if th, ok := Get("Tokyo Night"); !ok || th.ID != "tokyo-night" {
		t.Fatalf("Get by name: %v %v", th.ID, ok)
	}
	if _, ok := Get("light"); ok {
		t.Fatal("there is no light theme")
	}
}

// TestPrint lists the derived themes with -v, for the gallery and reviews.
func TestPrint(t *testing.T) {
	if !testing.Verbose() {
		t.Skip()
	}
	for _, th := range All() {
		k := th.Tokens
		fmt.Printf("%-17s bg %s surf %s ovl %s text %s muted %s accent %s/%s sel %s ok %s warn %s err %s info %s\n",
			th.ID, k.BG, k.Surface, k.Overlay, k.Text, k.Muted, k.Accent, k.OnAccent, k.Selection, k.Success, k.Warning, k.Error, k.Info)
	}
}

func TestExport(t *testing.T) {
	b, err := Export()
	if err != nil || len(b) < 1000 {
		t.Fatal(err)
	}
	if p := os.Getenv("THEME_EXPORT"); p != "" {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBricksReadInEveryTheme(t *testing.T) {
	for _, th := range All() {
		for source := range 5 {
			for _, shade := range []bool{false, true} {
				fill, onFill, rest, onRest := th.Brick(source, shade)
				if c := Contrast(onFill, fill); c < 4.5 {
					t.Errorf("%s, source %d: text on the filled part %.2f:1", th.ID, source, c)
				}
				if c := Contrast(onRest, rest); c < 6.5 {
					t.Errorf("%s, source %d: text on the empty part %.2f:1", th.ID, source, c)
				}
				if c := Contrast(fill, rest); c < 2 {
					t.Errorf("%s, source %d: filled against empty %.2f:1", th.ID, source, c)
				}
			}
		}
	}
}
