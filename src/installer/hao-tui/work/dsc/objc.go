package dsc

import (
	"fmt"
	"sort"
)

// The cache builder changes a library's Objective-C data so that the whole cache shares it. A file of its own needs it
// back as the linker wrote it: selectors and protocols of its own, method lists that name selectors through the
// library's selector references, no method caches made ahead, and no flag that says dyld has done libobjc's work.

func (x *cut) fixImageInfo() {
	sect := x.im.section("__objc_imageinfo", "")
	if sect == nil {
		return
	}
	b := x.at(sect.Addr, 8)
	flags := le.Uint32(b[4:])
	le.PutUint32(b[4:], flags&^imageInfoClear)
	x.stats.set("objc_image_info_flags", fmt.Sprintf("%#x -> %#x", flags, flags&^imageInfoClear))
}

// selrefs points every selector reference at the library's own copy of the name. It gives the first reference to each
// name.
func (x *cut) selrefs() map[string]uint64 {
	found := map[string]uint64{}
	sect := x.im.section("__objc_selrefs", "")
	if sect == nil {
		return found
	}
	for at := sect.Addr; at < sect.end() && x.err == nil; at += 8 {
		target := x.ptr(at)
		name := x.cstring(target)
		if x.err != nil {
			break
		}
		own, ok := target, x.own(target)
		if !ok {
			own, ok = x.ownString(name, "__objc_methname")
		}
		if !ok && x.c.ObjCVersion == 4 && x.inObjCRO(target) {
			own, ok = x.pooled(name), true
		}
		if !ok {
			x.problem("selector %s has no copy in the image", name)
			continue
		}
		x.fixups[at] = fixup{target: own}
		if _, ok := found[name]; !ok {
			found[name] = at
		}
	}
	x.stats.note("selector_refs", len(found))
	return found
}

// ownProtocols are the protocols the library defines, by name.
func (x *cut) ownProtocols() map[string]uint64 {
	if !x.haveProtos {
		x.haveProtos = true
		x.protocols = map[string]uint64{}
		if sect := x.im.section("__objc_protolist", ""); sect != nil {
			for at := sect.Addr; at < sect.end() && x.err == nil; at += 8 {
				proto := x.ptr(at)
				if !x.own(proto) {
					x.problem("__objc_protolist entry %#x points outside the image", at)
					continue
				}
				name := x.cstring(x.ptr(proto + 8))
				if _, ok := x.protocols[name]; !ok {
					x.protocols[name] = proto
				}
			}
		}
	}
	return x.protocols
}

// ownProtocol rebases the protocol pointer at AT onto the library's own protocol of the same name.
func (x *cut) ownProtocol(at uint64) {
	target := x.ptr(at)
	if target == 0 {
		return
	}
	if x.own(target) {
		x.fixups[at] = fixup{target: target}
		return
	}
	name := x.cstring(x.ptr(target + 8))
	own, ok := x.ownProtocols()[name]
	if x.err != nil {
		return
	}
	if !ok {
		x.problem("protocol %s referenced at %#x has no definition in the image", name, at)
		return
	}
	x.fixups[at] = fixup{target: own}
	x.stats.note("protocol_refs_ununiqued", 1)
}

func (x *cut) protocolList(address uint64) {
	if address == 0 {
		return
	}
	count := le.Uint64(x.cacheRead(address, 8))
	for i := uint64(0); i < count && x.err == nil; i++ {
		x.ownProtocol(address + 8 + i*8)
	}
}

func (x *cut) methodList(address uint64, selrefs map[string]uint64, kind string) {
	if address == 0 || x.err != nil {
		return
	}
	if address&1 != 0 {
		x.problem("%s method list %#x is a relative list of lists (preattached categories)", kind, address)
		return
	}
	if !x.own(address) {
		x.problem("%s method list %#x lies outside the image", kind, address)
		return
	}
	if x.seenLists[address] {
		return
	}
	x.seenLists[address] = true
	head := x.cacheRead(address, 8)
	flagsEntsize, count := le.Uint32(head), uint64(le.Uint32(head[4:]))
	entsize := flagsEntsize & 0xfffc
	if flagsEntsize&methodListRelative != 0 {
		if entsize != 12 {
			x.problem("relative method list %#x entsize %d", address, entsize)
			return
		}
		for i := uint64(0); i < count && x.err == nil; i++ {
			entry := address + 8 + i*12
			raw := x.cacheRead(entry, 12)
			nameOff, typesOff, impOff := int64(int32(le.Uint32(raw))), int64(int32(le.Uint32(raw[4:]))), int64(int32(le.Uint32(raw[8:])))
			var name string
			if flagsEntsize&methodListDirectSelectors != 0 {
				name = x.cstring(x.c.selectorBase + uint64(nameOff))
			} else {
				name = x.cstring(x.ptr(entry + uint64(nameOff)))
			}
			if x.err != nil {
				return
			}
			selref, ok := selrefs[name]
			if !ok {
				x.problem("method %s (%s) has no selector reference in the image", name, kind)
				continue
			}
			types, direct := entry+4+uint64(typesOff), false
			if flagsEntsize&methodListDirectTypes != 0 {
				types, direct = x.c.selectorBase+uint64(typesOff), true
				if !x.inObjCRO(types) {
					x.problem("method %s direct types %#x outside __OBJC_RO", name, types)
					continue
				}
				typesOff = int64(x.pooled(x.cstring(types)) - (entry + 4))
				x.stats.note("method_types_direct_pooled", 1)
			}
			if !direct && !x.own(types) {
				text := x.cstring(types)
				own, ok := x.ownString(text, "__objc_methtype")
				if !ok && x.c.ObjCVersion == 4 && x.inObjCRO(types) {
					own, ok = x.pooled(text), true
				}
				if !ok {
					x.problem("method %s types %#x have no copy in the image", name, types)
					continue
				}
				typesOff = int64(own - (entry + 4))
				x.stats.note("method_types_ununiqued", 1)
			}
			if impOff != 0 && !x.own(entry+8+uint64(impOff)) {
				x.problem("method %s (%s) implementation lies outside the image", name, kind)
			}
			nameRel := int64(selref - entry)
			if nameRel != int64(int32(nameRel)) || typesOff != int64(int32(typesOff)) {
				x.fail(fmt.Errorf("method %s at %#x: its selector or types are more than 2 GB away", name, entry))
				return
			}
			b := x.at(entry, 8)
			le.PutUint32(b, uint32(int32(nameRel)))
			le.PutUint32(b[4:], uint32(int32(typesOff)))
		}
		x.stats.note("relative_methods", int(count))
	} else {
		if entsize != 24 {
			x.problem("method list %#x entsize %d", address, entsize)
			return
		}
		x.stats.note("pointer_methods", int(count)) // names and types are pointers: they get their fixups with all the others
	}
	x.put32(address, flagsEntsize&^(methodListDirectSelectors|methodListDirectTypes|methodListFixedUp))
}

// ownList points a class's list back at the class's own list where the cache builder made it a relative list of lists
// (low bit set): the class's own list and the lists of other libraries' categories, attached ahead.
func (x *cut) ownList(field uint64) {
	value := x.ptr(field)
	if value&1 == 0 || x.err != nil {
		return
	}
	lists := value - 1
	head := x.cacheRead(lists, 8)
	entsize, count := le.Uint32(head), uint64(le.Uint32(head[4:]))
	if entsize&0xffff != 8 {
		x.problem("relative list of lists %#x entsize %#x", lists, entsize)
		return
	}
	var own []uint64
	for i := uint64(0); i < count && x.err == nil; i++ {
		entry := lists + 8 + i*8
		packed := int64(le.Uint64(x.cacheRead(entry, 8)))
		if target := entry + uint64(packed>>16); x.own(target) {
			own = append(own, target)
		} else {
			x.stats.note("preattached_foreign_lists_dropped", 1)
		}
	}
	if len(own) != 1 {
		x.problem("relative list of lists %#x has %d lists of this image", lists, len(own))
		return
	}
	x.fixups[field] = fixup{target: own[0]}
	x.stats.note("preattached_lists_restored", 1)
}

// listAt is the list FIELD points at, after ownList.
func (x *cut) listAt(field uint64) uint64 {
	if f, ok := x.fixups[field]; ok && !f.bind {
		return f.target
	}
	return x.ptr(field)
}

func (x *cut) objc() {
	x.fixImageInfo()
	selrefs := x.selrefs()
	if sect := x.im.section("__objc_protorefs", ""); sect != nil {
		for at := sect.Addr; at < sect.end() && x.err == nil; at += 8 {
			x.ownProtocol(at)
		}
	}
	x.ownProtocols()
	var empty *fixup
	var classes []uint64
	if sect := x.im.section("__objc_classlist", ""); sect != nil {
		for at := sect.Addr; at < sect.end(); at += 8 {
			classes = append(classes, x.ptr(at))
		}
	}
	for i, cls := range classes {
		if x.err != nil || (i&0xff == 0 && x.ctx.Err() != nil) {
			return
		}
		if !x.own(cls) {
			x.problem("class list entry %#x lies outside the image", cls)
			continue
		}
		for _, class := range []uint64{cls, x.ptr(cls)} { // the class and its metaclass
			if x.err != nil {
				return
			}
			if !x.own(class) {
				x.problem("metaclass of %#x lies outside the image", cls)
				continue
			}
			field := x.ptr(class + 16)
			if empty == nil {
				if bind, ok := x.resolve(field); ok && bind.name == emptyCache {
					empty = &bind
				} else {
					x.provide()
					for _, p := range x.providers {
						if p.name == emptyCache {
							empty = &fixup{bind: true, ordinal: p.ordinal, name: emptyCache}
							break
						}
					}
				}
			}
			if empty == nil {
				x.problem("no __objc_empty_cache export reachable")
			} else {
				x.fixups[class+16] = *empty
			}
			if le.Uint64(x.at(class+24, 8)) != 0 {
				x.stats.note("preoptimized_caches_cleared", 1)
			}
			x.put64(class+24, 0)
			delete(x.fixups, class+24)
			ro := x.ptr(class+32) &^ 7
			if !x.own(ro) {
				x.problem("class_ro of %#x lies outside the image", class)
				continue
			}
			for _, offset := range []uint64{32, 40, 64} {
				x.ownList(ro + offset)
			}
			x.methodList(x.listAt(ro+32), selrefs, "class")
			x.protocolList(x.listAt(ro + 40))
		}
		x.stats.note("classes", 1)
	}
	if sect := x.im.section("__objc_catlist", ""); sect != nil {
		for at := sect.Addr; at < sect.end() && x.err == nil; at += 8 {
			cat := x.ptr(at)
			x.methodList(x.ptr(cat+16), selrefs, "category")
			x.methodList(x.ptr(cat+24), selrefs, "category")
			x.protocolList(x.ptr(cat + 32))
			x.stats.note("categories", 1)
		}
	}
	var protos []uint64
	seen := map[uint64]bool{}
	for _, p := range x.ownProtocols() {
		if !seen[p] {
			seen[p] = true
			protos = append(protos, p)
		}
	}
	sort.Slice(protos, func(i, j int) bool { return protos[i] < protos[j] })
	for _, proto := range protos {
		if x.err != nil {
			return
		}
		for _, offset := range []uint64{24, 32, 40, 48} {
			x.methodList(x.ptr(proto+offset), selrefs, "protocol")
		}
		x.protocolList(x.ptr(proto + 16))
		if flags := le.Uint32(x.at(proto+64, 8)[4:]); flags&protocolClear != 0 {
			x.put32(proto+68, flags&^protocolClear)
			x.stats.note("protocol_flags_cleared", 1)
		}
		x.stats.note("protocols", 1)
	}
}
