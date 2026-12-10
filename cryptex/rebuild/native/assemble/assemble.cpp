#include "assemble.h"
#include "../core/operation.h"
#include "../emit/emit.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <map>
#include <set>

namespace assemble {

namespace fs = std::filesystem;
using cache::Family;
using cache::Span;

namespace {

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

uint64_t add(uint64_t a, uint64_t b) { return cache::add(a, b); }

uint8_t hexNibble(char c) {
  if (c >= '0' && c <= '9')
    return uint8_t(c - '0');
  if (c >= 'a' && c <= 'f')
    return uint8_t(c - 'a' + 10);
  if (c >= 'A' && c <= 'F')
    return uint8_t(c - 'A' + 10);
  cache::refuse("bad-hex");
}

std::string parseHex(std::string_view hex) {
  require((hex.size() & 1) == 0, "bad-hex-length");
  std::string out(hex.size() / 2, '\0');
  for (size_t i = 0; i < out.size(); ++i)
    out[i] = char((hexNibble(hex[2 * i]) << 4) | hexNibble(hex[2 * i + 1]));
  return out;
}

template <class T> std::string packLE(const T &v) {
  std::string s(sizeof(T), '\0');
  std::memcpy(s.data(), &v, sizeof(T));
  return s;
}

const std::set<std::string> kBaseSlots = {
    "selector_names", "class_names",    "protocol_names", "selector",   "class",      "protocol", "ro",
    "rw",             "imageinfo",      "new_protocol",   "provider_rw", "category_lists", "path_trie", "patch_table",
    "cached_pbl",     "program_pbl",    "program_trie",   "atlas",      "slide_info"};
const std::set<std::string> kSwiftSlots = {"swift_metadata", "swift_table"};
const std::set<std::string> kWitnessSlots = {"swift_witness_table", "swift_runtime_code", "swift_runtime_data",
                                             "swift_guest_records"};
const std::set<std::string> kWritableSlots = {"rw", "new_protocol", "provider_rw", "swift_metadata",
                                              "swift_runtime_data"};

bool validSlotSet(const std::set<std::string> &names) {
  if (names == kBaseSlots)
    return true;
  auto withSwift = kBaseSlots;
  withSwift.insert(kSwiftSlots.begin(), kSwiftSlots.end());
  if (names == withSwift)
    return true;
  auto withWitness = withSwift;
  withWitness.insert(kWitnessSlots.begin(), kWitnessSlots.end());
  for (int m = 0; m < 2; ++m)
    for (int n = 0; n < 2; ++n) {
      auto c = withWitness;
      if (m)
        c.insert("swift_metatype_table");
      if (n)
        c.insert("swift_normalized_table");
      if (names == c)
        return true;
    }
  return false;
}

std::vector<emit::Record> imageRecordsFromFamily(const Family &family) {
  Span data = family.main().bytes();
  uint64_t imageoff = data.u32(448), count = data.u32(452), textoff = data.u64(136), textCount = data.u64(144);
  require(count == textCount && count == family.images.size(), "image-counts-differ");
  bool wide = family.main().headerSize == 568;
  std::vector<emit::Record> records;
  records.reserve(count);
  for (uint64_t i = 0; i < count; ++i) {
    Span img = data.sub(imageoff + 32 * i, 32), txt = data.sub(add(textoff, 32 * i), 32);
    emit::Record r{family.images[i].path, img.u64(0), img.u64(8), img.u64(16), {}, txt.u32(24), img.u32(28)};
    std::memcpy(r.uuid.data(), txt.data, 16);
    require(r.address == txt.u64(16) && r.address == family.images[i].address && (r.word == 0 || wide),
            "image-text-identity", r.path);
    records.push_back(std::move(r));
  }
  return records;
}

bool inSigned32(uint64_t target, uint64_t base) {
  int64_t diff = static_cast<int64_t>(target - base);
  return diff >= -(1ll << 31) && diff < (1ll << 31);
}

void writeU32(std::string &buf, size_t off, uint32_t v) { std::memcpy(buf.data() + off, &v, 4); }
void writeU64(std::string &buf, size_t off, uint64_t v) { std::memcpy(buf.data() + off, &v, 8); }

} // namespace

MetadataLayout parseAndValidateLayout(const json::Value &doc, const Family &family, const json::Value &plan) {
  require(doc.at("schema").u64() == 1, "metadata-schema");
  MetadataLayout out;
  out.finalImages = uint32_t(doc.at("final_images").u64());
  out.finalSubcaches = uint32_t(doc.at("final_subcaches").u64());
  out.subcacheSuffix = doc.at("subcache_suffix").str();
  out.prefixSize = doc.at("prefix_size").u64();
  out.legacyObjcRoot = doc.at("legacy_objc_root").u64();
  out.selectorBase = doc.at("selector_base").u64();
  require(out.finalImages == family.images.size() && out.finalSubcaches == family.files.size(), "metadata-counts-differ");
  char expectedSuffix[16];
  std::snprintf(expectedSuffix, sizeof expectedSuffix, ".%02zu", family.files.size());
  require(out.subcacheSuffix == expectedSuffix, "metadata-suffix-differs");

  const auto &rows = doc.at("mappings").list();
  require(rows.size() == 3, "metadata-mapping-count");
  std::vector<std::pair<uint64_t, uint64_t>> occupied;
  for (const auto &f : family.files)
    for (const auto &m : f->mappings)
      occupied.push_back({m.address, add(m.address, m.size)});
  for (const auto &r : plan.at("preserved_nonfile_reservations").list())
    occupied.push_back({r.at("address").u64(), add(r.at("address").u64(), r.at("size").u64())});
  uint64_t regStart = plan.at("shared_region").at("start").u64();
  uint64_t regSize = plan.at("shared_region").at("size").u64();
  uint64_t maxSlide = plan.at("shared_region").at("max_slide").u64();
  const uint32_t wantProt[3] = {5, 3, 1};
  for (size_t i = 0; i < 3; ++i) {
    LayoutMapping m{rows[i].at("address").u64(), rows[i].at("size").u64(), rows[i].at("file_offset").u64(),
                    uint32_t(rows[i].at("maximum").u64()), uint32_t(rows[i].at("initial").u64()),
                    uint32_t(rows[i].at("flags").u64())};
    require(m.maximum == wantProt[i] && m.initial == wantProt[i] && m.flags == 0, "metadata-mapping-protections");
    require(m.size > 0 && (m.address % 4096) == 0 && (m.size % 4096) == 0 && (m.fileOffset % 4096) == 0,
            "metadata-mapping-alignment");
    if (i == 0)
      require(m.fileOffset == 0 && m.size == out.prefixSize, "metadata-header-extent");
    else
      require(m.fileOffset == add(out.mappings[i - 1].fileOffset, out.mappings[i - 1].size) &&
                  m.address >= add(out.mappings[i - 1].address, out.mappings[i - 1].size),
              "metadata-mapping-order");
    require(m.address >= regStart && add(add(m.address, m.size), maxSlide) <= add(regStart, regSize),
            "metadata-exceeds-shared-region");
    for (auto [s, e] : occupied)
      require(!(m.address < e && s < add(m.address, m.size)), "metadata-overlaps-existing");
    out.mappings.push_back(m);
  }

  std::map<std::string_view, uint64_t> current;
  for (const auto &img : family.images)
    current[img.path] = img.address;
  for (const auto &p : plan.at("providers").list()) {
    auto it = current.find(p.at("path").str());
    require(it != current.end() && it->second == p.at("placement").at("provider_header_address").u64(),
            "provider-header-moved");
  }

  std::set<std::string> slotNames;
  std::vector<std::pair<uint64_t, uint64_t>> intervals;
  for (const auto &[k, v] : doc.dict().members()) {
    if (v.kind() != json::Value::Dict || v.dict().size() != 2 || !v.find("address") || !v.find("reserve"))
      continue;
    Slot s{v.at("address").u64(), v.at("reserve").u64()};
    require(s.reserve > 0 && (s.address % 8) == 0, "invalid-metadata-slot", k);
    slotNames.insert(k);
    out.slots[k] = s;
    intervals.push_back({s.address, add(s.address, s.reserve)});
    const LayoutMapping *owner = nullptr;
    for (const auto &m : out.mappings)
      if (cache::within(m.address, m.size, s.address, s.reserve)) {
        require(!owner, "metadata-slot-multiple-mappings", k);
        owner = &m;
      }
    require(owner != nullptr, "metadata-slot-outside-mappings", k);
    uint32_t want = (k == "swift_runtime_code") ? 5u : (kWritableSlots.count(k) ? 3u : 1u);
    require(owner->initial == want, "metadata-slot-protection", k);
  }
  require(validSlotSet(slotNames), "metadata-slot-contract");
  std::sort(intervals.begin(), intervals.end());
  for (size_t i = 0; i + 1 < intervals.size(); ++i)
    require(intervals[i].second <= intervals[i + 1].first, "metadata-slots-overlap");

  Span mainBytes = family.main().bytes();
  uint32_t tproOff = mainBytes.u32(512), tproCount = mainBytes.u32(516);
  for (uint32_t i = 0; i < tproCount; ++i) {
    uint64_t a = mainBytes.u64(tproOff + 16ull * i), n = mainBytes.u64(tproOff + 16ull * i + 8);
    for (auto [s, e] : intervals)
      require(!(s < add(a, n) && a < e), "metadata-slot-overlaps-tpro");
  }
  for (const char *name : {"selector", "class", "protocol", "ro", "rw"})
    require(inSigned32(out.slots.at(name).address, out.legacyObjcRoot), "objc-legacy-root-range", name);
  const Slot &selNames = out.slots.at("selector_names");
  require(inSigned32(selNames.address, out.selectorBase) &&
              static_cast<int64_t>(add(selNames.address, selNames.reserve) - out.selectorBase) <= (1ll << 31),
          "selector-pool-range");

  uint64_t poolSize = 0;
  for (const auto &img : family.images)
    poolSize += img.path.size() + 1;
  out.headerUsedEnd = family.main().headerSize + 3ull * (32 + 56) + 64ull * family.images.size() + poolSize;
  require(out.headerUsedEnd <= out.prefixSize, "metadata-image-lists-exceed-prefix");
  if (auto it = out.slots.find("swift_runtime_code"); it != out.slots.end())
    require(add(out.mappings[0].address, out.headerUsedEnd) <= it->second.address, "witness-overlaps-image-lists");
  return out;
}

uint64_t slotFileOffset(const MetadataLayout &layout, const std::string &name, uint64_t size, uint64_t alignment) {
  auto it = layout.slots.find(name);
  require(it != layout.slots.end() && size > 0, "unknown-slot-or-empty", name);
  require(alignment > 0 && (alignment & (alignment - 1)) == 0, "invalid-blob-alignment");
  require(size <= it->second.reserve && (it->second.address % alignment) == 0, "blob-exceeds-reservation", name);
  const LayoutMapping *match = nullptr;
  for (const auto &m : layout.mappings)
    if (cache::within(m.address, m.size, it->second.address, size)) {
      require(!match, "metadata-blob-multiple-mappings", name);
      match = &m;
    }
  require(match != nullptr, "metadata-blob-outside-mapping", name);
  return match->fileOffset + (it->second.address - match->address);
}

std::vector<PagePlan> planPointerPages(const Family &family, const std::vector<cache::FamilySlide> &slides,
                                       const std::vector<PointerEdit> &edits) {
  std::map<uint64_t, PointerEdit> merged;
  for (const auto &e : edits) {
    require((e.address % 4) == 0 && (e.address % 4096) <= 4088, "unaligned-pointer-edit");
    auto [it, inserted] = merged.emplace(e.address, e);
    if (!inserted) {
      const auto &o = it->second;
      require(o.expected == e.expected && o.target == e.target && o.memberBefore == e.memberBefore &&
                  o.memberAfter == e.memberAfter,
              "conflicting-pointer-edits");
    }
  }
  std::map<size_t, std::map<uint32_t, std::vector<std::pair<uint64_t, PointerEdit>>>> grouped;
  for (const auto &[addr, e] : merged) {
    size_t match = SIZE_MAX;
    for (size_t i = 0; i < slides.size(); ++i) {
      const auto &m = family.files[slides[i].file]->mappings[slides[i].mapping];
      if (cache::within(m.address, m.size, addr, 8)) {
        require(match == SIZE_MAX, "ambiguous-slide-mapping");
        match = i;
      }
    }
    require(match != SIZE_MAX, "pointer-edit-no-slide-mapping");
    const auto &m = family.files[slides[match].file]->mappings[slides[match].mapping];
    uint64_t off = addr - m.address;
    grouped[match][uint32_t(off / 4096)].push_back({off, e});
  }

  std::vector<PagePlan> plans;
  for (const auto &[slideIdx, pages] : grouped) {
    const auto &fs = slides[slideIdx];
    const auto &m = family.files[fs.file]->mappings[fs.mapping];
    Span fileBytes = family.files[fs.file]->bytes();
    for (const auto &[pageIdx, pageEdits] : pages) {
      uint64_t begin = uint64_t(pageIdx) * 4096;
      Span original = fileBytes.sub(fs.info.mappingOffset + begin, 4096);
      std::map<uint64_t, uint64_t> origMembers, members, fixed;
      fs.info.page(pageIdx, [&](uint64_t off, uint64_t raw) {
        origMembers[off] = raw;
        members[off] = fs.info.decode(raw);
      });
      std::set<uint64_t> touched;
      for (const auto &[off, e] : pageEdits) {
        require(off >= begin && off <= begin + 4088 && (off % 4) == 0, "pointer-edit-outside-page");
        require(touched.insert(off).second, "duplicate-page-pointer-edit");
        bool isMember = members.count(off) != 0;
        require(isMember == e.memberBefore, "pointer-membership-differs");
        uint64_t cur = isMember ? members[off] : original.u64(off - begin);
        require(cur == e.expected, "decoded-pointer-differs");
        if (e.memberAfter)
          members[off] = e.target;
        else {
          members.erase(off);
          fixed[off] = e.target;
        }
      }
      std::vector<uint64_t> order;
      order.reserve(members.size());
      for (const auto &[off, _] : members)
        order.push_back(off);
      for (size_t i = 0; i + 1 < order.size(); ++i)
        require(order[i] + 8 <= order[i + 1], "new-slide-members-overlap");
      for (uint64_t a : order)
        for (const auto &[f, _] : fixed)
          require(!(a < f + 8 && f < a + 8), "fixed-overlaps-slide-member");

      std::vector<uint8_t> edited(original.data, original.data + 4096);
      for (size_t i = 0; i < order.size(); ++i) {
        uint64_t off = order[i], target = members[off];
        uint64_t value = target ? (target - fs.info.valueAdd) : 0;
        require((!target || value != 0) && (value & fs.info.deltaMask) == 0, "target-not-representable-v2");
        uint64_t delta = (i + 1 < order.size()) ? (order[i + 1] - off) : 0;
        uint64_t bits = delta << fs.info.deltaShift;
        require((bits & ~fs.info.deltaMask) == 0, "slide-delta-not-representable");
        uint64_t encoded = value | bits;
        std::memcpy(edited.data() + (off - begin), &encoded, 8);
      }
      for (const auto &[off, val] : fixed)
        std::memcpy(edited.data() + (off - begin), &val, 8);

      PagePlan plan;
      plan.file = fs.file;
      plan.mapping = fs.mapping;
      plan.page = pageIdx;
      plan.oldStart = fs.info.start(pageIdx);
      plan.newStart = order.empty() ? uint16_t(0x4000) : uint16_t((order[0] - begin) / 4);
      std::set<uint64_t> allOffsets;
      for (const auto &[o, _] : origMembers)
        allOffsets.insert(o);
      for (const auto &[o, _] : members)
        allOffsets.insert(o);
      for (const auto &[o, _] : fixed)
        allOffsets.insert(o);
      for (uint64_t off : allOffsets) {
        uint64_t at = off - begin;
        if (std::memcmp(original.data + at, edited.data() + at, 8) != 0) {
          plan.writes.push_back({m.address + off,
                                 std::string(reinterpret_cast<const char *>(original.data + at), 8),
                                 std::string(reinterpret_cast<const char *>(edited.data() + at), 8),
                                 "pointer-page"});
        }
      }
      plans.push_back(std::move(plan));
    }
  }
  return plans;
}

std::vector<ByteEdit> checkByteEdits(const Family &family, std::vector<ByteEdit> edits) {
  std::map<std::pair<uint64_t, size_t>, ByteEdit> unique;
  for (auto &e : edits) {
    require(!e.before.empty() && e.before.size() == e.after.size(), "invalid-byte-edit");
    auto key = std::make_pair(e.address, e.before.size());
    auto [it, inserted] = unique.emplace(key, std::move(e));
    if (!inserted)
      require(it->second.before == e.before && it->second.after == e.after, "conflicting-byte-edits");
  }
  std::vector<ByteEdit> result;
  result.reserve(unique.size());
  for (auto &[_, e] : unique)
    result.push_back(std::move(e));
  for (size_t i = 0; i + 1 < result.size(); ++i)
    require(add(result[i].address, result[i].before.size()) <= result[i + 1].address, "overlapping-byte-edits");
  for (const auto &e : result)
    require(family.read(e.address, e.before.size()).equals(Span(e.before)), "byte-edit-source-mismatch");
  return result;
}

void checkSmallMethodTypes(const Family &candidate, uint64_t selectorBase, uint64_t address, Span before) {
  Span cur = candidate.read(address, 8);
  uint32_t flags = cur.u32(0), count = cur.u32(4), oldFlags = before.u32(0), oldCount = before.u32(4);
  require((flags & 0x80000000u) != 0 && (flags & 0x20000000u) != 0 && count == oldCount, "small-list-not-stock-form");
  Span after = candidate.read(address, 8 + 12ull * count);
  auto decode = [&](Span data, bool cached) {
    std::map<uint64_t, uint64_t> out;
    for (uint32_t i = 0; i < count; ++i) {
      uint64_t entry = address + 8 + 12ull * i;
      int32_t types = static_cast<int32_t>(data.u32(8 + 12ull * i + 4));
      int32_t imp = static_cast<int32_t>(data.u32(8 + 12ull * i + 8));
      uint64_t typesAddr = cached ? (selectorBase + uint32_t(types)) : uint64_t(int64_t(entry + 4) + int64_t(types));
      uint64_t impAddr = uint64_t(int64_t(entry + 8) + int64_t(imp));
      out[impAddr] = typesAddr;
    }
    return out;
  };
  auto bMap = decode(before, (oldFlags & 0x20000000u) != 0);
  auto aMap = decode(after, true);
  require(bMap.size() == aMap.size(), "small-list-imps-differ");
  for (const auto &[imp, afterTypes] : aMap) {
    auto it = bMap.find(imp);
    require(it != bMap.end(), "small-list-imps-differ");
    require(candidate.cstringAt(it->second, 4096) == candidate.cstringAt(afterTypes, 4096),
            "small-method-types-readback-differs");
  }
}

cache::Written writeMetadataSubcache(const std::string &metaPath, const Family &family, const MetadataLayout &layout,
                                     const std::vector<Blob> &blobs, const std::vector<NewPointer> &fields,
                                     unsigned threads, const std::vector<emit::Record> *overrideRecords) {
  const auto &rows = layout.mappings;
  uint64_t limit = add(rows[2].fileOffset, rows[2].size);
  std::string identifier = cache::inspectSignature(family.main().bytes(), false).identifier;
  uint64_t sigSize = cache::signatureGeometry(limit, identifier).size;

  // Header + mappings + slide mappings + non-compact image lists in Mapping 0.
  auto ownedRecords = overrideRecords ? std::vector<emit::Record>{} : imageRecordsFromFamily(family);
  const auto &records = overrideRecords ? *overrideRecords : ownedRecords;
  uint32_t header = family.main().headerSize;
  uint32_t slideTable = header + 32 * 3;
  uint32_t imagesOff = slideTable + 56 * 3;
  uint32_t textOff = imagesOff + uint32_t(records.size()) * 32;
  uint32_t stringsOff = textOff + uint32_t(records.size()) * 32;
  emit::Bytes hdr(layout.headerUsedEnd);
  Span mainBytes = family.main().bytes();
  hdr.put(0, Span(std::string_view("dyld_v1  x86_64\0", 16)));
  for (auto [off, len] : std::array<std::pair<uint64_t, uint64_t>, 4>{{{104, 8}, {216, 8}, {364, 12}, {456, 4}}})
    hdr.put(off, mainBytes.sub(off, len));
  if (header > 552)
    hdr.put(552, mainBytes.sub(552, header - 552));
  hdr.u32(16, header), hdr.u32(20, 3);
  hdr.u64(40, limit), hdr.u64(48, sigSize);
  hdr.u64(224, rows[0].address);
  hdr.u32(312, slideTable), hdr.u32(316, 3);
  for (size_t i = 0; i < 3; ++i) {
    uint64_t m = header + 32 * i, s = slideTable + 56 * i;
    hdr.u64(m, rows[i].address), hdr.u64(m + 8, rows[i].size), hdr.u64(m + 16, rows[i].fileOffset);
    hdr.u32(m + 24, rows[i].maximum), hdr.u32(m + 28, rows[i].initial);
    hdr.u64(s, rows[i].address), hdr.u64(s + 8, rows[i].size), hdr.u64(s + 16, rows[i].fileOffset);
    hdr.u64(s + 24, 0), hdr.u64(s + 32, 0), hdr.u64(s + 40, rows[i].flags);
    hdr.u32(s + 48, rows[i].maximum), hdr.u32(s + 52, rows[i].initial);
  }
  uint64_t endStrings = emit::writeImageLists(hdr, 0, records, imagesOff, textOff, stringsOff, layout.prefixSize,
                                              limit + sigSize, false);
  require(endStrings == layout.headerUsedEnd, "metadata-header-end-differs");
  hdr.u32(448, imagesOff), hdr.u32(452, records.size());
  hdr.u64(136, textOff), hdr.u64(144, records.size());
  hdr.u32(392, stringsOff), hdr.u32(396, 0);
  hdr.u32(512, stringsOff), hdr.u32(516, 0);

  // Materialize only Mapping 1 (rw, ~28 MB) in RAM for v2 slide encoding; stream Mapping 0/2 blobs via Content.
  const LayoutMapping &rw = rows[1];
  std::vector<uint8_t> rwBuf(rw.size, 0);
  std::vector<std::pair<uint64_t, uint64_t>> intervals;
  intervals.reserve(blobs.size());
  std::vector<std::pair<uint64_t, Span>> directBlobs;
  for (const auto &b : blobs) {
    auto it = layout.slots.find(b.reservation);
    require(it != layout.slots.end(), "unknown-blob-reservation", b.reservation);
    const Slot &slot = it->second;
    require(cache::within(slot.address, slot.reserve, b.address, b.data.size()), "metadata-blob-escapes-slot",
            b.reservation);
    uint64_t rel = b.address - slot.address;
    uint64_t off = slotFileOffset(layout, b.reservation, rel + b.data.size()) + rel;
    intervals.push_back({off, off + b.data.size()});
    if (off >= rw.fileOffset && off + b.data.size() <= rw.fileOffset + rw.size)
      std::memcpy(rwBuf.data() + (off - rw.fileOffset), b.data.data(), b.data.size());
    else
      directBlobs.push_back({off, Span(b.data)});
  }
  std::sort(intervals.begin(), intervals.end());
  for (size_t i = 0; i + 1 < intervals.size(); ++i)
    require(intervals[i].second <= intervals[i + 1].first, "metadata-blobs-overlap");

  // Encode new_pointer_fields into rwBuf with v2 slide chains and roundtrip-check.
  uint32_t numPages = uint32_t(rw.size / 4096);
  std::vector<uint16_t> starts(numPages, 0x4000);
  std::map<uint32_t, std::vector<uint64_t>> pages;
  std::map<uint64_t, uint64_t> targets;
  for (const auto &f : fields) {
    require(cache::within(rw.address, rw.size, f.address, 8) && (f.address % 4) == 0 && (f.address % 4096) <= 4088,
            "new-metadata-pointer-bounds");
    require(f.target > 0 && targets.emplace(f.address, f.target).second, "duplicate-or-null-metadata-pointer");
    pages[uint32_t((f.address - rw.address) / 4096)].push_back(f.address);
  }
  const uint64_t base = family.base, mask = 0x00ffff0000000000ull;
  for (auto &[pageIdx, addrs] : pages) {
    std::sort(addrs.begin(), addrs.end());
    starts[pageIdx] = uint16_t((addrs[0] - rw.address - uint64_t(pageIdx) * 4096) / 4);
    for (size_t i = 0; i < addrs.size(); ++i) {
      uint64_t addr = addrs[i], off = addr - rw.address;
      uint64_t cur = 0;
      std::memcpy(&cur, rwBuf.data() + off, 8);
      require(cur == 0, "new-pointer-field-not-zero");
      uint64_t target = targets[addr];
      require(target > base, "new-metadata-target-below-base");
      uint64_t value = target - base;
      require((value & mask) == 0, "new-metadata-target-not-representable");
      uint64_t delta = (i + 1 < addrs.size()) ? (addrs[i + 1] - addr) : 0;
      require(delta == 0 || delta >= 8, "new-metadata-pointer-overlap");
      uint64_t encoded = value | (delta << 38);
      std::memcpy(rwBuf.data() + off, &encoded, 8);
    }
  }

  std::string slideBlock(40 + 2ull * numPages, '\0');
  writeU32(slideBlock, 0, 2);
  writeU32(slideBlock, 4, 4096);
  writeU32(slideBlock, 8, 40);
  writeU32(slideBlock, 12, numPages);
  writeU64(slideBlock, 24, mask);
  writeU64(slideBlock, 32, base);
  std::memcpy(slideBlock.data() + 40, starts.data(), 2ull * numPages);
  uint64_t slideOff = slotFileOffset(layout, "slide_info", slideBlock.size());
  hdr.u64(slideTable + 56 + 24, slideOff);
  hdr.u64(slideTable + 56 + 32, slideBlock.size());

  cache::SlideInfo reader(Span(slideBlock), Span(rwBuf.data(), rwBuf.size()), 0, rw.size);
  std::map<uint64_t, uint64_t> decoded;
  for (uint32_t p = 0; p < numPages; ++p)
    reader.page(p, [&](uint64_t off, uint64_t raw) { decoded[rw.address + off] = reader.decode(raw); });
  require(decoded == targets, "new-metadata-slide-roundtrip-differs");

  cache::Content content(limit);
  content.overlay(0, hdr.span());
  content.overlay(rw.fileOffset, Span(rwBuf.data(), rwBuf.size()));
  content.overlay(slideOff, Span(slideBlock));
  for (const auto &[off, bytes] : directBlobs)
    content.overlay(off, bytes);
  content.seal();
  cache::WriteOptions opt;
  opt.threads = threads;
  opt.hashOnWrite = true;
  opt.stopping = [] { return hao_stopping(); };
  opt.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
  return cache::writeSigned(metaPath, content, identifier, rows[0].size, opt);
}

AssembleResult assembleFamily(const Family &family, const json::Value &plan, const MetadataLayout &layout,
                              const AssembleInput &in, const std::string &outDir, unsigned threads) {
  // Check final path trie preserves all existing aliases and canonical image indexes.
  auto expectedAliases = cache::readPathTrie(family.pathTrie(), uint32_t(family.images.size()));
  for (uint32_t i = 0; i < family.images.size(); ++i) {
    auto it = expectedAliases.find(family.images[i].path);
    require(it == expectedAliases.end() || it->second == i, "structural-alias-collides");
    expectedAliases[family.images[i].path] = i;
  }
  require(cache::readPathTrie(Span(in.pathTrie), uint32_t(family.images.size())) == expectedAliases,
          "final-path-trie-differs");

  auto slides = cache::familySlides(family);
  auto pagePlans = planPointerPages(family, slides, in.pointerEdits);
  std::vector<ByteEdit> allByteEdits = in.byteEdits;
  for (const auto &pp : pagePlans)
    for (const auto &w : pp.writes)
      allByteEdits.push_back(w);
  auto checked = checkByteEdits(family, std::move(allByteEdits));

  std::vector<Blob> allBlobs = in.blobs;
  allBlobs.push_back({"patch_table", layout.slots.at("patch_table").address, in.patchTable});
  allBlobs.push_back({"path_trie", layout.slots.at("path_trie").address, in.pathTrie});

  fs::path out(outDir);
  AssembleResult res;
  res.metadataName = family.main().name() + layout.subcacheSuffix;
  res.byteEdits = checked.size();
  res.pointerPages = pagePlans.size();
  res.pointerRequests = in.pointerEdits.size();
  res.newMetadataPointers = in.newPointerFields.size();
  res.blobCount = allBlobs.size();
  res.smallMethodListsChecked = in.smallMethodLists.size();

  // Group checked byte edits and changed slide-start words by file.
  std::map<size_t, std::vector<std::pair<uint64_t, std::string>>> fileOverlays;
  for (const auto &e : checked) {
    auto loc = family.locate(e.address, e.before.size());
    fileOverlays[loc.file].emplace_back(loc.offset, e.after);
  }
  for (const auto &pp : pagePlans) {
    if (pp.oldStart == pp.newStart)
      continue;
    uint64_t infoOff = family.files[pp.file]->slides[pp.mapping].offset;
    uint64_t at = infoOff + 40 + 2ull * pp.page;
    require(family.files[pp.file]->bytes().u16(at) == pp.oldStart, "slide-start-source-drift");
    fileOverlays[pp.file].emplace_back(at, packLE<uint16_t>(pp.newStart));
  }

  // Write the fresh metadata subcache (.33).
  res.metadataWritten = writeMetadataSubcache((out / res.metadataName).string(), family, layout, allBlobs,
                                              in.newPointerFields, threads);

  // Write changed subcaches (.01..32) signed (reusing verified pages) and clone unchanged ones.
  static const uint8_t zero16[16] = {};
  std::map<size_t, std::array<uint8_t, 16>> newUuids;
  for (size_t i = 1; i < family.files.size(); ++i) {
    worker::running();
    const auto &src = *family.files[i];
    fs::path dst = out / src.name();
    auto it = fileOverlays.find(i);
    if (it == fileOverlays.end()) {
      worker::cloneFile(src.file.path, dst.string());
      continue;
    }
    cache::Content content(src.signatureOffset);
    content.source(0, src.bytes().sub(0, src.signatureOffset));
    content.overlay(88, Span(zero16, 16));
    for (const auto &[off, bytes] : it->second)
      content.overlay(off, Span(bytes));
    content.seal();
    cache::WriteOptions opt;
    opt.threads = threads;
    opt.hashOnWrite = true;
    opt.original = &src.file;
    opt.stopping = [] { return hao_stopping(); };
    opt.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
    auto id = cache::inspectSignature(src.bytes(), false).identifier;
    auto w = cache::writeSigned(dst.string(), content, id, src.mappings[0].size, opt);
    newUuids[i] = w.uuid;
    res.signatures[src.name()] = w;
    res.changedFiles.push_back(src.name());
  }

  // Rebuild main header subcache table (+1 entry for .33), shifted added paths, patch_table & path_trie pointers.
  const auto &mainSrc = family.main();
  Span mb = mainSrc.bytes();
  uint32_t suboff = mb.u32(392), oldCount = mb.u32(396);
  uint32_t count = uint32_t(family.files.size());
  require(oldCount == count - 1, "structural-subcache-count");
  uint32_t imageoff = mb.u32(448);
  uint64_t textoff = mb.u64(136);
  size_t addCount = plan.at("path_trie").at("additions").list().size();
  size_t origImages = family.images.size() - addCount;
  uint64_t extEnd = plan.at("main_updates").at("extension_end").u64();

  std::string subAndPaths(count * 56ull, '\0');
  std::memcpy(subAndPaths.data(), mb.at(suboff, oldCount * 56ull), oldCount * 56ull);
  for (size_t i = 1; i < family.files.size(); ++i) {
    if (auto it = newUuids.find(i); it != newUuids.end())
      std::memcpy(subAndPaths.data() + (i - 1) * 56, it->second.data(), 16);
  }
  std::memcpy(subAndPaths.data() + oldCount * 56ull, res.metadataWritten.uuid.data(), 16);
  uint64_t metaRelAddr = layout.mappings[0].address - family.base;
  std::memcpy(subAndPaths.data() + oldCount * 56ull + 16, &metaRelAddr, 8);
  require(layout.subcacheSuffix.size() < 32, "subcache-suffix-too-long");
  std::memcpy(subAndPaths.data() + oldCount * 56ull + 24, layout.subcacheSuffix.data(), layout.subcacheSuffix.size());

  std::string imgSlice(addCount * 32, '\0'), txtSlice(addCount * 32, '\0');
  if (addCount) {
    std::memcpy(imgSlice.data(), mb.at(imageoff + origImages * 32, addCount * 32), addCount * 32);
    std::memcpy(txtSlice.data(), mb.at(textoff + origImages * 32, addCount * 32), addCount * 32);
    for (size_t k = 0; k < addCount; ++k) {
      uint64_t cursor = suboff + subAndPaths.size();
      const std::string &path = family.images[origImages + k].path;
      require(cursor + path.size() + 1 <= extEnd, "expanded-subcache-path-overflow");
      subAndPaths.append(path);
      subAndPaths.push_back('\0');
      writeU32(imgSlice, k * 32 + 24, uint32_t(cursor));
      writeU32(txtSlice, k * 32 + 28, uint32_t(cursor));
    }
  }
  std::string hdrPatch(16, '\0'), hdrTrie(16, '\0'), hdrSub(8, '\0');
  writeU64(hdrPatch, 0, layout.slots.at("patch_table").address);
  writeU64(hdrPatch, 8, in.patchTable.size());
  writeU64(hdrTrie, 0, layout.slots.at("path_trie").address);
  writeU64(hdrTrie, 8, in.pathTrie.size());
  writeU32(hdrSub, 0, suboff);
  writeU32(hdrSub, 4, count);

  cache::Content mainContent(mainSrc.signatureOffset);
  mainContent.source(0, mb.sub(0, mainSrc.signatureOffset));
  mainContent.overlay(88, Span(zero16, 16));
  mainContent.overlay(152, Span(hdrPatch));
  mainContent.overlay(264, Span(hdrTrie));
  mainContent.overlay(392, Span(hdrSub));
  if (addCount) {
    mainContent.overlay(imageoff + origImages * 32, Span(imgSlice));
    mainContent.overlay(textoff + origImages * 32, Span(txtSlice));
  }
  mainContent.overlay(suboff, Span(subAndPaths));
  if (auto it = fileOverlays.find(0); it != fileOverlays.end())
    for (const auto &[off, bytes] : it->second)
      mainContent.overlay(off, Span(bytes));
  mainContent.seal();
  cache::WriteOptions opt;
  opt.threads = threads;
  opt.hashOnWrite = true;
  opt.original = &mainSrc.file;
  opt.stopping = [] { return hao_stopping(); };
  opt.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
  auto mainId = cache::inspectSignature(mb, false).identifier;
  res.signatures[mainSrc.name()] =
      cache::writeSigned((out / mainSrc.name()).string(), mainContent, mainId, mainSrc.mappings[0].size, opt);
  res.changedFiles.push_back(mainSrc.name());
  std::sort(res.changedFiles.begin(), res.changedFiles.end());

  // Independent readback verification on the assembled family.
  Family candidate((out / mainSrc.name()).string(), cache::Contract{layout.finalImages, layout.finalSubcaches});
  require(candidate.images.size() == family.images.size(), "assembled-image-graph-changed");
  for (size_t i = 0; i < family.images.size(); ++i)
    require(candidate.images[i].path == family.images[i].path && candidate.images[i].address == family.images[i].address,
            "assembled-image-graph-changed");
  std::vector<uint64_t> sortedPtrs;
  sortedPtrs.reserve(in.newPointerFields.size());
  for (const auto &f : in.newPointerFields)
    sortedPtrs.push_back(f.address);
  std::sort(sortedPtrs.begin(), sortedPtrs.end());
  for (const auto &b : allBlobs) {
    Span actual = candidate.read(b.address, b.data.size());
    if (b.reservation == "new_protocol" || b.reservation == "swift_metadata" || b.reservation == "swift_runtime_data") {
      std::string copy(reinterpret_cast<const char *>(actual.data), actual.size);
      auto lo = std::lower_bound(sortedPtrs.begin(), sortedPtrs.end(), b.address);
      for (; lo != sortedPtrs.end() && *lo + 8 <= b.address + b.data.size(); ++lo) {
        size_t rel = size_t(*lo - b.address);
        uint64_t srcWord = 0;
        std::memcpy(&srcWord, b.data.data() + rel, 8);
        require(srcWord == 0, "new-protocol-pointer-source-not-zero");
        std::memset(copy.data() + rel, 0, 8);
      }
      require(copy == b.data, "assembled-metadata-blob-differs", b.reservation);
    } else {
      require(actual.equals(Span(b.data)), "assembled-metadata-blob-differs", b.reservation);
    }
  }
  for (const auto &[addr, before] : in.smallMethodLists)
    checkSmallMethodTypes(candidate, layout.selectorBase, addr, Span(before));
  return res;
}

namespace {

json::Value readJsonFile(const fs::path &p) {
  cache::MappedFile mf(p.string());
  return json::parse(std::string_view(reinterpret_cast<const char *>(mf.bytes().data), mf.bytes().size));
}

std::string readPinnedBlob(const json::Value &row) {
  std::string data = cache::readFile(row.at("path").str(), 512ull << 20);
  require(data.size() == row.at("size").u64() && cache::Sha256::hexOf(Span(data)) == row.at("sha256").str(),
          "component-blob-drift", row.at("path").str());
  return data;
}

void appendPointerEdits(std::vector<PointerEdit> &dst, const json::Value &arr) {
  for (const auto &r : arr.list())
    dst.push_back({r.at("address").u64(), r.at("expected").u64(), r.at("target").u64(),
                   r.at("member_before").boolean(), r.at("member_after").boolean()});
}

void appendByteEdits(std::vector<ByteEdit> &dst, const json::Value &arr,
                     std::vector<std::pair<uint64_t, std::string>> *smallMethods = nullptr) {
  for (const auto &r : arr.list()) {
    std::string before = parseHex(r.at("before").str()), after = parseHex(r.at("after").str());
    std::string reason = r.find("reason") ? r.at("reason").str() : "";
    if (smallMethods && reason.rfind("canonical direct small methods", 0) == 0)
      smallMethods->emplace_back(r.at("address").u64(), before);
    dst.push_back({r.at("address").u64(), std::move(before), std::move(after), std::move(reason)});
  }
}

int run() {
  std::string manifestPath = hao_req_string("structural-manifest"), planPath = hao_req_string("plan"),
              allocPath = hao_req_string("allocation"), providerPath = hao_req_string("provider-objc"),
              globalPath = hao_req_string("global-objc"), patchPath = hao_req_string("patch-report"),
              lookupPath = hao_req_string("lookup-report"), swiftPath = hao_req_string_or("swift", "");
  int64_t threads = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range", nullptr);
  hao_phase_t phases[] = {{"assemble-load", "items", HAO_UNKNOWN, 3}, {"assemble-write", "bytes", HAO_UNKNOWN, 7}};
  hao_plan(phases, 2);
  return worker::guarded([&]() -> int {
    fs::path out = hao_out();
    require(fs::is_empty(out), "output-not-empty", out.string());
    struct Cleaner {
      fs::path dir;
      bool kept = false;
      ~Cleaner() {
        std::error_code ec;
        if (!kept)
          for (auto &e : fs::directory_iterator(dir, ec))
            fs::remove_all(e.path(), ec);
      }
    } cleaner{out};

    hao_phase("assemble-load");
    json::Value manifest = readJsonFile(manifestPath);
    fs::path structDir = fs::path(manifestPath).parent_path();
    std::string mainFile = manifest.at("original_files").list().at(0).at("file").str();
    uint32_t images = uint32_t(manifest.at("images").u64());
    uint32_t filesCount = uint32_t(manifest.at("original_files").list().size() + manifest.at("outputs").list().size());
    Family family((structDir / mainFile).string(), cache::Contract{images, filesCount - 1});

    json::Value plan = readJsonFile(planPath);
    json::Value allocDoc = readJsonFile(allocPath);
    require(allocDoc.at("provider_plan_sha256").str() == cache::MappedFile(planPath).sha256(), "plan-digest-differs");
    MetadataLayout layout = parseAndValidateLayout(allocDoc, family, plan);

    json::Value provider = readJsonFile(providerPath);
    json::Value globalDoc = readJsonFile(globalPath);
    json::Value patches = readJsonFile(patchPath);
    json::Value lookups = readJsonFile(lookupPath);
    std::string manifestSha = cache::MappedFile(manifestPath).sha256();
    std::string allocSha = cache::MappedFile(allocPath).sha256();
    std::string planSha = cache::MappedFile(planPath).sha256();
    require(provider.at("inputs").at("base_report_sha256").str() == manifestSha &&
                provider.at("inputs").at("allocation_sha256").str() == allocSha,
            "provider-recipe-input-differs");
    require(patches.at("provider_plan_sha256").str() == planSha && patches.at("allocation_sha256").str() == allocSha,
            "patch-inputs-differ");
    require(globalDoc.at("schema").u64() == 1 && provider.at("schema").u64() == 1 &&
                globalDoc.at("mode").str() == "global_objc_bootstrap" &&
                !globalDoc.at("final_publication_allowed").boolean(),
            "global-recipe-schema");
    require(globalDoc.at("inputs").at("provider").at("sha256").str() == cache::MappedFile(providerPath).sha256() &&
                globalDoc.at("inputs").at("allocation").at("sha256").str() == allocSha,
            "global-recipe-input-differs");

    AssembleInput in;
    for (const auto &r : globalDoc.at("blobs").list())
      in.blobs.push_back({r.at("reservation").str(), r.at("address").u64(), readPinnedBlob(r)});
    for (const auto &r : provider.at("blobs").list()) {
      std::string data = parseHex(r.at("data").str());
      require(data.size() == r.at("size").u64() && cache::Sha256::hexOf(Span(data)) == r.at("sha256").str(),
              "provider-blob-drift");
      in.blobs.push_back({r.at("reservation").str(), r.at("address").u64(), std::move(data)});
    }
    for (const auto &r : globalDoc.at("file_edits").list()) {
      uint64_t addr = r.at("address").u64(), sz = r.at("size").u64();
      Span before = family.read(addr, sz);
      require(cache::Sha256::hexOf(before) == r.at("expected_sha256").str(), "in-place-source-drift");
      in.byteEdits.push_back({addr, std::string(reinterpret_cast<const char *>(before.data), before.size),
                              readPinnedBlob(r), "file-edit"});
    }
    appendByteEdits(in.byteEdits, provider.at("byte_edits"), &in.smallMethodLists);
    appendByteEdits(in.byteEdits, globalDoc.at("byte_edits"));
    appendPointerEdits(in.pointerEdits, provider.at("pointer_edits"));
    appendPointerEdits(in.pointerEdits, globalDoc.at("pointer_edits"));
    for (const auto &r : provider.at("new_pointer_fields").list())
      in.newPointerFields.push_back({r.at("address").u64(), r.at("target").u64()});

    if (!swiftPath.empty()) {
      json::Value swift = readJsonFile(swiftPath);
      for (const auto &r : swift.at("blobs").list())
        in.blobs.push_back({r.at("reservation").str(), r.at("address").u64(), parseHex(r.at("data").str())});
      for (const auto &r : swift.at("new_pointer_fields").list())
        in.newPointerFields.push_back({r.at("address").u64(), r.at("target").u64()});
      appendPointerEdits(in.pointerEdits, swift.at("pointer_edits"));
      appendByteEdits(in.byteEdits, swift.at("byte_edits"));
    }

    json::Value patchPtrs = readJsonFile(fs::path(patchPath).parent_path() / "pointer-edits.json");
    for (const auto &r : patchPtrs.list())
      in.pointerEdits.push_back({r.at("location").u64(), r.at("expected_target").u64(), r.at("target_value").u64(), true,
                                 r.at("encoding").str() != "fixed_unslid_literal"});

    in.patchTable = cache::readFile((fs::path(patchPath).parent_path() / "patch-table.bin").string(), 512ull << 20);
    in.pathTrie = cache::readFile((fs::path(lookupPath).parent_path() / "path-trie.bin").string(), 64ull << 20);
    require(cache::Sha256::hexOf(Span(in.patchTable)) == patches.at("patch_table").at("sha256").str() &&
                in.patchTable.size() == patches.at("patch_table").at("size").u64(),
            "patch-table-drift");
    require(cache::Sha256::hexOf(Span(in.pathTrie)) == lookups.at("path_trie").at("sha256").str() &&
                in.pathTrie.size() == lookups.at("path_trie").at("size").u64(),
            "path-trie-drift");

    hao_phase("assemble-write");
    AssembleResult res = assembleFamily(family, plan, layout, in, out.string(), unsigned(threads));
    family.unchanged();

    json::Object rep;
    rep.set("schema", 1);
    rep.set("stage", "metadata-bootstrap");
    rep.set("images", images);
    rep.set("byte_edits", res.byteEdits);
    rep.set("pointer_pages", res.pointerPages);
    rep.set("decoded_pointer_requests", res.pointerRequests);
    rep.set("new_metadata_pointers", res.newMetadataPointers);
    rep.set("blob_count", res.blobCount);
    rep.set("small_method_lists_read_back", res.smallMethodListsChecked);
    rep.set("metadata_uuid", cache::hexBytes(res.metadataWritten.uuid.data(), 16));
    rep.set("main_uuid", cache::hexBytes(res.signatures.at(family.main().name()).uuid.data(), 16));
    worker::writeNew((out / "report.json").string(), json::dump(json::Value(std::move(rep))) + "\n");
    cleaner.kept = true;
    return hao_done();
  });
}

cache::Operation operation("assemble", run);

} // namespace
} // namespace assemble
