package oclp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf16"
)

// pythonJSON writes the JSON text SRC as Python's json.dumps(json.loads(SRC), indent=2) does, and a newline: the form the
// row's sha256 pins install-map.json in. Go's encoding/json sorts a map's keys and leaves letters outside ASCII as they
// are; the map's order is the order its files are installed in.
func pythonJSON(src []byte) ([]byte, error) {
	d := json.NewDecoder(bytes.NewReader(src))
	d.UseNumber()
	var b bytes.Buffer
	if err := pythonValue(d, &b, 0); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// whole is a number Python reads and writes unchanged. Any other would need Python's own way of writing fractions.
var whole = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

func pythonValue(d *json.Decoder, b *bytes.Buffer, depth int) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	in := strings.Repeat("  ", depth+1)
	switch t := t.(type) {
	case json.Delim:
		closing, n, seen := "}", 0, map[string]bool{}
		if t == '[' {
			closing = "]"
		}
		for ; d.More(); n++ {
			b.WriteString(map[bool]string{true: string(t) + "\n", false: ",\n"}[n == 0] + in)
			if t == '{' {
				k, err := d.Token()
				if err != nil {
					return err
				}
				key, _ := k.(string)
				if seen[key] {
					return fmt.Errorf("the name %q is there twice", key) // Python keeps the last; nobody means that
				}
				seen[key] = true
				pythonString(b, key)
				b.WriteString(": ")
			}
			if err := pythonValue(d, b, depth+1); err != nil {
				return err
			}
		}
		if _, err := d.Token(); err != nil {
			return err
		}
		if n == 0 {
			b.WriteString(string(t) + closing)
		} else {
			b.WriteString("\n" + in[2:] + closing)
		}
	case string:
		pythonString(b, t)
	case json.Number:
		if !whole.MatchString(t.String()) {
			return fmt.Errorf("the number %s is not written", t)
		}
		b.WriteString(t.String())
	case bool:
		fmt.Fprint(b, t)
	case nil:
		b.WriteString("null")
	}
	return nil
}

var pythonEscapes = map[rune]string{'"': `\"`, '\\': `\\`, '\n': `\n`, '\r': `\r`, '\t': `\t`, '\b': `\b`, '\f': `\f`}

// pythonString writes S as json.dumps does with ensure_ascii: everything but printable ASCII as \uXXXX.
func pythonString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch e, ok := pythonEscapes[r]; {
		case ok:
			b.WriteString(e)
		case r >= ' ' && r <= '~':
			b.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(b, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(b, `\u%04x`, r)
		}
	}
	b.WriteByte('"')
}
