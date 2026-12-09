package patch

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The changes of a doc patch: a JSON list, each change an object with "do" and what that change takes.
//
//	plist.set            key (path of dictionary keys and array indexes), value. The place must be there but for the
//	                     last dictionary key, which may be new.
//	opencore.set         the same, and dictionaries on the way that are not there are made.
//	text.insert          after (text that is there once), text, unless_present
//	opencore.kernel-add  bundles and entry: each bundle gets ENTRY with its BundlePath, in place of any entry it had,
//	                     at the end or behind the entry of AFTER. Or bundles and enabled: the entries of those
//	                     bundles are switched; with if_present a bundle without an entry is passed over.
//	opencore.kernel-patch entry: put at the end of Kernel.Patch in place of any entry with its Comment.
//
// A value is JSON, with {"$data": BASE64}, {"$date": "2026-01-02T03:04:05Z"}, {"$real": NUMBER} and {"$uint": "DIGITS"}
// for what JSON cannot say. A number without a fraction is a whole number. Every change names the reason it belongs to
// by its index ("group").

// Change is one change of a doc patch.
type Change struct {
	Do    string `json:"do"`
	Group int    `json:"group"`

	Key   []any           `json:"key,omitempty"` // strings and whole numbers
	Value json.RawMessage `json:"value,omitempty"`

	After         string `json:"after,omitempty"`
	Text          string `json:"text,omitempty"`
	UnlessPresent string `json:"unless_present,omitempty"`

	Bundles   []string        `json:"bundles,omitempty"`
	Entry     json.RawMessage `json:"entry,omitempty"`
	Enabled   *bool           `json:"enabled,omitempty"`
	IfPresent bool            `json:"if_present,omitempty"`
}

// MaxChanges is the most changes one doc patch may hold.
const MaxChanges = 1 << 14

func parseChanges(raw []byte) ([]Change, error) {
	if len(raw) > MaxDoc {
		return nil, errors.New("its changes are too many bytes")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var list []Change
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("its changes are not understood: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows its changes")
	}
	if len(list) == 0 || len(list) > MaxChanges {
		return nil, fmt.Errorf("it needs between 1 and %d changes", MaxChanges)
	}
	for i := range list {
		if err := list[i].check(); err != nil {
			return nil, fmt.Errorf("change %d (%.30q): %w", i, list[i].Do, err)
		}
	}
	return list, nil
}

// ParseChanges reads and checks the changes of a doc patch.
func ParseChanges(raw []byte) ([]Change, error) { return parseChanges(raw) }

func (c *Change) check() error {
	if c.Group < 0 || c.Group >= MaxGroups {
		return errors.New("its reason cannot be")
	}
	has := func(set bool, name string, want bool) error {
		if set != want {
			if want {
				return fmt.Errorf("it needs %s", name)
			}
			return fmt.Errorf("it does not take %s", name)
		}
		return nil
	}
	set, text, add, patch := false, false, false, false
	switch c.Do {
	case "plist.set", "opencore.set":
		set = true
	case "text.insert":
		text = true
	case "opencore.kernel-add":
		add = true
	case "opencore.kernel-patch":
		patch = true
	default:
		return errors.New("it is not a change hao knows")
	}
	err := errors.Join(
		has(len(c.Key) > 0, "key", set), has(c.Value != nil, "value", set),
		has(c.After != "" && !add, "after", text), has(c.Text != "", "text", text),
		has(len(c.Bundles) > 0, "bundles", add))
	if err != nil {
		return err
	}
	if !text && c.UnlessPresent != "" || !add && (c.Enabled != nil || c.IfPresent) || !add && !patch && c.Entry != nil {
		return errors.New("it has a part that belongs to another change")
	}
	for _, k := range c.Key {
		switch k := k.(type) {
		case string:
		case json.Number:
			if n, err := strconv.ParseUint(string(k), 10, 31); err != nil || strconv.FormatUint(n, 10) != string(k) {
				return errors.New("an index in its key is not a plain whole number")
			}
		default:
			return errors.New("its key holds something that is neither a name nor an index")
		}
	}
	if set {
		if _, err := DocValue(c.Value); err != nil {
			return err
		}
	}
	if add {
		if (c.Entry != nil) == (c.Enabled != nil) || c.IfPresent && c.Enabled == nil || c.After != "" && c.Entry == nil {
			return errors.New("it takes an entry, or enabled (with or without if_present)")
		}
		for i, b := range c.Bundles {
			if b == "" || !utf8.ValidString(b) || slices.Contains(c.Bundles[:i], b) {
				return errors.New("its bundles are not names, each once")
			}
		}
	}
	if add && c.Entry != nil || patch {
		v, err := DocValue(c.Entry)
		if err != nil {
			return err
		}
		d, is := v.(*PlistDict)
		if !is {
			return errors.New("its entry is not a dictionary")
		}
		if patch {
			if s, _ := d.Get("Comment"); s == nil || s == "" {
				return errors.New("its entry has no Comment to know it by")
			}
		} else if _, has := d.Get("BundlePath"); has {
			return errors.New("its entry names a BundlePath; the bundles do that")
		}
	}
	return nil
}

// DocValue reads a value of a change. Dictionaries keep the order they are written in.
func DocValue(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := docValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("something follows a value")
	}
	return v, nil
}

func docValue(dec *json.Decoder, depth int) (any, error) {
	if depth > plistDepth {
		return nil, errors.New("a value nested too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("a value that is not JSON: %v", err)
	}
	switch t := tok.(type) {
	case string:
		return t, nil
	case bool:
		return t, nil
	case nil:
		return nil, errors.New("a property list has no null")
	case json.Number:
		s := string(t)
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i, nil
			}
			return nil, fmt.Errorf("the number %.30s is too large; write it as $uint", s)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("the number %.30s cannot be kept", s)
		}
		return f, nil
	case json.Delim:
		switch t {
		case '[':
			a := &PlistArray{Items: []any{}}
			for dec.More() {
				v, err := docValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				a.Items = append(a.Items, v)
			}
			_, err := dec.Token()
			return a, err
		case '{':
			d := &PlistDict{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key := k.(string)
				if _, twice := d.Get(key); twice {
					return nil, fmt.Errorf("the key %.40q is there twice", key)
				}
				v, err := docValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				d.Set(key, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if len(d.Keys) == 1 && strings.HasPrefix(d.Keys[0], "$") {
				return typedValue(d.Keys[0], d.Values[0])
			}
			for _, k := range d.Keys {
				if strings.HasPrefix(k, "$") {
					return nil, fmt.Errorf("the key %.40q is kept for typed values", k)
				}
			}
			return d, nil
		}
	}
	return nil, errors.New("a value that is not understood")
}

func typedValue(kind string, v any) (any, error) {
	s, text := v.(string)
	switch {
	case kind == "$data" && text:
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, errors.New("$data that is not base64")
		}
		return raw, nil
	case kind == "$date" && text:
		d, err := time.Parse("2006-01-02T15:04:05Z", s)
		if err != nil {
			return nil, errors.New("$date that is not a date")
		}
		return d, nil
	case kind == "$uint" && text:
		u, err := strconv.ParseUint(s, 10, 64)
		if err != nil || strconv.FormatUint(u, 10) != s {
			return nil, errors.New("$uint that is not a whole number")
		}
		if u <= math.MaxInt64 {
			return int64(u), nil
		}
		return u, nil
	case kind == "$real":
		switch n := v.(type) {
		case int64:
			return float64(n), nil
		case float64:
			return n, nil
		}
	}
	return nil, fmt.Errorf("%.20s is not a typed value hao knows", kind)
}

// ChangeDoc applies CHANGES, in order, to the file DATA and gives the changed file. A property list keeps its form (XML
// or binary), the order of its keys and everything that was not changed. Two changes of one place are refused.
func ChangeDoc(data []byte, changes []Change) ([]byte, error) {
	if len(changes) == 0 {
		return nil, errors.New("no changes")
	}
	if changes[0].Do == "text.insert" {
		for _, c := range changes {
			if c.Do != "text.insert" {
				return nil, errors.New("changes of a text and of a property list cannot be mixed")
			}
			var err error
			if data, err = textInsert(data, c); err != nil {
				return nil, err
			}
		}
		return data, nil
	}
	root, binary, err := ReadPlist(data)
	if err != nil {
		return nil, err
	}
	var claimed [][]any
	for i, c := range changes {
		switch c.Do {
		case "plist.set", "opencore.set":
			for _, other := range claimed {
				n := min(len(other), len(c.Key))
				if slices.Equal(other[:n], c.Key[:n]) {
					return nil, fmt.Errorf("change %d touches the same key as one before it", i)
				}
			}
			claimed = append(claimed, c.Key)
			v, _ := DocValue(c.Value)
			err = plistSet(root, c.Key, v, c.Do == "opencore.set")
		case "opencore.kernel-add":
			err = kernelAdd(root, c)
		case "opencore.kernel-patch":
			err = kernelPatch(root, c)
		default:
			err = errors.New("changes of a text and of a property list cannot be mixed")
		}
		if err != nil {
			return nil, fmt.Errorf("change %d (%s): %w", i, c.Do, err)
		}
	}
	return WritePlist(root, binary)
}

func textInsert(data []byte, c Change) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("text.insert needs a UTF-8 text file")
	}
	if c.UnlessPresent != "" && bytes.Contains(data, []byte(c.UnlessPresent)) {
		return data, nil
	}
	if n := bytes.Count(data, []byte(c.After)); n != 1 {
		return nil, fmt.Errorf("the anchor occurs %d times, expected once", n)
	}
	at := bytes.Index(data, []byte(c.After)) + len(c.After)
	return slices.Concat(data[:at], []byte(c.Text), data[at:]), nil
}

func keyText(key []any) string {
	parts := make([]string, len(key))
	for i, k := range key {
		parts[i] = fmt.Sprint(k)
	}
	return strings.Join(parts, ":")
}

func plistSet(root any, key []any, value any, create bool) error {
	node := root
	for i, k := range key {
		last := i == len(key)-1
		switch n := node.(type) {
		case *PlistDict:
			name, is := k.(string)
			if !is {
				return fmt.Errorf("%s: %v is not a dictionary key", keyText(key), k)
			}
			if last {
				n.Set(name, value)
				return nil
			}
			next, has := n.Get(name)
			if !has {
				if !create {
					return fmt.Errorf("no such key path %s", keyText(key))
				}
				next = &PlistDict{}
				n.Set(name, next)
			}
			node = next
		case *PlistArray:
			num, is := k.(json.Number)
			index, _ := strconv.Atoi(string(num))
			if !is || index >= len(n.Items) {
				return fmt.Errorf("%s: index %v is outside the array", keyText(key), k)
			}
			if last {
				n.Items[index] = value
				return nil
			}
			node = n.Items[index]
		default:
			return fmt.Errorf("no such key path %s", keyText(key))
		}
	}
	return errors.New("no key")
}

// kernelList is the array of dictionaries at Kernel.NAME.
func kernelList(root any, name string, create bool) (*PlistArray, error) {
	top, _ := root.(*PlistDict)
	if top == nil {
		return nil, errors.New("the configuration is not a dictionary")
	}
	k, _ := top.Get("Kernel")
	kernel, _ := k.(*PlistDict)
	if kernel == nil {
		return nil, errors.New("the configuration has no Kernel section")
	}
	l, has := kernel.Get(name)
	if !has && create {
		l = &PlistArray{}
		kernel.Set(name, l)
	}
	list, _ := l.(*PlistArray)
	if list == nil {
		return nil, fmt.Errorf("the configuration has no Kernel.%s list", name)
	}
	for _, x := range list.Items {
		if _, is := x.(*PlistDict); !is {
			return nil, fmt.Errorf("Kernel.%s holds something that is not an entry", name)
		}
	}
	return list, nil
}

func field(entry any, name string) string {
	v, _ := entry.(*PlistDict).Get(name)
	s, _ := v.(string)
	return s
}

func kernelAdd(root any, c Change) error {
	list, err := kernelList(root, "Add", false)
	if err != nil {
		return err
	}
	at := func(bundle string) int {
		return slices.IndexFunc(list.Items, func(x any) bool { return field(x, "BundlePath") == bundle })
	}
	if c.Enabled != nil {
		for _, b := range c.Bundles {
			i := at(b)
			if i < 0 {
				if c.IfPresent {
					continue
				}
				return fmt.Errorf("%s has no entry", b)
			}
			list.Items[i].(*PlistDict).Set("Enabled", *c.Enabled)
		}
		return nil
	}
	behind := c.After
	for _, b := range c.Bundles {
		v, _ := DocValue(c.Entry) // a new one for each bundle
		entry := v.(*PlistDict)
		entry.Set("BundlePath", b)
		sortDict(entry)
		list.Items = slices.DeleteFunc(list.Items, func(x any) bool { return field(x, "BundlePath") == b })
		where := len(list.Items)
		if behind != "" {
			i := at(behind)
			if i < 0 {
				return fmt.Errorf("%s has no entry to come behind", behind)
			}
			where, behind = i+1, b
		}
		list.Items = slices.Insert(list.Items, where, any(entry))
	}
	return nil
}

func kernelPatch(root any, c Change) error {
	list, err := kernelList(root, "Patch", true)
	if err != nil {
		return err
	}
	v, _ := DocValue(c.Entry)
	entry := v.(*PlistDict)
	sortDict(entry)
	comment := field(entry, "Comment")
	list.Items = slices.DeleteFunc(list.Items, func(x any) bool { return field(x, "Comment") == comment })
	list.Items = append(list.Items, entry)
	return nil
}

// sortDict puts a new entry's keys in order, as OpenCore's own files have them.
func sortDict(d *PlistDict) {
	keys := slices.Clone(d.Keys)
	slices.Sort(keys)
	values := make([]any, len(keys))
	for i, k := range keys {
		values[i], _ = d.Get(k)
	}
	d.Keys, d.Values = keys, values
}
