package tahoe

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestJSONIsPythons(t *testing.T) {
	v := map[string]any{"b": []any{}, "a": map[string]any{}, "é \U0001f600\x7f": "<&>\"\\\n\t\x01\b\f", "n": nil, "list": []any{1, true, "x"}}
	got, err := pyJSON(v)
	if err != nil {
		t.Fatal(err)
	}
	theirs := python(t, "import json,sys; print(json.dumps(json.loads(sys.argv[1]), indent=2, sort_keys=True))", string(got))
	if theirs != string(got) {
		t.Errorf("%s\nthe Python says\n%s", got, theirs)
	}
}

// The fields of what is written are in the order of their names, as sort_keys gives them.
func TestFieldsAreInOrder(t *testing.T) {
	for _, v := range []any{record{}, total{}, origin{}, manifest{}} {
		typ := reflect.TypeOf(v)
		var names []string
		for i := range typ.NumField() {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			names = append(names, name)
		}
		if !slices.IsSorted(names) {
			t.Errorf("%v: %v", typ, names)
		}
	}
}
