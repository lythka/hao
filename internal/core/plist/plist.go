// Package plist decodes and encodes Apple XML property lists and provides typed dictionary lookups.
package plist

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Plist is a decoded XML property list value: map[string]any, []any, string, int64, float64, bool or []byte.
type Plist = any

// Decode reads the XML property lists diskutil, hdiutil and ioreg print with -plist.
func Decode(data []byte) (Plist, error) {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, fmt.Errorf("plist: %w", err)
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local != "plist" {
			return plistValue(d, se)
		}
	}
}

func plistValue(d *xml.Decoder, se xml.StartElement) (Plist, error) {
	switch se.Name.Local {
	case "dict":
		m := map[string]any{}
		var key string
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				if t.Name.Local == "key" {
					if key, err = text(d); err != nil {
						return nil, err
					}
					continue
				}
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				m[key] = v
			case xml.EndElement:
				return m, nil
			}
		}
	case "array":
		var a []any
		for {
			tok, err := d.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.StartElement:
				v, err := plistValue(d, t)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			case xml.EndElement:
				return a, nil
			}
		}
	case "true", "false":
		if err := d.Skip(); err != nil {
			return nil, err
		}
		return se.Name.Local == "true", nil
	}
	s, err := text(d)
	if err != nil {
		return nil, err
	}
	switch se.Name.Local {
	case "string", "date":
		return s, nil
	case "integer":
		return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	case "real":
		return strconv.ParseFloat(strings.TrimSpace(s), 64)
	case "data":
		return base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	}
	return nil, fmt.Errorf("plist: unknown element <%s>", se.Name.Local)
}

// text reads character data up to the end of the current element.
func text(d *xml.Decoder) (string, error) {
	var b strings.Builder
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return "", io.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			b.Write(t)
		case xml.EndElement:
			return b.String(), nil
		}
	}
}

// Dict is a plist dictionary with typed lookups that treat a missing or mistyped key as its zero value.
type Dict map[string]any

// AsDict returns v as a Dict, or an empty one.
func AsDict(v any) Dict {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return Dict{}
}

func (d Dict) Str(k string) string {
	s, _ := d[k].(string)
	return s
}

func (d Dict) Int(k string) int64 {
	switch v := d[k].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

func (d Dict) Bool(k string) bool {
	b, _ := d[k].(bool)
	return b
}

func (d Dict) List(k string) []any {
	a, _ := d[k].([]any)
	return a
}

// Encode writes v as an XML plist; tests use it to build diskutil answers.
func Encode(v any) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<plist version="1.0">`)
	encodeValue(&b, v)
	b.WriteString("</plist>\n")
	return []byte(b.String())
}

func encodeValue(b *strings.Builder, v any) {
	switch t := v.(type) {
	case map[string]any:
		b.WriteString("<dict>")
		for k, x := range t {
			b.WriteString("<key>")
			xml.EscapeText(b, []byte(k))
			b.WriteString("</key>")
			encodeValue(b, x)
		}
		b.WriteString("</dict>")
	case Dict:
		encodeValue(b, map[string]any(t))
	case []any:
		b.WriteString("<array>")
		for _, x := range t {
			encodeValue(b, x)
		}
		b.WriteString("</array>")
	case []string:
		b.WriteString("<array>")
		for _, x := range t {
			encodeValue(b, x)
		}
		b.WriteString("</array>")
	case string:
		b.WriteString("<string>")
		xml.EscapeText(b, []byte(t))
		b.WriteString("</string>")
	case bool:
		if t {
			b.WriteString("<true/>")
		} else {
			b.WriteString("<false/>")
		}
	case int:
		fmt.Fprintf(b, "<integer>%d</integer>", t)
	case int64:
		fmt.Fprintf(b, "<integer>%d</integer>", t)
	case float64:
		fmt.Fprintf(b, "<real>%g</real>", t)
	case []byte:
		fmt.Fprintf(b, "<data>%s</data>", base64.StdEncoding.EncodeToString(t))
	}
}
