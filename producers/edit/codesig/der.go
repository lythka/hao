package codesig

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// der reads the DER element at I in B (before END), as CoreEntitlements encodes entitlements and launch constraints:
// INTEGER (int64), BOOLEAN, UTF8String, a dictionary ([16] of SEQUENCE key, value: map[string]any) or an array
// (SEQUENCE: []any). An error for anything else or a length past END.
func der(b []byte, i, end int) (any, int, error) {
	if i+2 > end {
		return nil, 0, errors.New("DER: truncated")
	}
	tag, n, j := b[i], int(b[i+1]), i+2
	if n&0x80 != 0 {
		k := n & 0x7F
		if k < 1 || k > 4 || j+k > end {
			return nil, 0, errors.New("DER: bad length")
		}
		n = 0
		for _, c := range b[j : j+k] {
			n = n<<8 | int(c)
		}
		j += k
	}
	e := j + n
	if e > end {
		return nil, 0, errors.New("DER: element past its container")
	}
	switch tag {
	case 0x02:
		if e-j > 8 {
			return nil, 0, errors.New("DER: an integer of more than 64 bits")
		}
		var v int64
		if e > j && b[j]&0x80 != 0 {
			v = -1
		}
		for _, c := range b[j:e] {
			v = v<<8 | int64(c)
		}
		return v, e, nil
	case 0x01:
		return !(e-j == 1 && b[j] == 0), e, nil
	case 0x0C:
		if !utf8.Valid(b[j:e]) {
			return nil, 0, errors.New("DER: a string that is not UTF-8")
		}
		return string(b[j:e]), e, nil
	case 0xB0, 0x31:
		d := map[string]any{}
		for k := j; k < e; {
			if b[k] != 0x30 {
				return nil, 0, errors.New("DER: dictionary entry is not a SEQUENCE")
			}
			_, q, err := derLen(b, k, e)
			if err != nil {
				return nil, 0, err
			}
			key, v, err := der(b, q, e)
			if err != nil {
				return nil, 0, err
			}
			name, ok := key.(string)
			if !ok {
				return nil, 0, errors.New("DER: dictionary key is not a string")
			}
			d[name], k, err = der(b, v, e)
			if err != nil {
				return nil, 0, err
			}
		}
		return d, e, nil
	case 0x30:
		a := []any{}
		for k := j; k < e; {
			v, next, err := der(b, k, e)
			if err != nil {
				return nil, 0, err
			}
			a, k = append(a, v), next
		}
		return a, e, nil
	}
	return nil, 0, fmt.Errorf("DER: tag %#x", tag)
}

// derLen gives the content length and content offset of the DER element at I. Where the Python reads past the
// bytes (an IndexError, which ends its run), this is an error.
func derLen(b []byte, i, end int) (int, int, error) {
	if i+2 > len(b) {
		return 0, 0, errors.New("DER: truncated")
	}
	n, j := int(b[i+1]), i+2
	if n&0x80 != 0 {
		k := n & 0x7F
		if k > 8 {
			return 0, 0, errors.New("DER: bad length")
		}
		n = 0
		for _, c := range sub(b, uint64(j), uint64(j+k)) {
			n = n<<8 | int(c)
		}
		j += k
	}
	if n < 0 || j > len(b) {
		return 0, 0, errors.New("DER: bad length")
	}
	return n, j, nil
}

// Constraint reads the dictionary a launch or library constraint blob (header included) holds:
// {"ccat": category, "comp": 1, "reqs": {...} (category 0), "vers": 1}. An error if malformed.
func Constraint(blob []byte) (map[string]any, error) {
	if len(blob) < 12 || be.Uint32(blob) != magicLaunchConstraint || blob[8] != 0x70 {
		return nil, errors.New("not a launch constraint blob")
	}
	n, j, err := derLen(blob, 8, len(blob))
	if err != nil {
		return nil, err
	}
	if j+n > len(blob) || j+n < j {
		return nil, errors.New("DER: element past its container")
	}
	version, k, err := der(blob, j, j+n)
	if err != nil {
		return nil, err
	}
	d, k, err := der(blob, k, j+n)
	if err != nil {
		return nil, err
	}
	m, ok := d.(map[string]any)
	if version != int64(1) || !ok || k != j+n {
		return nil, errors.New("launch constraint: unexpected layout")
	}
	return m, nil
}
