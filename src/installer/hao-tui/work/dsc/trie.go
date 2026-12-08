package dsc

import (
	"bytes"
	"errors"
	"sort"
)

func uleb(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func sleb(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if (v == 0 && b&0x40 == 0) || (v == -1 && b&0x40 != 0) {
			return append(out, b)
		}
		out = append(out, b|0x80)
	}
}

var errTrie = errors.New("the export trie is damaged")

// readUleb reads a number at AT; the bits above 64 are dropped.
func readUleb(data []byte, at int) (uint64, int, error) {
	var v uint64
	for shift := uint(0); ; shift += 7 {
		if at >= len(data) {
			return 0, 0, errTrie
		}
		b := data[at]
		at++
		if shift < 64 {
			v |= uint64(b&0x7f) << shift
		}
		if b < 0x80 {
			return v, at, nil
		}
	}
}

func readCstr(data []byte, at int) (string, int, error) {
	if at > len(data) {
		return "", 0, errTrie
	}
	end := bytes.IndexByte(data[at:], 0)
	if end < 0 {
		return "", 0, errTrie
	}
	return string(data[at : at+end]), at + end + 1, nil
}

// parseTrie reads an export trie. The entries come in the order the Python tool meets them (the last child of a node
// first); a name met twice keeps its first place and its last entry.
func parseTrie(data []byte) ([]export, error) {
	type todo struct {
		node   int
		prefix string
	}
	var found []export
	index := map[string]int{}
	stack := []todo{{0, ""}}
	for visits := 0; len(stack) > 0; visits++ {
		if visits > len(data) { // a trie has fewer nodes than bytes: this one leads back into itself
			return nil, errTrie
		}
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		size, at, err := readUleb(data, t.node)
		if err != nil {
			return nil, err
		}
		if size != 0 {
			e := export{name: t.prefix}
			var here int
			if e.flags, here, err = readUleb(data, at); err != nil {
				return nil, err
			}
			switch {
			case e.flags&exportReexport != 0:
				if e.ordinal, here, err = readUleb(data, here); err != nil {
					return nil, err
				}
				if e.from, _, err = readCstr(data, here); err != nil {
					return nil, err
				}
				if e.from == "" {
					e.from = t.prefix
				}
			case e.flags&exportStubResolver != 0:
				if e.value, here, err = readUleb(data, here); err != nil {
					return nil, err
				}
				if e.resolver, _, err = readUleb(data, here); err != nil {
					return nil, err
				}
			default:
				if e.value, _, err = readUleb(data, here); err != nil {
					return nil, err
				}
			}
			if i, ok := index[e.name]; ok {
				found[i] = e
			} else {
				index[e.name] = len(found)
				found = append(found, e)
			}
		}
		if size > uint64(len(data)) || at+int(size) >= len(data) {
			return nil, errTrie
		}
		at += int(size)
		children := int(data[at])
		at++
		for i := 0; i < children; i++ {
			var label string
			var child uint64
			if label, at, err = readCstr(data, at); err != nil {
				return nil, err
			}
			if child, at, err = readUleb(data, at); err != nil {
				return nil, err
			}
			if child > uint64(len(data)) {
				return nil, errTrie
			}
			stack = append(stack, todo{int(child), t.prefix + label})
		}
	}
	return found, nil
}

type trieNode struct {
	terminal *export
	labels   []string
	children []*trieNode
	offset   uint64
}

// buildTrie writes an export trie for ENTRIES: one node for each name and each point where names part, children in
// byte order, nodes in the order a walk from the root meets them.
func buildTrie(entries []export) []byte {
	sorted := make([]*export, len(entries))
	for i := range entries {
		sorted[i] = &entries[i]
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	var order []*trieNode
	var build func(names []*export, depth int) *trieNode
	build = func(names []*export, depth int) *trieNode {
		n := &trieNode{}
		order = append(order, n)
		if len(names) > 0 && len(names[0].name) == depth {
			n.terminal, names = names[0], names[1:]
		}
		for len(names) > 0 {
			ch, j := names[0].name[depth], 1
			for j < len(names) && names[j].name[depth] == ch {
				j++
			}
			group, d := names[:j], depth+1
			// a node that ends no name and has one child is joined with it
			for len(group[0].name) != d && group[0].name[d] == group[len(group)-1].name[d] {
				d++
			}
			n.labels = append(n.labels, group[0].name[depth:d])
			n.children = append(n.children, build(group, d))
			names = names[j:]
		}
		return n
	}
	build(sorted, 0)

	terminal := func(e *export) []byte {
		switch {
		case e == nil:
			return nil
		case e.flags&exportReexport != 0:
			return append(append(append(uleb(e.flags), uleb(e.ordinal)...), e.from...), 0)
		case e.flags&exportStubResolver != 0:
			return append(append(uleb(e.flags), uleb(e.value)...), uleb(e.resolver)...)
		}
		return append(uleb(e.flags), uleb(e.value)...)
	}
	// A node's size depends on its children's offsets. They are laid out again until nothing moves; each pass uses the
	// offsets the pass before gave the children.
	for changed := true; changed; {
		changed = false
		offset := uint64(0)
		for _, n := range order {
			if n.offset != offset {
				n.offset, changed = offset, true
			}
			term := terminal(n.terminal)
			size := len(uleb(uint64(len(term)))) + len(term) + 1
			for i, c := range n.children {
				size += len(n.labels[i]) + 1 + len(uleb(c.offset))
			}
			offset += uint64(size)
		}
	}
	var out []byte
	for _, n := range order {
		term := terminal(n.terminal)
		out = append(append(append(out, uleb(uint64(len(term)))...), term...), byte(len(n.children)))
		for i, c := range n.children {
			out = append(append(append(out, n.labels[i]...), 0), uleb(c.offset)...)
		}
	}
	return out
}
