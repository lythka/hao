package codesig

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/patch"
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
	return patch.WritePlist(v, false)
}
