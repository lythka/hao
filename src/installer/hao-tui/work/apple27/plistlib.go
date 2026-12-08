package apple27

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// plistlib writes V as Python's plistlib does. The row golden_gate_userspace pins identity.plist in that form; howett.net's
// XML differs from it (data on one line, quotes escaped).
func plistlib(v any) ([]byte, error) {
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
		return "", fmt.Errorf("%q cannot be in a property list", s)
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
		return fmt.Errorf("a property list value of type %T is not written", v)
	}
	return nil
}
