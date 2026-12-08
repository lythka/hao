// Package pyjson reads and writes JSON as hao's Python does: an object keeps the order of its keys, and the text written
// is json.dumps's, byte for byte. Overlay manifests, reports and the edit store are compared and hashed as bytes.
package pyjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Member is one key of an object with its value.
type Member struct {
	Key   string
	Value any
}

// Object is a JSON object with its keys in order. The other values are nil, bool, string, json.Number, int, int64,
// float64, []any and, for an object whose order does not matter, map[string]any (written with its keys sorted).
type Object []Member

// Get is the value of KEY, and whether it is there.
func (o Object) Get(key string) (any, bool) {
	for _, m := range o {
		if m.Key == key {
			return m.Value, true
		}
	}
	return nil, false
}

// Set gives KEY the value V: in its place when the key is there, as a dict does, else at the end.
func (o *Object) Set(key string, v any) {
	for i, m := range *o {
		if m.Key == key {
			(*o)[i].Value = v
			return
		}
	}
	*o = append(*o, Member{key, v})
}

// Has reports that KEY is there.
func (o Object) Has(key string) bool {
	_, ok := o.Get(key)
	return ok
}

// Keys are the keys in order.
func (o Object) Keys() []string {
	out := make([]string, len(o))
	for i, m := range o {
		out[i] = m.Key
	}
	return out
}

// Decode reads one JSON value: objects as Object, numbers as json.Number.
func Decode(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := value(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return v, nil
}

func value(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t := t.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := Object{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return nil, err
				}
				v, err := value(d)
				if err != nil {
					return nil, err
				}
				o.Set(k.(string), v)
			}
			_, err := d.Token()
			return o, err
		case '[':
			a := []any{}
			for d.More() {
				v, err := value(d)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			_, err := d.Token()
			return a, err
		}
		return nil, fmt.Errorf("unexpected %v", t)
	default:
		return t, nil
	}
}

// Style is how Encode lays the text out.
type Style struct {
	Indent  int  // json.dumps's indent; below 0 for one line
	Sort    bool // sort_keys
	Compact bool // separators (",", ":") on one line
}

// Encode is json.dumps(V) in STYLE, without a newline at its end.
func Encode(v any, s Style) ([]byte, error) {
	var b bytes.Buffer
	err := encode(&b, v, s, 0)
	return b.Bytes(), err
}

// Dumps is json.dumps(V, indent=1) followed by a newline, with sort_keys when SORT: how hao's files are written.
func Dumps(v any, sort bool) ([]byte, error) {
	b, err := Encode(v, Style{Indent: 1, Sort: sort})
	return append(b, '\n'), err
}

func encode(b *bytes.Buffer, v any, s Style, depth int) error {
	line := func(d int) {
		if s.Indent >= 0 && !s.Compact {
			b.WriteByte('\n')
			b.WriteString(strings.Repeat(" ", s.Indent*d))
		}
	}
	comma, colon := ",", ": "
	if s.Compact {
		colon = ":"
	} else if s.Indent < 0 {
		comma = ", "
	}
	object := func(o Object) error {
		if len(o) == 0 {
			b.WriteString("{}")
			return nil
		}
		if s.Sort {
			o = slices.Clone(o)
			slices.SortStableFunc(o, func(x, y Member) int { return comparePython(x.Key, y.Key) })
		}
		b.WriteByte('{')
		for i, m := range o {
			if i > 0 {
				b.WriteString(comma)
			}
			line(depth + 1)
			String(b, m.Key)
			b.WriteString(colon)
			if err := encode(b, m.Value, s, depth+1); err != nil {
				return err
			}
		}
		line(depth)
		b.WriteByte('}')
		return nil
	}
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case string:
		String(b, v)
	case int:
		b.WriteString(strconv.Itoa(v))
	case int64:
		b.WriteString(strconv.FormatInt(v, 10))
	case uint64:
		b.WriteString(strconv.FormatUint(v, 10))
	case float64:
		b.WriteString(Float(v))
	case json.Number:
		if strings.ContainsAny(string(v), ".eE") {
			f, err := v.Float64()
			if err != nil {
				return err
			}
			b.WriteString(Float(f))
		} else {
			b.WriteString(string(v))
		}
	case []string:
		a := make([]any, len(v))
		for i, x := range v {
			a[i] = x
		}
		return encode(b, a, s, depth)
	case []any:
		if len(v) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				b.WriteString(comma)
			}
			line(depth + 1)
			if err := encode(b, x, s, depth+1); err != nil {
				return err
			}
		}
		line(depth)
		b.WriteByte(']')
	case Object:
		return object(v)
	case map[string]any:
		o := make(Object, 0, len(v))
		for _, k := range slices.SortedFunc(maps.Keys(v), comparePython) {
			o = append(o, Member{k, v[k]})
		}
		return object(o)
	default:
		return fmt.Errorf("a value of type %T is not written as JSON", v)
	}
	return nil
}

// comparePython orders strings as Python does: by code point (Go's order by bytes is the same for valid UTF-8).
func comparePython(a, b string) int { return strings.Compare(a, b) }

// String writes S as json.dumps does with ensure_ascii.
func String(b *bytes.Buffer, s string) {
	const hex = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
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
		case r == utf8.RuneError && n == 1:
			// a byte that is no UTF-8: Python holds it as a lone surrogate (surrogateescape) and writes that
			u := 0xdc00 + rune(s[i])
			b.WriteString(`\u`)
			for shift := 12; shift >= 0; shift -= 4 {
				b.WriteByte(hex[u>>shift&15])
			}
		case r < 0x20 || r > 0x7e:
			units := []uint16{uint16(r)}
			if r > 0xffff {
				hi, lo := utf16.EncodeRune(r)
				units = []uint16{uint16(hi), uint16(lo)}
			}
			for _, u := range units {
				b.WriteString(`\u`)
				for shift := 12; shift >= 0; shift -= 4 {
					b.WriteByte(hex[u>>shift&15])
				}
			}
		default:
			b.WriteRune(r)
		}
		i += n
	}
	b.WriteByte('"')
}

// Float is Python's repr of F: the shortest digits that read back as F, with an exponent below 1e-4 and from 1e16 on.
func Float(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		if math.Signbit(f) {
			return "-0.0"
		}
		return "0.0"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±xx
	mant, exp, _ := strings.Cut(e, "e")
	x, _ := strconv.Atoi(exp)
	sign := ""
	if strings.HasPrefix(mant, "-") {
		sign, mant = "-", mant[1:]
	}
	digits := strings.Replace(mant, ".", "", 1)
	if x < -4 || x >= 16 {
		out := digits[:1]
		if len(digits) > 1 {
			out += "." + digits[1:]
		}
		return fmt.Sprintf("%s%se%+03d", sign, out, x)
	}
	if x < 0 {
		return sign + "0." + strings.Repeat("0", -x-1) + digits
	}
	if len(digits) <= x+1 {
		return sign + digits + strings.Repeat("0", x+1-len(digits)) + ".0"
	}
	return sign + digits[:x+1] + "." + digits[x+1:]
}
