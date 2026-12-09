package oclp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/lythka/hao-patcher/src/installer/hao-tui/work/pyjson"
)

// pythonJSON writes the JSON text SRC as Python's json.dumps(json.loads(SRC), indent=2) does, and a newline: the form the
// row's sha256 pins install-map.json in. The map's order is the order its files are installed in, so its keys keep theirs.
func pythonJSON(src []byte) ([]byte, error) {
	v, err := pyjson.Decode(src)
	if err == nil {
		err = plain(json.NewDecoder(bytes.NewReader(src)))
	}
	if err != nil {
		return nil, err
	}
	return append(pyjson.Dumps(v, 2, false), '\n'), nil
}

// whole is a number Python reads and writes unchanged; a map has no other.
var whole = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

// plain refuses a name that is in one object twice and a number that is not whole, in the value D reads.
func plain(d *json.Decoder) error {
	d.UseNumber()
	t, err := d.Token()
	if err != nil {
		return err
	}
	switch t := t.(type) {
	case json.Delim:
		seen := map[string]bool{}
		for d.More() {
			if t == '{' {
				k, _ := d.Token()
				if key := k.(string); seen[key] {
					return fmt.Errorf("the name %q is there twice", key) // Python keeps the last; nobody means that
				}
				seen[k.(string)] = true
			}
			if err := plain(d); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Number:
		if !whole.MatchString(t.String()) {
			return fmt.Errorf("the number %s is not written", t)
		}
	}
	return err
}
