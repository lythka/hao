package tahoe

import (
	"testing"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

func TestJSONIsPythons(t *testing.T) {
	v := map[string]any{"b": []any{}, "a": map[string]any{}, "é \U0001f600\x7f": "<&>\"\\\n\t\x01\b\f", "n": nil, "list": []any{1, true, "x"}}
	got := append(pyjson.Dumps(v, 2, true), '\n')
	theirs := python(t, "import json,sys; print(json.dumps(json.loads(sys.argv[1]), indent=2, sort_keys=True))", string(got))
	if theirs != string(got) {
		t.Errorf("%s\nthe Python says\n%s", got, theirs)
	}
}
