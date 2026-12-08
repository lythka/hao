package recipe

import (
	"encoding/json"
	"os"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// The recipes, packs, targets and profiles are JSON that Python reads as plain dicts, and parts of them go into the
// overlays as they are. These helpers read such values the way the Python does: a missing key is nil, and nil, false, 0, ""
// and an empty list or object are all "not there".

func readJSON(path string) (any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(b)
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: path, Err: err}
	}
	return v, nil
}

func readObject(path string) (pyjson.Object, error) {
	v, err := readJSON(path)
	if err != nil {
		return nil, err
	}
	o, ok := v.(pyjson.Object)
	if !ok {
		return nil, &os.PathError{Op: "read", Path: path, Err: errNotObject}
	}
	return o, nil
}

type plainError string

func (e plainError) Error() string { return string(e) }

const errNotObject = plainError("not a JSON object")

func get(v any, key string) any {
	if o, ok := v.(pyjson.Object); ok {
		x, _ := o.Get(key)
		return x
	}
	return nil
}

func has(v any, key string) bool {
	o, ok := v.(pyjson.Object)
	return ok && o.Has(key)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func list(v any) []any {
	a, _ := v.([]any)
	return a
}

func strs(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	var out []string
	for _, x := range list(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		return strings.Trim(string(v), "-0.eE+") != ""
	case int:
		return v != 0
	case int64:
		return v != 0
	case []any:
		return len(v) > 0
	case []string:
		return len(v) > 0
	case pyjson.Object:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// pyStr is Python's str() of a JSON value, as "%s" prints it in a message.
func pyStr(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	}
	return pyRepr(v)
}

// pyRepr is Python's repr() of a JSON value, as "%r" prints it in a message.
func pyRepr(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case bool:
		return pyStr(v)
	case string:
		q := "'"
		if strings.Contains(v, "'") && !strings.Contains(v, `"`) {
			q = `"`
		}
		return q + strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\t", `\t`, "\r", `\r`, q, `\`+q).Replace(v) + q
	case json.Number:
		return string(v)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			parts[i] = pyRepr(x)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case pyjson.Object:
		parts := make([]string, len(v))
		for i, m := range v {
			parts[i] = pyRepr(m.Key) + ": " + pyRepr(m.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	b, _ := pyjson.Encode(v, pyjson.Style{Indent: -1})
	return string(b)
}

func under(path, root string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimRight(root, "/")+"/")
}
