package engine

import "github.com/lythka/hao/internal/core/plist"

// Plist is a decoded XML property list value: map[string]any, []any, string, int64, float64, bool or []byte.
type Plist = plist.Plist

// Dict is a plist dictionary with typed lookups that treat a missing or mistyped key as its zero value.
type Dict = plist.Dict

// DecodePlist reads the XML property lists diskutil, hdiutil and ioreg print with -plist.
func DecodePlist(data []byte) (Plist, error) { return plist.Decode(data) }

// AsDict returns v as a Dict, or an empty one.
func AsDict(v any) Dict { return plist.AsDict(v) }

// EncodePlist writes v as an XML plist; tests use it to build diskutil answers.
func EncodePlist(v any) []byte { return plist.Encode(v) }
