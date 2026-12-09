// Package pyjson reads JSON with the order of its keys kept and writes it as Python's json.Dumps does, for the records
// that Python wrote before and still reads.
package pyjson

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

// Object is a JSON object with its keys in the order they were read or set.
type Object struct {
	keys []string
	vals map[string]any
}

func New() *Object { return &Object{vals: map[string]any{}} }

func (o *Object) Set(k string, v any) *Object {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
	return o
}

func (o *Object) Del(k string) {
	if _, ok := o.vals[k]; ok {
		delete(o.vals, k)
		o.keys = slices.DeleteFunc(o.keys, func(s string) bool { return s == k })
	}
}

func (o *Object) Get(k string) any {
	if o == nil {
		return nil
	}
	return o.vals[k]
}

func (o *Object) Has(k string) bool { _, ok := o.vals[k]; return ok }

func (o *Object) Str(k string) string { s, _ := o.Get(k).(string); return s }

func (o *Object) Obj(k string) *Object { v, _ := o.Get(k).(*Object); return v }

func (o *Object) List(k string) []any { v, _ := o.Get(k).([]any); return v }

// Clone is a copy that shares no Object or list with O.
func Clone(v any) any {
	switch t := v.(type) {
	case *Object:
		c := New()
		for _, k := range t.keys {
			c.Set(k, Clone(t.vals[k]))
		}
		return c
	case []any:
		c := make([]any, len(t))
		for i, x := range t {
			c[i] = Clone(x)
		}
		return c
	}
	return v
}

// Decode reads one JSON value: objects as *Object, lists as []any, numbers as json.Number.
func Decode(data []byte) (any, error) {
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
		o := New()
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			v, err := decodeValue(d)
			if err != nil {
				return nil, err
			}
			o.Set(k.(string), v)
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

// Dumps is Python's json.Dumps(V, indent=INDENT, sort_keys=SORTED); INDENT below 0 is none.
func Dumps(v any, indent int, sorted bool) []byte {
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
		o := New()
		for _, k := range slices.Sorted(mapKeys(t)) {
			o.Set(k, t[k])
		}
		dump(b, o, indent, sorted, depth)
	case map[string]int:
		o := New()
		for _, k := range slices.Sorted(mapKeys(t)) {
			o.Set(k, t[k])
		}
		dump(b, o, indent, sorted, depth)
	case *Object:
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

// Equal compares two decoded values as Python compares them: objects without regard to order, numbers by value.
func Equal(a, b any) bool {
	switch x := a.(type) {
	case *Object:
		y, ok := b.(*Object)
		if !ok || x == nil || y == nil {
			return ok && x == nil && y == nil
		}
		if len(x.vals) != len(y.vals) {
			return false
		}
		for k, v := range x.vals {
			w, ok := y.vals[k]
			if !ok || !Equal(v, w) {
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
			if !Equal(x[i], y[i]) {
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

// Keys are the keys of O in their order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return slices.Clone(o.keys)
}

// Int is the whole number at K; false when there is none.
func (o *Object) Int(k string) (int64, bool) {
	switch n := o.Get(k).(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}
