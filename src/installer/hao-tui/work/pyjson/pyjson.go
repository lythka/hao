// Package pyjson reads JSON with the order of its keys kept and writes it as Python's json.dumps does, byte for byte
// (ensure_ascii, Python's float repr): records, manifests and reports that Python wrote or reads, several of them
// pinned by sha256 or compared with Python's output.
package pyjson

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Object is a JSON object with its keys in the order they were read or set. A nil *Object is written as null.
type Object struct {
	keys []string
	vals map[string]any
}

func New() *Object { return &Object{vals: map[string]any{}} }

// Set gives K the value V: in its place when K is there, as a dict does, else at the end.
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

func (o *Object) Has(k string) bool {
	if o == nil {
		return false
	}
	_, ok := o.vals[k]
	return ok
}

func (o *Object) Str(k string) string { s, _ := o.Get(k).(string); return s }

func (o *Object) Obj(k string) *Object { v, _ := o.Get(k).(*Object); return v }

func (o *Object) List(k string) []any { v, _ := o.Get(k).([]any); return v }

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

// Keys are the keys of O in their order.
func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return slices.Clone(o.keys)
}

func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// MarshalJSON writes O in its key order.
func (o *Object) MarshalJSON() ([]byte, error) {
	return Dumps(o, -1, false), nil
}

// All gives the keys of O in their order, each with its value.
func (o *Object) All() iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		for _, k := range o.Keys() {
			if !yield(k, o.vals[k]) {
				return
			}
		}
	}
}

// Clone is a copy that shares no Object or list with V.
func Clone(v any) any {
	switch t := v.(type) {
	case *Object:
		if t == nil {
			return t
		}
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

// Dumps is Python's json.dumps(V, indent=INDENT, sort_keys=SORTED); INDENT below 0 is none. V is made of nil, bool,
// string, json.Number, int, int64, float64, []string, []any, *Object and maps of strings to any, string or int (their
// keys sorted); anything else, such as a struct, is taken as encoding/json writes it.
func Dumps(v any, indent int, sorted bool) []byte {
	var b bytes.Buffer
	dump(&b, v, indent, sorted, 0)
	return b.Bytes()
}

func dump(b *bytes.Buffer, v any, indent int, sorted bool, depth int) {
	line := func(d int) {
		if indent >= 0 {
			b.WriteByte('\n')
			for range indent * d {
				b.WriteByte(' ')
			}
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
		if strings.ContainsAny(string(t), ".eE") { // a float to Python, written as its repr
			f, _ := strconv.ParseFloat(string(t), 64)
			dump(b, f, indent, sorted, depth)
		} else {
			b.WriteString(string(t))
		}
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case uint64:
		b.WriteString(strconv.FormatUint(t, 10))
	case float64:
		s := Repr(t)
		b.WriteString(cmp.Or(nonFinite[s], s))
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
	case map[string]any:
		dump(b, sortedObject(t), indent, sorted, depth)
	case map[string]string:
		dump(b, sortedObject(t), indent, sorted, depth)
	case map[string]int:
		dump(b, sortedObject(t), indent, sorted, depth)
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
			keys = slices.Sorted(slices.Values(t.keys)) // by code point, as Python sorts: the order of UTF-8's bytes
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
		j, err := json.Marshal(v)
		if err == nil {
			v, err = Decode(j)
		}
		if err != nil {
			panic(fmt.Sprintf("a fault in hao: %T is no JSON value: %v", t, err))
		}
		dump(b, v, indent, sorted, depth)
	}
}

func sortedObject[V any](m map[string]V) *Object {
	o := New()
	for _, k := range slices.Sorted(maps.Keys(m)) {
		o.Set(k, m[k])
	}
	return o
}

// nonFinite are the floats json.dumps spells otherwise than repr.
var nonFinite = map[string]string{"nan": "NaN", "inf": "Infinity", "-inf": "-Infinity"}

var escapes = map[rune]string{'"': `\"`, '\\': `\\`, '\n': `\n`, '\r': `\r`, '\t': `\t`, '\b': `\b`, '\f': `\f`}

// dumpString writes S as Python does with ensure_ascii: everything but printable ASCII escaped.
func dumpString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			r = 0xdc00 + rune(s[i]) // a byte that is no UTF-8: Python holds it as a lone surrogate (surrogateescape)
		}
		i += n
		switch {
		case r >= ' ' && r <= '~' && r != '"' && r != '\\':
			b.WriteByte(byte(r))
		case escapes[r] != "":
			b.WriteString(escapes[r])
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(b, `\u%04x`, r)
		}
	}
	b.WriteByte('"')
}

// Repr is Python's repr of F: the shortest digits that read back as F, with an exponent below 1e-4 and from 1e16 on.
func Repr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	if exp, _ := strconv.Atoi(e[strings.IndexByte(e, 'e')+1:]); f != 0 && (exp < -4 || exp >= 16) {
		return e
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Equal compares two JSON values as Python compares them: objects without regard to key order, whole numbers exactly
// (addresses past 2^53 are never rounded), and other numbers by value.
func Equal(a, b any) bool {
	a, b = normalizeNumber(a), normalizeNumber(b)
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
		whole := func(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }
		if whole(x) && whole(y) {
			ix, ok1 := new(big.Int).SetString(string(x), 10)
			iy, ok2 := new(big.Int).SetString(string(y), 10)
			if ok1 && ok2 {
				return ix.Cmp(iy) == 0
			}
			return strings.TrimPrefix(string(x), "+") == strings.TrimPrefix(string(y), "+")
		}
		f, err1 := x.Float64()
		g, err2 := y.Float64()
		return err1 == nil && err2 == nil && f == g
	}
	return a == b
}

func normalizeNumber(v any) any {
	switch n := v.(type) {
	case int:
		return json.Number(strconv.Itoa(n))
	case int64:
		return json.Number(strconv.FormatInt(n, 10))
	case uint64:
		return json.Number(strconv.FormatUint(n, 10))
	}
	return v
}
