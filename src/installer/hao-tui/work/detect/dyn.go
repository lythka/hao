package detect

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// The files read here are hao's own JSON, kept as pyjson values so that what is written again has Python's bytes.
// These few readers are copies of work/recipe's unexported ones.

func readObject(path string) (*pyjson.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	o, ok := v.(*pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object", path)
	}
	return o, nil
}

func get(v any, key string) any {
	o, _ := v.(*pyjson.Object)
	return o.Get(key)
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

func strs(v any) []string {
	out := []string{}
	for _, x := range list(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func anys(s []string) []any {
	out := make([]any, len(s))
	for i, x := range s {
		out[i] = x
	}
	return out
}

// truthy is Python's truth of a JSON value.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	case []any:
		return len(v) > 0
	case *pyjson.Object:
		return v.Len() > 0
	}
	return true
}

// pyStr is "%s" of a JSON value: None for null, a number as it is written.
func pyStr(v any) string {
	switch v := v.(type) {
	case nil:
		return "None"
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}

// orNull is S, or null for the empty string: Python's None.
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// obj makes an object from keys and values in turn.
func obj(kv ...any) *pyjson.Object {
	out := pyjson.New()
	for i := 0; i+1 < len(kv); i += 2 {
		out.Set(kv[i].(string), kv[i+1])
	}
	return out
}
