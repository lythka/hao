package write

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// encodePlist writes V as an XML property list in the form Python's plistlib has, byte for byte. OpenCore reads its
// config with its own small XML reader, and this form is the one that has started Macs; the plist library writes
// <string/>, <data/> and &#34; instead.
func encodePlist(v any) ([]byte, error) {
	p := &plistWriter{}
	p.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n" +
		`<plist version="1.0">` + "\n")
	if err := p.value(v, 0); err != nil {
		return nil, err
	}
	p.WriteString("</plist>\n")
	return p.Bytes(), nil
}

type plistWriter struct{ bytes.Buffer }

var plistText = strings.NewReplacer("\r\n", "\n", "\r", "\n", "&", "&amp;", "<", "&lt;", ">", "&gt;")

func (p *plistWriter) line(depth int, text string) {
	p.WriteString(strings.Repeat("\t", depth) + text + "\n")
}

func (p *plistWriter) value(v any, depth int) error {
	number := func(s string) { p.line(depth, "<integer>"+s+"</integer>") }
	switch v := v.(type) {
	case string:
		if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' && r != '\r' }) {
			return fmt.Errorf("a property list cannot hold %q", v)
		}
		p.line(depth, "<string>"+plistText.Replace(v)+"</string>")
	case bool:
		p.line(depth, "<"+strconv.FormatBool(v)+"/>")
	case int:
		number(strconv.Itoa(v))
	case int64:
		number(strconv.FormatInt(v, 10))
	case uint64:
		number(strconv.FormatUint(v, 10))
	case time.Time:
		p.line(depth, "<date>"+v.UTC().Format("2006-01-02T15:04:05Z")+"</date>")
	case []byte:
		p.line(depth, "<data>")
		text := base64.StdEncoding.EncodeToString(v)
		for width := max(16, 76-8*depth) / 4 * 4; text != ""; {
			n := min(width, len(text))
			p.line(depth, text[:n])
			text = text[n:]
		}
		p.line(depth, "</data>")
	case []any:
		if len(v) == 0 {
			p.line(depth, "<array/>")
			return nil
		}
		p.line(depth, "<array>")
		for _, x := range v {
			if err := p.value(x, depth+1); err != nil {
				return err
			}
		}
		p.line(depth, "</array>")
	case map[string]any:
		if len(v) == 0 {
			p.line(depth, "<dict/>")
			return nil
		}
		p.line(depth, "<dict>")
		for _, k := range slices.Sorted(maps.Keys(v)) {
			p.line(depth+1, "<key>"+plistText.Replace(k)+"</key>")
			if err := p.value(v[k], depth+1); err != nil {
				return err
			}
		}
		p.line(depth, "</dict>")
	default:
		return fmt.Errorf("a property list with %T is not written", v)
	}
	return nil
}
