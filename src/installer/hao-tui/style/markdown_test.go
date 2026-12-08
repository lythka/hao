package style_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/style"
	"github.com/lythka/hao-patcher/src/installer/hao-tui/theme"
)

// colours walks V and calls FN with the path of every colour Glamour would draw.
func colours(v reflect.Value, path string, fn func(path, c string)) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			colours(v.Elem(), path, fn)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if f.Name == "Color" || f.Name == "BackgroundColor" {
				if c := v.Field(i); !c.IsNil() {
					fn(path+"."+f.Name, c.Elem().String())
				}
				continue
			}
			colours(v.Field(i), path+"."+f.Name, fn)
		}
	}
}

// Every Markdown element and every code token reads on the ground it is drawn on, in every theme: text 4.5:1, nothing
// from a stock palette, no fill. The rule is structure and has no floor.
func TestMarkdownColoursAreTheThemes(t *testing.T) {
	for _, th := range theme.All() {
		base := style.New(th.Tokens)
		for _, on := range []style.Styles{base, base.OnSurface(), base.OnOverlay()} {
			ground := on.Tokens.BG
			roles := map[string]bool{}
			for _, r := range []string{on.Tokens.Text, on.Tokens.Muted, on.Tokens.Emphasis, on.Tokens.Secondary, on.Tokens.Success, on.Tokens.Error, on.Tokens.Border} {
				roles[r] = true
			}
			n := 0
			colours(reflect.ValueOf(on.MarkdownStyle()), "", func(path, c string) {
				n++
				switch {
				case strings.HasSuffix(path, "BackgroundColor"):
					t.Errorf("%s: %s fills %s", th.ID, path, c)
				case !roles[c]:
					t.Errorf("%s: %s is %s, not a role of the theme", th.ID, path, c)
				case path == ".HorizontalRule.Color":
				case theme.Contrast(c, ground) < 4.5:
					t.Errorf("%s: %s %s on %s is %.2f:1", th.ID, path, c, ground, theme.Contrast(c, ground))
				}
			})
			if n < 30 {
				t.Errorf("%s: only %d colours: the code tokens are not set", th.ID, n)
			}
		}
	}
}

// The code is drawn in the measured colours: truecolor, not the nearest of 256.
func TestCodeKeepsItsColours(t *testing.T) {
	s := style.New(theme.Default().Tokens)
	out := strings.Join(s.Markdown("Some `code`.\n\n```go\n// a comment\nfunc main() { x := \"text\" }\n```\n", 60), "\n")
	if strings.Contains(out, "38;5;") || !strings.Contains(out, "38;2;") {
		t.Errorf("not truecolor:\n%q", out)
	}
}
