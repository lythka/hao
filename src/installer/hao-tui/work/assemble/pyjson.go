package assemble

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// kit.json, the rendered configuration and build.json are read and written by Python too. This file reads JSON with the
// order of its keys kept, and writes it as Python's json.dumps does, so a file does not say which of the two wrote it and
// the configuration's sha256 is the same number.

// object is a JSON object with its keys in the order they were read or set.
type object struct {
	keys []string
	vals map[string]any
}

func newObject() *object { return &object{vals: map[string]any{}} }

func (o *object) set(k string, v any) *object {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

func (o *object) del(k string) {
	if _, ok := o.vals[k]; ok {
		delete(o.vals, k)
		o.keys = slices.DeleteFunc(o.keys, func(s string) bool { return s == k })
	}
}

func (o *object) get(k string) any {
	if o == nil {
		return nil
	}
	return o.vals[k]
}

func (o *object) has(k string) bool { _, ok := o.vals[k]; return ok }

func (o *object) str(k string) string { s, _ := o.get(k).(string); return s }

func (o *object) obj(k string) *object { v, _ := o.get(k).(*object); return v }

func (o *object) list(k string) []any { v, _ := o.get(k).([]any); return v }

// clone is a copy that shares no object or list with O.
func clone(v any) any {
	switch t := v.(type) {
	case *object:
		c := newObject()
		for _, k := range t.keys {
			c.set(k, clone(t.vals[k]))
		}
		return c
	case []any:
		c := make([]any, len(t))
		for i, x := range t {
			c[i] = clone(x)
		}
		return c
	}
	return v
}

// decodeJSON reads one JSON value: objects as *object, lists as []any, numbers as json.Number.
func decodeJSON(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := decodeValue(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

func decodeValue(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		o := newObject()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			o.set(k.(string), v)
		}
		_, err := d.Token()
		return o, err
	case json.Delim('['):
		a := []any{}
		for d.More() {
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err := d.Token()
		return a, err
	}
	return t, nil
}

// dumps is Python's json.dumps(V, indent=INDENT, sort_keys=SORTED); INDENT below 0 is none.
func dumps(v any, indent int, sorted bool) []byte {
	var b bytes.Buffer
	dump(&b, v, indent, sorted, 0)
	return b.Bytes()
}

func dump(b *bytes.Buffer, v any, indent int, sorted bool, depth int) {
	line := func(d int) {
		if indent >= 0 {
			b.WriteByte('\n')
			b.WriteString(strings.Repeat(" ", indent*d))
		}
	}
	comma := ", "
	if indent >= 0 {
		comma = ","
	}
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(t))
	case string:
		dumpString(b, t)
	case json.Number:
		b.WriteString(t.String())
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		s := strconv.FormatFloat(t, 'f', -1, 64)
		if !strings.ContainsAny(s, ".e") {
			s += ".0"
		}
		b.WriteString(s)
	case []string:
		a := make([]any, len(t))
		for i, s := range t {
			a[i] = s
		}
		dump(b, a, indent, sorted, depth)
	case []any:
		if len(t) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteByte('[')
		for i, x := range t {
			if i > 0 {
				b.WriteString(comma)
			}
			line(depth + 1)
			dump(b, x, indent, sorted, depth+1)
		}
		line(depth)
		b.WriteByte(']')
	case map[string]string:
		o := newObject()
		for _, k := range slices.Sorted(mapKeys(t)) {
			o.set(k, t[k])
		}
		dump(b, o, indent, sorted, depth)
	case map[string]int:
		o := newObject()
		for _, k := range slices.Sorted(mapKeys(t)) {
			o.set(k, t[k])
		}
		dump(b, o, indent, sorted, depth)
	case *object:
		if t == nil {
			b.WriteString("null")
			return
		}
		if len(t.keys) == 0 {
			b.WriteString("{}")
			return
		}
		keys := t.keys
		if sorted {
			keys = slices.Sorted(slices.Values(t.keys))
		}
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteString(comma)
			}
			line(depth + 1)
			dumpString(b, k)
			b.WriteString(": ")
			dump(b, t.vals[k], indent, sorted, depth+1)
		}
		line(depth)
		b.WriteByte('}')
	default:
		panic(fmt.Sprintf("a fault in hao: %T is no JSON value", v))
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// dumpString writes S as Python does with ensure_ascii.
func dumpString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20 || (r > 0x7e && r <= 0xffff && r != 0x7f):
			fmt.Fprintf(b, `\u%04x`, r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, hi, lo)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// equalJSON compares two decoded values as Python compares them: objects without regard to order, numbers by value.
func equalJSON(a, b any) bool {
	switch x := a.(type) {
	case *object:
		y, ok := b.(*object)
		if !ok || x == nil || y == nil {
			return ok && x == nil && y == nil
		}
		if len(x.vals) != len(y.vals) {
			return false
		}
		for k, v := range x.vals {
			w, ok := y.vals[k]
			if !ok || !equalJSON(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equalJSON(x[i], y[i]) {
				return false
			}
		}
		return true
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		if x == y {
			return true
		}
		f, err1 := x.Float64()
		g, err2 := y.Float64()
		return err1 == nil && err2 == nil && f == g
	}
	return a == b
}

// mapStrings changes every string of V, keys too, with FN.
func mapStrings(v any, keys bool, fn func(string) string) any {
	switch t := v.(type) {
	case *object:
		if t == nil {
			return v
		}
		o := newObject()
		for _, k := range t.keys {
			n := k
			if keys {
				n = fn(k)
			}
			o.set(n, mapStrings(t.vals[k], keys, fn))
		}
		return o
	case []any:
		a := make([]any, len(t))
		for i, x := range t {
			a[i] = mapStrings(x, keys, fn)
		}
		return a
	case string:
		return fn(t)
	}
	return v
}
