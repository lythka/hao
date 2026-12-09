package codesig

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// ReadPlist reads an XML property list as Python's plistlib reads one: a dictionary is a map[string]any, an array a
// []any, and the leaves are string, bool, int64 or uint64, float64 and []byte. A date, a binary property list and an
// encoding other than UTF-8 are errors here (plistlib reads them; no entitlements or constraint of macOS has one).
func ReadPlist(data []byte) (any, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []any // open dictionaries (map[string]any) and arrays (*[]any)
	var root any
	var key *string
	var text strings.Builder
	have, closed := false, false
	add := func(v any) error {
		switch {
		case key != nil:
			m, ok := stack[len(stack)-1].(map[string]any)
			if !ok {
				return errors.New("unexpected element")
			}
			m[*key], key = v, nil
		case len(stack) == 0:
			root, have = v, true
		default:
			a, ok := stack[len(stack)-1].(*[]any)
			if !ok {
				return errors.New("unexpected element")
			}
			*a = append(*a, v)
		}
		return nil
	}
	depth := 0
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if closed {
				return nil, errors.New("junk after document element")
			}
			depth++
			text.Reset()
			switch t.Name.Local {
			case "dict":
				m := map[string]any{}
				if err := add(m); err != nil {
					return nil, err
				}
				stack = append(stack, m)
			case "array":
				a := &[]any{}
				if err := add(a); err != nil {
					return nil, err
				}
				stack = append(stack, a)
			}
		case xml.EndElement:
			depth--
			if depth == 0 {
				closed = true
			}
			s := text.String()
			text.Reset()
			var v any
			switch t.Name.Local {
			case "dict":
				if key != nil {
					return nil, fmt.Errorf("missing value for key '%s'", *key)
				}
				if len(stack) == 0 {
					return nil, errors.New("unexpected element")
				}
				stack = stack[:len(stack)-1]
				continue
			case "array":
				stack = stack[:len(stack)-1]
				continue
			case "key":
				if key != nil || len(stack) == 0 {
					return nil, errors.New("unexpected key")
				}
				if _, ok := stack[len(stack)-1].(map[string]any); !ok {
					return nil, errors.New("unexpected key")
				}
				key = &s
				continue
			case "true":
				v = true
			case "false":
				v = false
			case "string":
				v = s
			case "integer":
				n := strings.TrimSpace(s)
				if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
					u, err := strconv.ParseUint(n[2:], 16, 64)
					if err != nil {
						return nil, fmt.Errorf("integer %q", s)
					}
					v = u
					if u <= math.MaxInt64 {
						v = int64(u)
					}
				} else if i, err := strconv.ParseInt(n, 10, 64); err == nil {
					v = i
				} else if u, err := strconv.ParseUint(strings.TrimPrefix(n, "+"), 10, 64); err == nil {
					v = u
				} else {
					return nil, fmt.Errorf("integer %q", s)
				}
			case "real":
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return nil, fmt.Errorf("real %q", s)
				}
				v = f
			case "data":
				b, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
				if err != nil {
					return nil, err
				}
				v = b
			case "date":
				return nil, errors.New("a date is not read")
			default:
				continue
			}
			if err := add(v); err != nil {
				return nil, err
			}
		case xml.CharData:
			if closed && len(bytes.TrimSpace(t)) != 0 {
				return nil, errors.New("junk after document element")
			}
			text.Write(t)
		}
	}
	if depth != 0 || len(stack) != 0 {
		return nil, errors.New("unclosed element")
	}
	if !have {
		return nil, errors.New("no value in the property list")
	}
	return plain(root), nil
}

// plain gives V with the arrays that were filled through a pointer as plain arrays.
func plain(v any) any {
	switch t := v.(type) {
	case *[]any:
		for i, x := range *t {
			(*t)[i] = plain(x)
		}
		return *t
	case map[string]any:
		for k, x := range t {
			t[k] = plain(x)
		}
	}
	return v
}

// WritePlist writes V as Python's plistlib.dump does (XML, keys sorted).
func WritePlist(v any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
`)
	if err := plistValue(&b, v, 0); err != nil {
		return nil, err
	}
	b.WriteString("</plist>\n")
	return b.Bytes(), nil
}

var plistEscape = strings.NewReplacer("\r\n", "\n", "\r", "\n", "&", "&amp;", "<", "&lt;", ">", "&gt;")

func plistText(s string) (string, error) {
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' && r != '\r' }) {
		return "", errors.New("strings can't contain control characters; use bytes instead")
	}
	return plistEscape.Replace(s), nil
}

func plistValue(b *bytes.Buffer, v any, depth int) error {
	in := strings.Repeat("\t", depth)
	line := func(s string) { b.WriteString(in + s + "\n") }
	switch v := v.(type) {
	case string:
		s, err := plistText(v)
		if err != nil {
			return err
		}
		line("<string>" + s + "</string>")
	case bool:
		line("<" + strconv.FormatBool(v) + "/>")
	case uint64:
		line("<integer>" + strconv.FormatUint(v, 10) + "</integer>")
	case int64:
		line("<integer>" + strconv.FormatInt(v, 10) + "</integer>")
	case float64:
		line("<real>" + PyFloat(v) + "</real>")
	case []byte:
		line("<data>")
		width := max(16, 76-8*depth) / 4 * 3 // a tab counts as 8
		for piece := range slices.Chunk(v, width) {
			line(base64.StdEncoding.EncodeToString(piece))
		}
		line("</data>")
	case []any:
		if len(v) == 0 {
			line("<array/>")
			return nil
		}
		line("<array>")
		for _, x := range v {
			if err := plistValue(b, x, depth+1); err != nil {
				return err
			}
		}
		line("</array>")
	case map[string]any:
		if len(v) == 0 {
			line("<dict/>")
			return nil
		}
		line("<dict>")
		for _, k := range slices.Sorted(maps.Keys(v)) {
			s, err := plistText(k)
			if err != nil {
				return err
			}
			b.WriteString(in + "\t<key>" + s + "</key>\n")
			if err := plistValue(b, v[k], depth+1); err != nil {
				return err
			}
		}
		line("</dict>")
	default:
		return fmt.Errorf("unsupported type: %T", v)
	}
	return nil
}

// PyFloat writes F as Python's repr does.
func PyFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exp, _ := strings.Cut(s, "e")
	e, _ := strconv.Atoi(exp)
	if e >= -4 && e < 16 {
		s = strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s
	}
	sign := "+"
	if e < 0 {
		sign, e = "-", -e
	}
	return fmt.Sprintf("%se%s%02d", mant, sign, e)
}
