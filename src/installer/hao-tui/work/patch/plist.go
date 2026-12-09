package patch

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// A property list as hao changes it: the order of a dictionary's keys is kept, and so is which values of a binary list
// are one object used twice, so that a list written back differs only where it was changed. The values are string,
// int64, uint64 (past int64), float64, bool, []byte, time.Time, *PlistUID, *PlistArray and *PlistDict.

// PlistDict is a dictionary in the order of its keys.
type PlistDict struct {
	Keys   []string
	Values []any
}

// PlistArray is an array.
type PlistArray struct{ Items []any }

// PlistUID is a binary list's UID value.
type PlistUID struct{ Value uint64 }

// Get is the value of KEY.
func (d *PlistDict) Get(key string) (any, bool) {
	if i := slices.Index(d.Keys, key); i >= 0 {
		return d.Values[i], true
	}
	return nil, false
}

// Set puts VALUE at KEY: in place where the key is there, at the end where it is new.
func (d *PlistDict) Set(key string, value any) {
	if i := slices.Index(d.Keys, key); i >= 0 {
		d.Values[i] = value
		return
	}
	d.Keys, d.Values = append(d.Keys, key), append(d.Values, value)
}

const plistDepth = 256 // more nesting than this is refused, in both forms

var epoch2001 = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

// ReadPlist reads an XML or a binary property list; BINARY says which it was.
func ReadPlist(data []byte) (root any, binary bool, err error) {
	if bytes.HasPrefix(data, []byte("bplist00")) {
		root, err = readBinaryPlist(data)
		return root, true, err
	}
	root, err = readXMLPlist(data)
	return root, false, err
}

// WritePlist writes ROOT as Python's plistlib does with sort_keys off, so a list hao's tools made before is made the
// same again.
func WritePlist(root any, binary bool) ([]byte, error) {
	if binary {
		return writeBinaryPlist(root)
	}
	var b bytes.Buffer
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n" +
		"<plist version=\"1.0\">\n")
	if err := writeXMLValue(&b, root, 0); err != nil {
		return nil, err
	}
	b.WriteString("</plist>\n")
	return b.Bytes(), nil
}

func readXMLPlist(data []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	type frame struct {
		dict  *PlistDict
		array *PlistArray
		key   *string
	}
	var (
		stack []frame
		root  any
		have  bool
		text  strings.Builder
		open  []string
	)
	put := func(v any) error {
		if len(stack) == 0 {
			if have {
				return errors.New("more than one value at the top")
			}
			root, have = v, true
			return nil
		}
		top := &stack[len(stack)-1]
		if top.array != nil {
			top.array.Items = append(top.array.Items, v)
			return nil
		}
		if top.key == nil {
			return errors.New("a value without a key in a dictionary")
		}
		top.dict.Set(*top.key, v)
		top.key = nil
		return nil
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("not a property list: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			open = append(open, name)
			text.Reset()
			if len(open) > plistDepth {
				return nil, errors.New("a property list nested too deeply")
			}
			switch name {
			case "plist":
				if len(open) != 1 {
					return nil, errors.New("plist inside a property list")
				}
			case "dict":
				stack = append(stack, frame{dict: &PlistDict{}})
			case "array":
				stack = append(stack, frame{array: &PlistArray{}})
			case "key", "string", "integer", "real", "data", "date", "true", "false":
			default:
				return nil, fmt.Errorf("unknown element %.20q", name)
			}
			if len(open) == 1 && name != "plist" {
				return nil, errors.New("not a property list")
			}
		case xml.CharData:
			text.Write(t)
		case xml.EndElement:
			name, s := t.Name.Local, text.String()
			open = open[:len(open)-1]
			text.Reset()
			var v any
			switch name {
			case "plist":
				continue
			case "key":
				if len(stack) == 0 || stack[len(stack)-1].dict == nil || stack[len(stack)-1].key != nil {
					return nil, errors.New("a key where none can be")
				}
				stack[len(stack)-1].key = &s
				continue
			case "dict":
				top := stack[len(stack)-1]
				if top.dict == nil || top.key != nil {
					return nil, errors.New("a key without a value")
				}
				stack, v = stack[:len(stack)-1], top.dict
			case "array":
				top := stack[len(stack)-1]
				if top.array == nil {
					return nil, errors.New("an array that ends a dictionary")
				}
				stack, v = stack[:len(stack)-1], top.array
			case "string":
				v = s
			case "true":
				v = true
			case "false":
				v = false
			case "integer":
				if v, err = parsePlistInt(strings.TrimSpace(s)); err != nil {
					return nil, err
				}
			case "real":
				f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
				if err != nil {
					return nil, fmt.Errorf("not a real number: %.40q", s)
				}
				v = f
			case "data":
				raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
				if err != nil {
					return nil, errors.New("data that is not base64")
				}
				v = raw
			case "date":
				d, err := time.Parse("2006-01-02T15:04:05Z", strings.TrimSpace(s))
				if err != nil {
					return nil, fmt.Errorf("not a date: %.40q", s)
				}
				v = d
			}
			if err := put(v); err != nil {
				return nil, err
			}
		}
	}
	if !have || len(stack) != 0 {
		return nil, errors.New("not a whole property list")
	}
	return root, nil
}

func parsePlistInt(s string) (any, error) {
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		u, err := strconv.ParseUint(s[2:], 16, 64)
		if err != nil {
			return nil, fmt.Errorf("not a whole number: %.40q", s)
		}
		if u <= math.MaxInt64 {
			return int64(u), nil
		}
		return u, nil
	}
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	u, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("not a whole number hao can keep: %.40q", s)
	}
	return u, nil
}

var plistEscape = strings.NewReplacer("\r\n", "\n", "\r", "\n", "&", "&amp;", "<", "&lt;", ">", "&gt;")

func plistText(s string) (string, error) {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' && r != '\n' && r != '\r' }) {
		return "", fmt.Errorf("%.40q cannot be in a property list", s)
	}
	return plistEscape.Replace(s), nil
}

func writeXMLValue(b *bytes.Buffer, v any, depth int) error {
	if depth > plistDepth {
		return errors.New("a property list nested too deeply")
	}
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
	case int:
		line("<integer>" + strconv.Itoa(v) + "</integer>")
	case int64:
		line("<integer>" + strconv.FormatInt(v, 10) + "</integer>")
	case uint64:
		line("<integer>" + strconv.FormatUint(v, 10) + "</integer>")
	case float64:
		line("<real>" + pyjson.Repr(v) + "</real>")
	case time.Time:
		line("<date>" + v.UTC().Format("2006-01-02T15:04:05Z") + "</date>")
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
			if err := writeXMLValue(b, x, depth+1); err != nil {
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
			if err := writeXMLValue(b, v[k], depth+1); err != nil {
				return err
			}
		}
		line("</dict>")
	case *PlistArray:
		if len(v.Items) == 0 {
			line("<array/>")
			return nil
		}
		line("<array>")
		for _, x := range v.Items {
			if err := writeXMLValue(b, x, depth+1); err != nil {
				return err
			}
		}
		line("</array>")
	case *PlistDict:
		if len(v.Keys) == 0 {
			line("<dict/>")
			return nil
		}
		line("<dict>")
		for i, k := range v.Keys {
			s, err := plistText(k)
			if err != nil {
				return err
			}
			b.WriteString(in + "\t<key>" + s + "</key>\n")
			if err := writeXMLValue(b, v.Values[i], depth+1); err != nil {
				return err
			}
		}
		line("</dict>")
	default:
		return fmt.Errorf("a value of type %T cannot be in an XML property list", v)
	}
	return nil
}

// readBinaryPlist reads the bplist00 form. Every offset, count and reference is held against the file before use; an
// object is read once and used again where it is referred to again, which also ends any loop.
func readBinaryPlist(data []byte) (any, error) {
	bad := errors.New("a binary property list that is damaged")
	if len(data) < 8+32 {
		return nil, bad
	}
	tr := data[len(data)-32:]
	offSize, refSize := int(tr[6]), int(tr[7])
	count, top, table := binary.BigEndian.Uint64(tr[8:]), binary.BigEndian.Uint64(tr[16:]), binary.BigEndian.Uint64(tr[24:])
	body := uint64(len(data) - 32)
	okSize := func(n int) bool { return n == 1 || n == 2 || n == 4 || n == 8 }
	if !okSize(offSize) || !okSize(refSize) || table < 8 || table > body || count == 0 || count > (body-table)/uint64(offSize) || top >= count {
		return nil, bad
	}
	num := func(b []byte) uint64 {
		var x uint64
		for _, c := range b {
			x = x<<8 | uint64(c)
		}
		return x
	}
	objects := make([]any, count) // at most one for each byte of the offset table
	state := make([]uint8, count) // 0 not read, 1 being read, 2 read
	var read func(ref uint64, depth int) (any, error)
	// size reads the length of the object at POS (after its marker byte) and gives where its content begins.
	size := func(pos uint64, low byte) (uint64, uint64, error) {
		if low != 0xf {
			return uint64(low), pos, nil
		}
		if pos >= table || data[pos]&0xf0 != 0x10 {
			return 0, 0, bad
		}
		n := uint64(1) << (data[pos] & 0xf)
		if n > 8 || pos+1+n > table {
			return 0, 0, bad
		}
		return num(data[pos+1 : pos+1+n]), pos + 1 + n, nil
	}
	read = func(ref uint64, depth int) (any, error) {
		if ref >= count || depth > plistDepth {
			return nil, bad
		}
		if state[ref] == 2 {
			return objects[ref], nil
		}
		if state[ref] == 1 {
			return nil, errors.New("a binary property list that holds itself")
		}
		state[ref] = 1
		pos := num(data[table+ref*uint64(offSize):][:offSize])
		if pos < 8 || pos >= table {
			return nil, bad
		}
		marker := data[pos]
		high, low := marker&0xf0, marker&0x0f
		pos++
		left := table - pos
		var v any
		switch {
		case marker == 0x08:
			v = false
		case marker == 0x09:
			v = true
		case high == 0x10:
			n := uint64(1) << low
			if low > 4 || n > left {
				return nil, bad
			}
			raw := data[pos : pos+n]
			switch {
			case n == 16:
				if num(raw[:8]) != 0 {
					return nil, errors.New("a whole number too large for hao to keep")
				}
				v = num(raw[8:])
				if v.(uint64) <= math.MaxInt64 {
					v = int64(v.(uint64))
				}
			case n == 8:
				v = int64(num(raw))
			default:
				v = int64(num(raw))
			}
		case marker == 0x22:
			if left < 4 {
				return nil, bad
			}
			v = float64(math.Float32frombits(uint32(num(data[pos : pos+4]))))
		case marker == 0x23:
			if left < 8 {
				return nil, bad
			}
			v = math.Float64frombits(num(data[pos : pos+8]))
		case marker == 0x33:
			if left < 8 {
				return nil, bad
			}
			secs := math.Float64frombits(num(data[pos : pos+8]))
			if math.IsNaN(secs) || math.Abs(secs) > 1e11 {
				return nil, errors.New("a date hao cannot keep")
			}
			v = epoch2001.Add(time.Duration(math.Round(secs*1e6)) * time.Microsecond)
		case high == 0x40, high == 0x50, high == 0x60:
			n, at, err := size(pos, low)
			if err != nil {
				return nil, err
			}
			if high == 0x60 {
				if n > (table-at)/2 {
					return nil, bad
				}
				n *= 2
			}
			if n > table-at {
				return nil, bad
			}
			raw := data[at : at+n]
			switch high {
			case 0x40:
				v = slices.Clone(raw)
			case 0x50:
				for _, c := range raw {
					if c >= 0x80 {
						return nil, errors.New("a text that is not ASCII where it says so")
					}
				}
				v = string(raw)
			default:
				u := make([]uint16, len(raw)/2)
				for i := range u {
					u[i] = binary.BigEndian.Uint16(raw[2*i:])
				}
				v = string(utf16.Decode(u))
			}
		case high == 0x80:
			n := uint64(low) + 1
			if n > 8 || n > left {
				return nil, bad
			}
			v = &PlistUID{Value: num(data[pos : pos+n])}
		case high == 0xa0:
			n, at, err := size(pos, low)
			if err != nil || n > (table-at)/uint64(refSize) {
				return nil, bad
			}
			a := &PlistArray{Items: make([]any, n)}
			for i := range a.Items {
				if a.Items[i], err = read(num(data[at+uint64(i*refSize):][:refSize]), depth+1); err != nil {
					return nil, err
				}
			}
			v = a
		case high == 0xd0:
			n, at, err := size(pos, low)
			if err != nil || n > (table-at)/uint64(2*refSize) {
				return nil, bad
			}
			d := &PlistDict{}
			for i := uint64(0); i < n; i++ {
				k, err := read(num(data[at+i*uint64(refSize):][:refSize]), depth+1)
				if err != nil {
					return nil, err
				}
				key, is := k.(string)
				if !is {
					return nil, errors.New("a dictionary key that is not text")
				}
				val, err := read(num(data[at+(n+i)*uint64(refSize):][:refSize]), depth+1)
				if err != nil {
					return nil, err
				}
				d.Set(key, val)
			}
			v = d
		default:
			return nil, fmt.Errorf("a binary property list with an object of type %#x", marker)
		}
		objects[ref], state[ref] = v, 2
		return v, nil
	}
	return read(top, 0)
}

// writeBinaryPlist writes the bplist00 form as Python's plistlib does: objects in the order they are first met, equal
// simple values once.
func writeBinaryPlist(root any) ([]byte, error) {
	type scalar struct {
		kind byte
		s    string
		n    uint64
	}
	var (
		list    []any
		scalars = map[scalar]int{}
		ids     = map[any]int{}
	)
	keyOf := func(v any) (scalar, bool) {
		switch v := v.(type) {
		case string:
			return scalar{'s', v, 0}, true
		case bool:
			if v {
				return scalar{'b', "", 1}, true
			}
			return scalar{'b', "", 0}, true
		case int64:
			return scalar{'i', "", uint64(v)}, true
		case uint64:
			return scalar{'u', "", v}, true
		case float64:
			if v == 0 {
				v = 0 // minus zero is the same key
			}
			return scalar{'f', "", math.Float64bits(v)}, !math.IsNaN(v)
		case []byte:
			return scalar{'d', string(v), 0}, true
		case time.Time:
			return scalar{'t', "", uint64(v.UnixMicro())}, true
		}
		return scalar{}, false
	}
	refOf := func(v any) int {
		if k, ok := keyOf(v); ok {
			return scalars[k]
		}
		return ids[v]
	}
	var flatten func(v any, depth int) error
	flatten = func(v any, depth int) error {
		if depth > plistDepth {
			return errors.New("a property list nested too deeply")
		}
		if k, ok := keyOf(v); ok {
			if _, seen := scalars[k]; seen {
				return nil
			}
			scalars[k] = len(list)
		} else {
			switch v.(type) {
			case *PlistDict, *PlistArray, *PlistUID:
			case float64:
				return errors.New("a real number that is not a number cannot be written")
			default:
				return fmt.Errorf("a value of type %T cannot be in a property list", v)
			}
			if _, seen := ids[v]; seen {
				return nil
			}
			ids[v] = len(list)
		}
		list = append(list, v)
		switch v := v.(type) {
		case *PlistDict:
			for _, k := range v.Keys {
				if err := flatten(k, depth+1); err != nil {
					return err
				}
			}
			for _, x := range v.Values {
				if err := flatten(x, depth+1); err != nil {
					return err
				}
			}
		case *PlistArray:
			for _, x := range v.Items {
				if err := flatten(x, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := flatten(root, 0); err != nil {
		return nil, err
	}
	width := func(n int) int {
		switch {
		case n < 1<<8:
			return 1
		case n < 1<<16:
			return 2
		case n < 1<<32:
			return 4
		}
		return 8
	}
	refSize := width(len(list))
	var b bytes.Buffer
	b.WriteString("bplist00")
	be := func(x uint64, n int) {
		var raw [8]byte
		binary.BigEndian.PutUint64(raw[:], x)
		b.Write(raw[8-n:])
	}
	sized := func(token byte, n int) {
		switch {
		case n < 15:
			b.WriteByte(token | byte(n))
		case n < 1<<8:
			b.Write([]byte{token | 0xf, 0x10})
			be(uint64(n), 1)
		case n < 1<<16:
			b.Write([]byte{token | 0xf, 0x11})
			be(uint64(n), 2)
		case n < 1<<32:
			b.Write([]byte{token | 0xf, 0x12})
			be(uint64(n), 4)
		default:
			b.Write([]byte{token | 0xf, 0x13})
			be(uint64(n), 8)
		}
	}
	offsets := make([]int, len(list))
	for i, v := range list {
		offsets[i] = b.Len()
		switch v := v.(type) {
		case bool:
			if v {
				b.WriteByte(0x09)
			} else {
				b.WriteByte(0x08)
			}
		case int64:
			switch {
			case v < 0:
				b.WriteByte(0x13)
				be(uint64(v), 8)
			case v < 1<<8:
				b.WriteByte(0x10)
				be(uint64(v), 1)
			case v < 1<<16:
				b.WriteByte(0x11)
				be(uint64(v), 2)
			case v < 1<<32:
				b.WriteByte(0x12)
				be(uint64(v), 4)
			default:
				b.WriteByte(0x13)
				be(uint64(v), 8)
			}
		case uint64:
			b.WriteByte(0x14)
			be(0, 8)
			be(v, 8)
		case float64:
			b.WriteByte(0x23)
			be(math.Float64bits(v), 8)
		case time.Time:
			b.WriteByte(0x33)
			be(math.Float64bits(float64(v.Sub(epoch2001).Microseconds())/1e6), 8)
		case []byte:
			sized(0x40, len(v))
			b.Write(v)
		case string:
			if !utf8.ValidString(v) {
				return nil, fmt.Errorf("%.40q cannot be in a property list", v)
			}
			if strings.IndexFunc(v, func(r rune) bool { return r >= 0x80 }) < 0 {
				sized(0x50, len(v))
				b.WriteString(v)
			} else {
				u := utf16.Encode([]rune(v))
				sized(0x60, len(u))
				for _, c := range u {
					be(uint64(c), 2)
				}
			}
		case *PlistUID:
			n := 8
			switch {
			case v.Value < 1<<8:
				n = 1
			case v.Value < 1<<16:
				n = 2
			case v.Value < 1<<32:
				n = 4
			}
			b.WriteByte(0x80 | byte(n-1))
			be(v.Value, n)
		case *PlistArray:
			sized(0xa0, len(v.Items))
			for _, x := range v.Items {
				be(uint64(refOf(x)), refSize)
			}
		case *PlistDict:
			sized(0xd0, len(v.Keys))
			for _, k := range v.Keys {
				be(uint64(refOf(k)), refSize)
			}
			for _, x := range v.Values {
				be(uint64(refOf(x)), refSize)
			}
		}
	}
	table := b.Len()
	offSize := width(table)
	for _, o := range offsets {
		be(uint64(o), offSize)
	}
	b.Write([]byte{0, 0, 0, 0, 0, 0, byte(offSize), byte(refSize)})
	be(uint64(len(list)), 8)
	be(0, 8)
	be(uint64(table), 8)
	return b.Bytes(), nil
}
