#include "slide.h"

namespace cache {

SlideInfo::SlideInfo(Span info_, Span data_, uint64_t offset, uint64_t size)
    : info(info_), data(data_), mappingOffset(offset), mappingSize(size) {
  Span head = info.sub(0, 40);
  uint32_t version = head.u32(0), pageSize = head.u32(4), starts = head.u32(8), count = head.u32(12),
           extras = head.u32(16), extraCount = head.u32(20);
  deltaMask = head.u64(24);
  valueAdd = head.u64(32);
  require(version == 2 && pageSize == 4096, "slide-version-or-page-size");
  require(size > 0 && size % 4096 == 0 && count == size / 4096, "slide-page-count");
  require(starts == 40 && extras == 0 && extraCount == 0 && info.size == 40 + 2ull * count, "slide-layout");
  require(deltaMask > 0, "slide-delta-mask");
  unsigned low = static_cast<unsigned>(__builtin_ctzll(deltaMask));
  uint64_t contiguous = deltaMask >> low;
  require(low >= 2 && (contiguous & (contiguous + 1)) == 0, "slide-delta-mask");
  require(offset <= data.size && size <= data.size - offset, "slide-mapping-outside-file");
  pageCount = count;
  for (uint32_t i = 0; i < count; i++)
    require(start(i) == 0x4000 || start(i) < 1024, "slide-page-start");
  valueMask = ~deltaMask;
  deltaShift = low - 2;
}

SlideInfo::Pointer SlideInfo::pointer(uint64_t offset) const {
  require(mappingSize >= 8 && offset <= mappingSize - 8, "pointer-outside-slide-mapping");
  bool found = false;
  uint64_t raw = 0;
  page(static_cast<uint32_t>(offset / 4096), [&](uint64_t at, uint64_t word) {
    if (at == offset)
      found = true, raw = word;
  });
  require(found, "not-a-slide-chain-member");
  return {raw, decode(raw), (raw & deltaMask) >> deltaShift};
}

uint64_t SlideInfo::retarget(uint64_t offset, uint64_t expected, uint64_t target) const {
  Pointer p = pointer(offset);
  require(p.target == expected, "slide-pointer-target-differs");
  uint64_t value = target ? target - valueAdd : 0;
  require(target == 0 || value != 0, "target-encodes-as-null");
  require(!(value & deltaMask), "target-not-representable");
  uint64_t raw = (p.raw & deltaMask) | value;
  require(decode(raw) == target, "slide-target-round-trip");
  return raw;
}

std::vector<FamilySlide> familySlides(const Family &family) {
  std::vector<FamilySlide> result;
  for (size_t f = 0; f < family.files.size(); f++) {
    const CacheFile &file = *family.files[f];
    for (size_t m = 0; m < file.mappings.size(); m++) {
      const SlideRecord &record = file.slides[m];
      if (!record.size)
        continue;
      result.push_back({f, m, SlideInfo(file.bytes().sub(record.offset, record.size), file.bytes(),
                                        file.mappings[m].offset, file.mappings[m].size)});
    }
  }
  return result;
}

const FamilySlide &slideAt(const Family &family, const std::vector<FamilySlide> &slides, uint64_t address) {
  const FamilySlide *found = nullptr;
  unsigned matches = 0;
  for (auto &s : slides) {
    const Mapping &m = family.files[s.file]->mappings[s.mapping];
    if (within(m.address, m.size, address, 8))
      found = &s, matches++;
  }
  require(matches == 1, "pointer-without-one-slide-mapping");
  return *found;
}

} // namespace cache
