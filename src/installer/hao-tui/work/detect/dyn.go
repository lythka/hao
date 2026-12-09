package detect

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/recipe/pyjson"
)

// The files read here are hao's own JSON, kept as pyjson values so that what is written again has Python's bytes.
// These few readers are copies of work/recipe's unexported ones.

func readObject(path string) (pyjson.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v, err := pyjson.Decode(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	o, ok := v.(pyjson.Object)
	if !ok {
		return nil, fmt.Errorf("%s is not a JSON object", path)
	}
	return o, nil
}

func get(v any, key string) any {
	if o, ok := v.(pyjson.Object); ok {
		x, _ := o.Get(key)
		return x
	}
	return nil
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
	case pyjson.Object:
		return len(v) > 0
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

// same is Python's == of two JSON values: an object's key order does not count, and 1 equals 1.0.
func same(a, b any) bool {
	if n, ok := a.(int); ok {
		a = json.Number(strconv.Itoa(n))
	}
	if n, ok := b.(int); ok {
		b = json.Number(strconv.Itoa(n))
	}
	switch a := a.(type) {
	case pyjson.Object:
		b, ok := b.(pyjson.Object)
		if !ok || len(a) != len(b) {
			return false
		}
		for _, m := range a {
			x, ok := b.Get(m.Key)
			if !ok || !same(m.Value, x) {
				return false
			}
		}
		return true
	case []any:
		b, ok := b.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !same(a[i], b[i]) {
				return false
			}
		}
		return true
	case json.Number:
		b, ok := b.(json.Number)
		if !ok {
			return false
		}
		if a == b {
			return true
		}
		x, e1 := a.Float64()
		y, e2 := b.Float64()
		return e1 == nil && e2 == nil && x == y
	}
	return a == b
}

// clone is a deep copy of a JSON value.
func clone(v any) any {
	switch v := v.(type) {
	case pyjson.Object:
		out := make(pyjson.Object, len(v))
		for i, m := range v {
			out[i] = pyjson.Member{Key: m.Key, Value: clone(m.Value)}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = clone(x)
		}
		return out
	}
	return v
}

// obj makes an object from keys and values in turn.
func obj(kv ...any) pyjson.Object {
	out := make(pyjson.Object, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, pyjson.Member{Key: kv[i].(string), Value: kv[i+1]})
	}
	return out
}
