package bundle

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

const (
	nxMagic                 = "NXSB"
	objTypeMask             = 0x0000FFFF
	objectTypeNXSuperblock  = 0x01
	objectTypeSpaceman      = 0x05
	objectTypeCheckpointMap = 0x0C
	nxIncompatFusion        = 0x100
	ciCountMask             = 0x000FFFFF
)

type blockRange struct {
	start int64
	count int64
}

func fletcher64(block []byte) uint64 {
	const mod = uint64(0xFFFFFFFF)
	var s1, s2 uint64
	for i := 8; i+4 <= len(block); i += 4 {
		w := uint64(binary.LittleEndian.Uint32(block[i : i+4]))
		s1 = (s1 + w) % mod
		s2 = (s2 + s1) % mod
	}
	c1 := mod - ((s1 + s2) % mod)
	c2 := mod - ((s1 + c1) % mod)
	return (c2 << 32) | c1
}

func validAPFSBlock(block []byte) bool {
	if len(block) < 32 {
		return false
	}
	return binary.LittleEndian.Uint64(block[0:8]) == fletcher64(block)
}

func apfsHeader(block []byte) (oid, xid uint64, otype, osub uint32) {
	oid = binary.LittleEndian.Uint64(block[8:16])
	xid = binary.LittleEndian.Uint64(block[16:24])
	otype = binary.LittleEndian.Uint32(block[24:28]) & objTypeMask
	osub = binary.LittleEndian.Uint32(block[28:32])
	return
}

type apfsContainer struct {
	read        readerFunc
	base        int64
	bs          int64
	blockCount  int64
	descBase    int64
	descBlocks  int64
	dataBase    int64
	dataBlocks  int64
	xid         uint64
	spacemanOID uint64
	maps        map[uint64][][]byte
}

func readAPFSAllocation(read readerFunc, partOffset, partSize int64) ([]blockRange, int64, error) {
	b0, err := read(partOffset, 4096)
	if err != nil {
		return nil, 0, err
	}
	if len(b0) < 160 || string(b0[32:36]) != nxMagic {
		return nil, 0, errors.New("no NXSB magic at container start")
	}
	bs := int64(binary.LittleEndian.Uint32(b0[36:40]))
	if bs < 4096 || bs&(bs-1) != 0 || bs > 65536 {
		return nil, 0, fmt.Errorf("invalid APFS block size %d", bs)
	}
	if bs != 4096 {
		b0, err = read(partOffset, bs)
		if err != nil {
			return nil, 0, err
		}
	}
	c := &apfsContainer{read: read, base: partOffset, bs: bs, maps: map[uint64][][]byte{}}
	if err := c.findLatestSuperblock(b0); err != nil {
		return nil, 0, err
	}
	if c.blockCount*c.bs > partSize {
		return nil, 0, errors.New("container larger than its partition")
	}
	ranges, err := c.allocation()
	return ranges, c.bs, err
}

func (c *apfsContainer) block(paddr, count int64) ([]byte, error) {
	if paddr < 0 || count < 0 || paddr+count > c.blockCount {
		return nil, fmt.Errorf("block address %d+%d is outside the container", paddr, count)
	}
	return c.read(c.base+paddr*c.bs, count*c.bs)
}

func (c *apfsContainer) findLatestSuperblock(b0 []byte) error {
	c.blockCount = int64(binary.LittleEndian.Uint64(b0[40:48]))
	incompat := binary.LittleEndian.Uint64(b0[64:72])
	if incompat&nxIncompatFusion != 0 {
		return errors.New("Fusion containers are not supported")
	}
	descBlocks := binary.LittleEndian.Uint32(b0[104:108])
	dataBlocks := binary.LittleEndian.Uint32(b0[108:112])
	descBase := int64(binary.LittleEndian.Uint64(b0[112:120]))
	dataBase := int64(binary.LittleEndian.Uint64(b0[120:128]))
	if descBlocks&0x80000000 != 0 || dataBlocks&0x80000000 != 0 {
		return errors.New("non-contiguous checkpoint areas are not supported")
	}
	c.descBase, c.descBlocks = descBase, int64(descBlocks)
	c.dataBase, c.dataBlocks = dataBase, int64(dataBlocks)
	area, err := c.block(c.descBase, c.descBlocks)
	if err != nil {
		return err
	}
	var bestSB []byte
	var bestXID uint64
	found := false
	for i := int64(0); i < c.descBlocks; i++ {
		blk := area[i*c.bs : (i+1)*c.bs]
		if !validAPFSBlock(blk) {
			continue
		}
		_, xid, otype, _ := apfsHeader(blk)
		switch {
		case otype == objectTypeNXSuperblock && string(blk[32:36]) == nxMagic:
			if !found || xid > bestXID {
				bestXID, bestSB, found = xid, blk, true
			}
		case otype == objectTypeCheckpointMap:
			c.maps[xid] = append(c.maps[xid], blk)
		}
	}
	if !found {
		return errors.New("no valid superblock in checkpoint descriptor area")
	}
	c.xid = bestXID
	c.blockCount = int64(binary.LittleEndian.Uint64(bestSB[40:48]))
	c.spacemanOID = binary.LittleEndian.Uint64(bestSB[152:160])
	return nil
}

func (c *apfsContainer) ephemeral(oid uint64) ([]byte, error) {
	for _, blk := range c.maps[c.xid] {
		count := binary.LittleEndian.Uint32(blk[36:40])
		for k := uint32(0); k < count; k++ {
			off := 40 + int(k)*40
			if off+40 > len(blk) {
				break
			}
			size := int64(binary.LittleEndian.Uint32(blk[off+8 : off+12]))
			mOID := binary.LittleEndian.Uint64(blk[off+24 : off+32])
			paddr := int64(binary.LittleEndian.Uint64(blk[off+32 : off+40]))
			if mOID != oid {
				continue
			}
			n := (size + c.bs - 1) / c.bs
			out := make([]byte, 0, n*c.bs)
			for j := int64(0); j < n; j++ {
				p := c.dataBase + ((paddr-c.dataBase+j)%c.dataBlocks+c.dataBlocks)%c.dataBlocks
				b, err := c.block(p, 1)
				if err != nil {
					return nil, err
				}
				out = append(out, b...)
			}
			out = out[:size]
			if !validAPFSBlock(out) {
				return nil, fmt.Errorf("ephemeral object %#x has a bad checksum", oid)
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("ephemeral object %#x not in checkpoint map", oid)
}

func (c *apfsContainer) allocation() ([]blockRange, error) {
	sm, err := c.ephemeral(c.spacemanOID)
	if err != nil {
		return nil, err
	}
	if _, _, otype, _ := apfsHeader(sm); otype != objectTypeSpaceman || len(sm) < 184 {
		return nil, errors.New("spaceman object has wrong type")
	}
	smBS := int64(binary.LittleEndian.Uint32(sm[32:36]))
	blkCount := int64(binary.LittleEndian.Uint64(sm[48:56]))
	chunkCount := binary.LittleEndian.Uint64(sm[56:64])
	cibCount := binary.LittleEndian.Uint32(sm[64:68])
	cabCount := binary.LittleEndian.Uint32(sm[68:72])
	freeCount := binary.LittleEndian.Uint64(sm[72:80])
	addrOff := int(binary.LittleEndian.Uint32(sm[80:84]))
	ipBlockCount := int64(binary.LittleEndian.Uint64(sm[152:160]))
	ipBMBlockCount := int64(binary.LittleEndian.Uint32(sm[164:168]))
	ipBMBase := int64(binary.LittleEndian.Uint64(sm[168:176]))
	ipBase := int64(binary.LittleEndian.Uint64(sm[176:184]))
	if smBS != c.bs || blkCount != c.blockCount {
		return nil, errors.New("spaceman geometry does not match superblock")
	}

	nAddr := cibCount
	if cabCount > 0 {
		nAddr = cabCount
	}
	if addrOff+int(nAddr)*8 > len(sm) {
		return nil, errors.New("spaceman address table out of bounds")
	}
	addrs := make([]int64, nAddr)
	for i := uint32(0); i < nAddr; i++ {
		addrs[i] = int64(binary.LittleEndian.Uint64(sm[addrOff+int(i)*8 : addrOff+int(i)*8+8]))
	}
	var cibs []int64
	if cabCount > 0 {
		for _, a := range addrs {
			cab, err := c.block(a, 1)
			if err != nil {
				return nil, err
			}
			if !validAPFSBlock(cab) {
				return nil, errors.New("bad CAB checksum")
			}
			cnt := binary.LittleEndian.Uint32(cab[36:40])
			for j := uint32(0); j < cnt; j++ {
				off := 40 + int(j)*8
				if off+8 > len(cab) {
					return nil, errors.New("CAB entry out of bounds")
				}
				cibs = append(cibs, int64(binary.LittleEndian.Uint64(cab[off:off+8])))
			}
		}
	} else {
		cibs = addrs
	}

	var ranges []blockRange
	var ciFreeTotal, chunksSeen uint64
	for _, a := range cibs {
		cib, err := c.block(a, 1)
		if err != nil {
			return nil, err
		}
		if !validAPFSBlock(cib) {
			return nil, errors.New("bad CIB checksum")
		}
		cnt := binary.LittleEndian.Uint32(cib[36:40])
		for k := uint32(0); k < cnt; k++ {
			off := 40 + int(k)*32
			if off+32 > len(cib) {
				return nil, errors.New("CIB entry out of bounds")
			}
			ciAddr := int64(binary.LittleEndian.Uint64(cib[off+8 : off+16]))
			ciBC := binary.LittleEndian.Uint32(cib[off+16:off+20]) & ciCountMask
			ciFC := binary.LittleEndian.Uint32(cib[off+20:off+24]) & ciCountMask
			ciBM := int64(binary.LittleEndian.Uint64(cib[off+24 : off+32]))
			chunksSeen++
			ciFreeTotal += uint64(ciFC)
			if ciFC == ciBC {
				continue
			}
			if ciBM == 0 {
				ranges = append(ranges, blockRange{ciAddr, int64(ciBC)})
				continue
			}
			bm, err := c.block(ciBM, 1)
			if err != nil {
				return nil, err
			}
			used, nUsed := bitmapRanges(bm, ciAddr, int(ciBC))
			if nUsed != int64(ciBC-ciFC) {
				return nil, fmt.Errorf("chunk at %d: bitmap has %d used blocks, chunk info says %d", ciAddr, nUsed, ciBC-ciFC)
			}
			ranges = append(ranges, used...)
		}
	}
	if chunksSeen != chunkCount {
		return nil, fmt.Errorf("found %d chunk infos, expected %d", chunksSeen, chunkCount)
	}
	if ciFreeTotal != freeCount {
		return nil, fmt.Errorf("chunk free counts sum to %d, device says %d", ciFreeTotal, freeCount)
	}
	ranges = append(ranges,
		blockRange{0, 1},
		blockRange{c.descBase, c.descBlocks},
		blockRange{c.dataBase, c.dataBlocks},
	)
	if ipBlockCount > 0 {
		ranges = append(ranges, blockRange{ipBase, ipBlockCount})
	}
	if ipBMBlockCount > 0 {
		ranges = append(ranges, blockRange{ipBMBase, ipBMBlockCount})
	}
	return mergeRanges(ranges), nil
}

func bitmapRanges(bm []byte, base int64, nbits int) ([]blockRange, int64) {
	var out []blockRange
	var total int64
	runStart := -1
	for i := 0; i < nbits; {
		byteIdx := i / 8
		b := bm[byteIdx]
		if i%8 == 0 && i+8 <= nbits {
			if b == 0 {
				if runStart >= 0 {
					n := int64(i - runStart)
					out = append(out, blockRange{base + int64(runStart), n})
					total += n
					runStart = -1
				}
				i += 8
				continue
			}
			if b == 0xff {
				if runStart < 0 {
					runStart = i
				}
				i += 8
				continue
			}
		}
		if b&(1<<(uint(i)%8)) != 0 {
			if runStart < 0 {
				runStart = i
			}
		} else if runStart >= 0 {
			n := int64(i - runStart)
			out = append(out, blockRange{base + int64(runStart), n})
			total += n
			runStart = -1
		}
		i++
	}
	if runStart >= 0 {
		n := int64(nbits - runStart)
		out = append(out, blockRange{base + int64(runStart), n})
		total += n
	}
	return out, total
}

func mergeRanges(ranges []blockRange) []blockRange {
	var valid []blockRange
	for _, r := range ranges {
		if r.count > 0 {
			valid = append(valid, r)
		}
	}
	slices.SortFunc(valid, func(a, b blockRange) int {
		if a.start != b.start {
			if a.start < b.start {
				return -1
			}
			return 1
		}
		if a.count < b.count {
			return -1
		}
		if a.count > b.count {
			return 1
		}
		return 0
	})
	var out []blockRange
	for _, r := range valid {
		if len(out) > 0 && r.start <= out[len(out)-1].start+out[len(out)-1].count {
			last := &out[len(out)-1]
			if end := r.start + r.count; end > last.start+last.count {
				last.count = end - last.start
			}
		} else {
			out = append(out, r)
		}
	}
	return out
}
