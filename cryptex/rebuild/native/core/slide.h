// Slide information version 2 of an x86_64 cache mapping: 4 KiB pages, one chain per page, no extras. Other
// shapes are refused. This reads existing chains and encodes a new target into an existing slot; it never makes a
// slot or a chain.
#pragma once
#include "family.h"

namespace cache {

class SlideInfo {
  Span info, data;

public:
  uint64_t mappingOffset, mappingSize;
  uint64_t deltaMask, valueMask, valueAdd;
  unsigned deltaShift;
  uint32_t pageCount;

  // INFO is the slide block, DATA the whole file, the mapping at MAPPINGOFFSET..+MAPPINGSIZE of it.
  SlideInfo(Span info, Span data, uint64_t mappingOffset, uint64_t mappingSize);
  uint16_t start(uint32_t page) const { return info.u16(40 + 2ull * page); }
  // The pointer a stored word stands for (0 stays 0).
  uint64_t decode(uint64_t raw) const {
    uint64_t value = raw & valueMask;
    return value ? value + valueAdd : 0;
  }
  // Calls each(offset in the mapping, stored word) for every member of the page's chain, in order.
  template <class Each> void page(uint32_t index, Each &&each) const {
    require(index < pageCount, "slide-page-outside-mapping");
    uint16_t first = start(index);
    if (first == 0x4000)
      return;
    uint64_t offset = first * 4ull;
    while (true) {
      require(offset <= 4096 - 8, "slide-chain-crosses-page");
      uint64_t raw = data.u64(mappingOffset + index * 4096ull + offset);
      uint64_t delta = (raw & deltaMask) >> deltaShift;
      require(delta == 0 || delta >= 8, "slide-chain-words-overlap");
      each(index * 4096ull + offset, raw);
      if (!delta)
        break;
      offset += delta;
    }
  }
  struct Pointer {
    uint64_t raw, target, nextDelta;
  };
  // The chain member at OFFSET of the mapping; refuses "not-a-slide-chain-member".
  Pointer pointer(uint64_t offset) const;
  // The word that makes the member at OFFSET, which must now point to EXPECTED, point to TARGET.
  uint64_t retarget(uint64_t offset, uint64_t expected, uint64_t target) const;
};

struct FamilySlide {
  size_t file, mapping; // indexes into Family::files and its mappings
  SlideInfo info;
};
// Every mapping of the family that has slide information, in file and mapping order.
std::vector<FamilySlide> familySlides(const Family &family);
// The one slide mapping that holds the 8 bytes at ADDRESS.
const FamilySlide &slideAt(const Family &family, const std::vector<FamilySlide> &slides, uint64_t address);

} // namespace cache
