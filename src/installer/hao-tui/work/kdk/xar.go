package kdk

import (
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// An installer package is a xar archive: a header, a zlib-compressed XML list of its members, then their bytes (the heap).
// Only the list is read here, with the standard library: xar(1) can only copy a member out whole, which would put the
// payload on the disk a second time and count nothing.

// tocLimit bounds the list: the Kernel Debug Kit's is 90 KB.
const tocLimit = 64 << 20

type xarFile struct {
	Name  string    `xml:"name"`
	Files []xarFile `xml:"file"`
	Data  *struct {
		Offset   int64 `xml:"offset"`
		Length   int64 `xml:"length"`
		Size     int64 `xml:"size"`
		Encoding struct {
			Style string `xml:"style,attr"`
		} `xml:"encoding"`
	} `xml:"data"`
}

// member is the bytes of the member NAME of the package PKG, which is SIZE bytes long. It must be stored as it is: Apple
// stores a payload, which is compressed inside, that way.
func member(pkg io.ReaderAt, size int64, name string) (*io.SectionReader, error) {
	var head struct {
		Magic       [4]byte
		Size, _     uint16
		Packed, Raw uint64
		_           uint32
	}
	if err := binary.Read(io.NewSectionReader(pkg, 0, size), binary.BigEndian, &head); err != nil {
		return nil, fmt.Errorf("the package's header: %w", err)
	}
	heap := int64(head.Size) + int64(head.Packed)
	if string(head.Magic[:]) != "xar!" || head.Size < 28 || head.Packed > tocLimit || head.Raw > tocLimit || heap > size {
		return nil, errors.New("it is not an installer package")
	}
	z, err := zlib.NewReader(io.NewSectionReader(pkg, int64(head.Size), int64(head.Packed)))
	if err != nil {
		return nil, fmt.Errorf("the package's list: %w", err)
	}
	defer z.Close()
	var list struct {
		Files []xarFile `xml:"toc>file"`
	}
	if err := xml.NewDecoder(io.LimitReader(z, tocLimit)).Decode(&list); err != nil {
		return nil, fmt.Errorf("the package's list: %w", err)
	}
	files := list.Files
	var found *xarFile
	for part := range strings.SplitSeq(name, "/") {
		found = nil
		for i := range files {
			if files[i].Name == part {
				found = &files[i]
			}
		}
		if found == nil {
			return nil, fmt.Errorf("the package has no %s", name)
		}
		files = found.Files
	}
	d := found.Data
	switch {
	case d == nil:
		return nil, fmt.Errorf("the package's %s is not a file", name)
	case d.Encoding.Style != "application/octet-stream" || d.Length != d.Size:
		return nil, fmt.Errorf("the package's %s is packed in a way hao does not know (%s)", name, d.Encoding.Style)
	case d.Offset < 0 || d.Length < 0 || d.Offset > size-heap || d.Length > size-heap-d.Offset:
		return nil, fmt.Errorf("the package's %s is not all there", name)
	}
	return io.NewSectionReader(pkg, heap+d.Offset, d.Length), nil
}
