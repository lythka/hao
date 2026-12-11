package patch

import "github.com/lythka/hao/internal/core/plist"

const plistDepth = 256

// PlistDict is a dictionary in the order of its keys.
type PlistDict = plist.PlistDict

// PlistArray is an array.
type PlistArray = plist.PlistArray

// PlistUID is a binary list's UID value.
type PlistUID = plist.PlistUID

// ReadPlist reads an XML or a binary property list; binary says which it was.
func ReadPlist(data []byte) (root any, binary bool, err error) { return plist.ReadPlist(data) }

// WritePlist writes root as Python's plistlib does with sort_keys off.
func WritePlist(root any, binary bool) ([]byte, error) { return plist.WritePlist(root, binary) }
