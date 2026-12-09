#include "swift_catalog.h"
#include "../core/macho.h"
#include "../worker.h"
#include <algorithm>
#include <cstring>
#include <unordered_set>
#include <zlib.h>

namespace metadata {

using cache::add;
using cache::Family;
using cache::Span;

namespace {

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

std::string formatUuid(const uint8_t b[16]) {
  char out[37];
  std::snprintf(out, sizeof out, "%02x%02x%02x%02x-%02x%02x-%02x%02x-%02x%02x-%02x%02x%02x%02x%02x%02x", b[0], b[1],
                b[2], b[3], b[4], b[5], b[6], b[7], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]);
  return out;
}

uint64_t rel32(const Family &family, uint64_t addr, bool indirect = false, const SwiftReferences *refs = nullptr) {
  int32_t off = family.read(addr, 4).i32(0);
  if (off == 0)
    return 0;
  int64_t adj = indirect ? (int64_t(off) & ~1ll) : int64_t(off);
  uint64_t tgt = adj >= 0 ? add(addr, uint64_t(adj)) : (addr - uint64_t(-adj));
  if (indirect && (off & 1)) {
    require(refs != nullptr, "swift-indirect-rel-no-refs");
    return refs->ptr(tgt);
  }
  return tgt;
}

enum Tag : uint8_t {
  kNull = 0,
  kFalse = 1,
  kTrue = 2,
  kUint = 3,
  kNeg = 4,
  kString = 5,
  kHex = 6,
  kList = 7,
  kDict = 8,
  kFloat = 9
};

struct BinReader {
  const uint8_t *data;
  size_t size, pos = 0;
  const Catalog *cat = nullptr;
  std::vector<std::vector<uint32_t>> shapes;

  uint64_t varint() {
    uint64_t r = 0;
    unsigned shift = 0;
    while (true) {
      require(pos < size && shift < 64, "swift-catalog-truncated-varint");
      uint8_t b = data[pos++];
      r |= uint64_t(b & 0x7fu) << shift;
      if ((b & 0x80u) == 0)
        return r;
      shift += 7;
    }
  }

  const uint8_t *take(size_t n) {
    require(n <= size - pos, "swift-catalog-truncated");
    const uint8_t *p = data + pos;
    pos += n;
    return p;
  }

  uint8_t tag() { return take(1)[0]; }

  uint32_t readStringIdx() {
    require(tag() == kString, "swift-catalog-expected-string");
    uint64_t idx = varint();
    require(idx < cat->strings.size(), "swift-catalog-bad-string-idx");
    return uint32_t(idx);
  }

  int64_t readInt() {
    uint8_t t = tag();
    if (t == kUint)
      return int64_t(varint());
    if (t == kNeg)
      return -int64_t(varint()) - 1;
    cache::refuse("swift-catalog-expected-int");
  }

  bool readBool() {
    uint8_t t = tag();
    require(t == kFalse || t == kTrue, "swift-catalog-expected-bool");
    return t == kTrue;
  }

  std::string readRawBytes() {
    uint8_t t = tag();
    if (t == kHex) {
      uint64_t n = varint();
      const uint8_t *p = take(n);
      return std::string(reinterpret_cast<const char *>(p), n);
    }
    if (t == kString) {
      uint64_t idx = varint();
      require(idx < cat->strings.size(), "swift-catalog-bad-hex-string");
      const std::string &h = cat->strings[idx];
      require((h.size() & 1) == 0, "swift-catalog-bad-hex");
      std::string out(h.size() / 2, '\0');
      auto nib = [](char c) -> uint8_t {
        if (c >= '0' && c <= '9')
          return uint8_t(c - '0');
        if (c >= 'a' && c <= 'f')
          return uint8_t(c - 'a' + 10);
        if (c >= 'A' && c <= 'F')
          return uint8_t(c - 'A' + 10);
        cache::refuse("swift-catalog-bad-hex");
      };
      for (size_t i = 0; i < out.size(); ++i)
        out[i] = char((nib(h[2 * i]) << 4) | nib(h[2 * i + 1]));
      return out;
    }
    cache::refuse("swift-catalog-expected-bytes");
  }

  void skipValue(int depth = 0) {
    require(depth < 64, "swift-catalog-depth");
    uint8_t t = tag();
    switch (t) {
    case kNull:
    case kFalse:
    case kTrue:
      return;
    case kUint:
    case kNeg:
    case kString:
      varint();
      return;
    case kFloat:
      take(8);
      return;
    case kHex:
      take(varint());
      return;
    case kList: {
      uint64_t n = varint();
      for (uint64_t i = 0; i < n; ++i)
        skipValue(depth + 1);
      return;
    }
    case kDict: {
      uint64_t si = varint();
      require(si < shapes.size(), "swift-catalog-bad-shape");
      for (size_t i = 0; i < shapes[si].size(); ++i)
        skipValue(depth + 1);
      return;
    }
    default:
      cache::refuse("swift-catalog-bad-tag");
    }
  }

  CatalogRef readRef() {
    require(tag() == kDict, "swift-catalog-expected-ref-dict");
    uint64_t si = varint();
    require(si < shapes.size(), "swift-catalog-bad-shape");
    CatalogRef r;
    bool sawImage = false, sawOwned = false, sawLocal = false, sawScalar = false, sawCount = false;
    for (uint32_t kIdx : shapes[si]) {
      std::string_view k = cat->strings[kIdx];
      if (k == "image") {
        r.s0 = readStringIdx();
        sawImage = true;
      } else if (k == "segment") {
        r.s1 = readStringIdx();
      } else if (k == "section") {
        r.s2 = readStringIdx();
      } else if (k == "image_uuid") {
        r.s3 = readStringIdx();
      } else if (k == "offset") {
        r.val = readInt();
      } else if (k == "executable") {
        r.executable = readBool();
      } else if (k == "owned") {
        r.s0 = readStringIdx();
        sawOwned = true;
      } else if (k == "addend") {
        r.val = readInt();
        r.hasAddend = true;
      } else if (k == "local") {
        r.val = readInt();
        sawLocal = true;
      } else if (k == "scalar") {
        r.val = readInt();
        sawScalar = true;
      } else if (k == "count") {
        r.val = readInt();
        sawCount = true;
      } else {
        cache::refuse("swift-catalog-unknown-ref-key", std::string(k));
      }
    }
    if (sawImage)
      r.kind = CatalogRef::Section;
    else if (sawOwned)
      r.kind = CatalogRef::Owned;
    else if (sawLocal)
      r.kind = CatalogRef::Local;
    else if (sawScalar)
      r.kind = CatalogRef::Scalar;
    else if (sawCount)
      r.kind = CatalogRef::Count;
    else
      cache::refuse("swift-catalog-empty-ref");
    return r;
  }

  CatalogPointer readPointer() {
    require(tag() == kDict, "swift-catalog-expected-ptr-dict");
    uint64_t si = varint();
    require(si < shapes.size(), "swift-catalog-bad-shape");
    CatalogPointer p;
    for (uint32_t kIdx : shapes[si]) {
      std::string_view k = cat->strings[kIdx];
      if (k == "offset")
        p.offset = uint32_t(readInt());
      else if (k == "ref")
        p.ref = readRef();
      else
        skipValue();
    }
    return p;
  }

  CatalogRecord readRecord() {
    require(tag() == kDict, "swift-catalog-expected-rec-dict");
    uint64_t si = varint();
    require(si < shapes.size(), "swift-catalog-bad-shape");
    CatalogRecord rec;
    for (uint32_t kIdx : shapes[si]) {
      std::string_view k = cat->strings[kIdx];
      if (k == "id")
        rec.id = readStringIdx();
      else if (k == "name")
        rec.name = readStringIdx();
      else if (k == "owner")
        rec.owner = readStringIdx();
      else if (k == "record_kind")
        rec.recordKind = readStringIdx();
      else if (k == "type_arguments")
        rec.typeArguments = int32_t(readInt());
      else if (k == "metadata_offset")
        rec.metadataOffset = uint32_t(readInt());
      else if (k == "data")
        rec.data = readRawBytes();
      else if (k == "key") {
        require(tag() == kList, "swift-catalog-expected-key-list");
        uint64_t n = varint();
        rec.key.reserve(n);
        for (uint64_t i = 0; i < n; ++i)
          rec.key.push_back(readRef());
      } else if (k == "pointers") {
        require(tag() == kList, "swift-catalog-expected-ptr-list");
        uint64_t n = varint();
        rec.pointers.reserve(n);
        for (uint64_t i = 0; i < n; ++i)
          rec.pointers.push_back(readPointer());
      } else {
        skipValue();
      }
    }
    return rec;
  }
};

} // namespace

uint32_t Catalog::intern(std::string_view s) {
  auto it = stringIndex.find(s);
  if (it != stringIndex.end())
    return it->second;
  uint32_t idx = uint32_t(strings.size());
  strings.emplace_back(s);
  stringIndex.emplace(strings.back(), idx);
  return idx;
}

bool isConstructorKind(std::string_view k) {
  return k == "metatype" || k == "objc-class-wrapper" || k == "existential" || k == "function" || k == "tuple";
}

Catalog decodeSwiftCatalog(Span blob) {
  require(blob.size >= 88, "swift-catalog-truncated-header");
  require(std::memcmp(blob.data, "HAOSWCAT", 8) == 0, "swift-catalog-magic");
  uint32_t ver = blob.u32(8), hsz = blob.u32(12), flags = blob.u32(16), res = blob.u32(20);
  uint64_t storedSize = blob.u64(24), plainSize = blob.u64(32);
  require(ver == 1 && hsz == 88 && flags == 1 && res == 0, "swift-catalog-header");
  require(blob.size == 88 + storedSize && plainSize < (1ull << 31), "swift-catalog-size");
  Span stored = blob.sub(88, storedSize);
  auto digest = cache::Sha256::of(stored);
  require(std::memcmp(digest.data(), blob.at(56, 32), 32) == 0, "swift-catalog-digest");
  std::string hdrUuid = formatUuid(blob.at(40, 16));

  std::string plain(plainSize, '\0');
  uLongf destLen = uLongf(plainSize);
  int zrc = uncompress(reinterpret_cast<Bytef *>(plain.data()), &destLen, stored.data, uLong(stored.size));
  require(zrc == Z_OK && destLen == plainSize, "swift-catalog-inflate");

  Catalog cat;
  BinReader r{reinterpret_cast<const uint8_t *>(plain.data()), plain.size(), 0, &cat, {}};
  uint64_t nStrings = r.varint();
  require(nStrings < (1ull << 31), "swift-catalog-string-count");
  for (uint64_t i = 0; i < nStrings; ++i) {
    uint64_t n = r.varint();
    const uint8_t *p = r.take(n);
    cat.strings.emplace_back(reinterpret_cast<const char *>(p), n);
    cat.stringIndex.emplace(cat.strings.back(), uint32_t(i));
  }
  uint64_t nShapes = r.varint();
  require(nShapes < (1ull << 20), "swift-catalog-shape-count");
  r.shapes.resize(nShapes);
  for (uint64_t i = 0; i < nShapes; ++i) {
    uint64_t k = r.varint();
    r.shapes[i].reserve(k);
    for (uint64_t j = 0; j < k; ++j) {
      uint64_t sIdx = r.varint();
      require(sIdx < cat.strings.size(), "swift-catalog-shape-string");
      r.shapes[i].push_back(uint32_t(sIdx));
    }
  }

  require(r.tag() == kDict, "swift-catalog-root-dict");
  uint64_t rootShape = r.varint();
  require(rootShape < r.shapes.size(), "swift-catalog-root-shape");
  for (uint32_t kIdx : r.shapes[rootShape]) {
    std::string_view k = cat.strings[kIdx];
    if (k == "schema")
      cat.schema = uint32_t(r.readInt());
    else if (k == "kind")
      cat.kind = std::string(cat.str(r.readStringIdx()));
    else if (k == "source_cache_uuid")
      cat.sourceCacheUuid = std::string(cat.str(r.readStringIdx()));
    else if (k == "records") {
      require(r.tag() == kList, "swift-catalog-records-list");
      uint64_t n = r.varint();
      cat.records.reserve(n);
      for (uint64_t i = 0; i < n; ++i) {
        if ((i & 4095u) == 0)
          worker::running();
        cat.records.push_back(r.readRecord());
      }
    } else if (k == "witnesses") {
      require(r.tag() == kList, "swift-catalog-witnesses-list");
      uint64_t n = r.varint();
      cat.witnesses.reserve(n);
      for (uint64_t i = 0; i < n; ++i) {
        if ((i & 4095u) == 0)
          worker::running();
        cat.witnesses.push_back(r.readRecord());
      }
    } else {
      r.skipValue();
    }
  }
  require(r.pos == r.size, "swift-catalog-trailing");
  require(cat.kind == "swift-dependency-catalog" && cat.schema == 4, "swift-catalog-not-dependency");
  require(cat.sourceCacheUuid == hdrUuid, "swift-catalog-uuid-mismatch");
  return cat;
}

SwiftReferences::SwiftReferences(const Family &f) : family(f), base(f.base), slides(cache::familySlides(f)) {
  for (size_t i = 0; i < slides.size(); ++i) {
    const auto &m = f.files[slides[i].file]->mappings[slides[i].mapping];
    slideRanges.push_back({m.address, add(m.address, m.size), i});
  }
  std::sort(slideRanges.begin(), slideRanges.end(),
            [](const SlideRange &a, const SlideRange &b) { return a.lo < b.lo; });

  for (const auto &img : f.images) {
    auto cmds = cache::cachedCommands(f, img.address);
    std::string imgUuid;
    for (const auto &c : cmds)
      if (c.cmd == cache::LC_UUID) {
        imgUuid = cache::hexBytes(c.raw.at(8, 16), 16);
        break;
      }
    for (const auto &c : cmds) {
      if (c.cmd != cache::LC_SEGMENT_64)
        continue;
      size_t slen = 0;
      while (slen < 16 && c.raw.u8(8 + slen) != 0)
        ++slen;
      std::string segName(reinterpret_cast<const char *>(c.raw.data + 8), slen);
      uint64_t vmaddr = c.raw.u64(24), vmsize = c.raw.u64(32);
      if (vmsize && segName != "__PAGEZERO")
        segments.push_back({vmaddr, add(vmaddr, vmsize), segName});
      uint32_t prot = c.raw.u32(60), nsects = c.raw.u32(64);
      for (uint32_t i = 0; i < nsects; ++i) {
        Span sec = c.raw.sub(72 + 80ull * i, 80);
        uint64_t addr = sec.u64(32), sz = sec.u64(40);
        uint32_t stype = sec.u32(64) & 255u;
        if (!sz || stype == 1 || stype == 12 || stype == 18)
          continue;
        size_t n1 = 0, n2 = 0;
        while (n1 < 16 && sec.u8(n1) != 0)
          ++n1;
        while (n2 < 16 && sec.u8(16 + n2) != 0)
          ++n2;
        std::string secName(reinterpret_cast<const char *>(sec.data), n1);
        std::string sName(reinterpret_cast<const char *>(sec.data + 16), n2);
        ranges.push_back({addr, add(addr, sz), img.path, sName, secName, imgUuid, prot});
      }
    }
  }
  std::sort(ranges.begin(), ranges.end(), [](const SectionInfo &a, const SectionInfo &b) { return a.lo < b.lo; });
  for (size_t i = 0; i < ranges.size(); ++i)
    require(byIdentity.emplace(std::make_tuple(ranges[i].image, ranges[i].segment, ranges[i].section), i).second,
            "ambiguous-swift-section", ranges[i].section);
  std::sort(segments.begin(), segments.end(), [](const SegInfo &a, const SegInfo &b) { return a.lo < b.lo; });
}

uint64_t SwiftReferences::decode(const Catalog &cat, const CatalogRef &ref) const {
  if (ref.kind == CatalogRef::Scalar) {
    require(ref.val >= 0 && uint64_t(ref.val) < (1ull << 32), "swift-scalar-range");
    return add(base, uint64_t(ref.val));
  }
  if (ref.kind == CatalogRef::Count) {
    require(ref.val >= 0 && ref.val <= 63, "swift-pack-count-range");
    return add(base, uint64_t(ref.val));
  }
  require(ref.kind == CatalogRef::Section, "swift-ref-not-section");
  auto it = byIdentity.find({std::string(cat.str(ref.s0)), std::string(cat.str(ref.s1)), std::string(cat.str(ref.s2))});
  require(it != byIdentity.end(), "swift-section-missing", std::string(cat.str(ref.s0)));
  const auto &info = ranges[it->second];
  require(cat.str(ref.s3) == info.uuid, "swift-section-uuid-differs", info.image);
  require(ref.val >= 0 && uint64_t(ref.val) < info.hi - info.lo, "swift-section-offset-oob");
  require(!ref.executable || (info.protection & 4u) != 0, "swift-witness-not-exec");
  return info.lo + uint64_t(ref.val);
}

CatalogRef SwiftReferences::encode(Catalog &cat, uint64_t address, bool executable) const {
  auto it = std::upper_bound(ranges.begin(), ranges.end(), address,
                             [](uint64_t a, const SectionInfo &s) { return a < s.lo; });
  require(it != ranges.begin(), "swift-ref-no-section");
  --it;
  require(address >= it->lo && address < it->hi, "swift-ref-outside-sections");
  require(!executable || (it->protection & 4u) != 0, "swift-witness-not-executable");
  CatalogRef r;
  r.kind = CatalogRef::Section;
  r.executable = executable;
  r.s0 = cat.intern(it->image);
  r.s1 = cat.intern(it->segment);
  r.s2 = cat.intern(it->section);
  r.s3 = cat.intern(it->uuid);
  r.val = int64_t(address - it->lo);
  return r;
}

bool SwiftReferences::isImageBacked(uint64_t address) const {
  auto it = std::upper_bound(ranges.begin(), ranges.end(), address,
                             [](uint64_t a, const SectionInfo &s) { return a < s.lo; });
  if (it == ranges.begin())
    return false;
  --it;
  return address >= it->lo && address < it->hi;
}

std::optional<std::string> SwiftReferences::segment(uint64_t address) const {
  auto it = std::upper_bound(ranges.begin(), ranges.end(), address,
                             [](uint64_t a, const SectionInfo &s) { return a < s.lo; });
  if (it != ranges.begin()) {
    --it;
    if (address >= it->lo && address < it->hi)
      return it->segment;
  }
  auto sit = std::upper_bound(segments.begin(), segments.end(), address,
                              [](uint64_t a, const SegInfo &s) { return a < s.lo; });
  if (sit != segments.begin()) {
    --sit;
    if (address >= sit->lo && address < sit->hi)
      return sit->name;
  }
  return std::nullopt;
}

uint64_t SwiftReferences::ptr(uint64_t address) const {
  auto it = std::upper_bound(slideRanges.begin(), slideRanges.end(), address,
                             [](uint64_t a, const SlideRange &r) { return a < r.lo; });
  if (it != slideRanges.begin()) {
    --it;
    if (address + 8 <= it->hi) {
      const auto &info = slides[it->idx].info;
      uint64_t off = address - it->lo;
      std::optional<uint64_t> found;
      info.page(uint32_t(off / 4096), [&](uint64_t mOff, uint64_t raw) {
        if (mOff == off)
          found = info.decode(raw);
      });
      if (found)
        return *found;
    }
  }
  return family.read(address, 8).u64(0);
}

void checkClassEdgeViolations(const Catalog &cat) {
  std::unordered_map<uint32_t, const CatalogRecord *> byId;
  std::unordered_set<uint32_t> classes;
  for (const auto &r : cat.records) {
    uint32_t id = r.effectiveId();
    byId[id] = &r;
    if (cat.str(r.recordKind) == "generic-class")
      classes.insert(id);
  }
  auto superEdges = [&](const CatalogRecord &row) -> std::map<uint32_t, CatalogRef> {
    std::map<uint32_t, CatalogRef> edges;
    if (cat.str(row.recordKind) != "generic-class")
      return edges;
    std::unordered_map<uint32_t, CatalogRef> slots;
    for (const auto &p : row.pointers)
      slots[p.offset] = p.ref;
    auto supIt = slots.find(row.metadataOffset + 8);
    if (supIt == slots.end() || supIt->second.kind != CatalogRef::Owned || supIt->second.hasAddend)
      return edges;
    auto tgtIt = byId.find(supIt->second.s0);
    if (tgtIt == byId.end() || cat.str(tgtIt->second->recordKind) != "generic-class")
      return edges;
    const CatalogRecord &tgt = *tgtIt->second;
    CatalogRef e1;
    e1.kind = CatalogRef::Owned;
    e1.s0 = tgt.effectiveId();
    edges[row.metadataOffset + 8] = e1;
    auto isaIt = slots.find(row.metadataOffset);
    if (isaIt != slots.end() && isaIt->second.kind == CatalogRef::Local) {
      for (const auto &tp : tgt.pointers) {
        if (tp.offset == tgt.metadataOffset && tp.ref.kind == CatalogRef::Local) {
          CatalogRef e2;
          e2.kind = CatalogRef::Owned;
          e2.s0 = tgt.effectiveId();
          e2.hasAddend = true;
          e2.val = tp.ref.val - int64_t(tgt.metadataOffset);
          edges[uint32_t(isaIt->second.val + 8)] = e2;
          break;
        }
      }
    }
    return edges;
  };
  auto checkRow = [&](const CatalogRecord &row) {
    for (const auto &ref : row.key) {
      require(!ref.hasAddend, "swift-class-addend-in-key");
      require(!(ref.kind == CatalogRef::Owned && classes.count(ref.s0)), "swift-class-in-key");
    }
    auto allowed = classes.count(row.effectiveId()) ? superEdges(row) : std::map<uint32_t, CatalogRef>{};
    for (const auto &p : row.pointers) {
      auto it = allowed.find(p.offset);
      if (it != allowed.end() && it->second == p.ref)
        continue;
      require(!p.ref.hasAddend, "swift-class-unexpected-addend");
      require(!(p.ref.kind == CatalogRef::Owned && classes.count(p.ref.s0)), "swift-class-embedded-non-superclass");
    }
  };
  for (const auto &r : cat.records)
    checkRow(r);
  for (const auto &w : cat.witnesses)
    checkRow(w);
}

ClassLayout readClassLayout(const Family &family, uint64_t descriptor) {
  uint32_t flags = family.read(descriptor, 4).u32(0);
  require((flags & 31u) == 16u, "not-class-descriptor");
  uint32_t kf = flags >> 16;
  require((kf & ((1u << 13) | (1u << 12))) == 0, "resilient-superclass");
  require((kf & (1u << 5)) == 0, "class-instance-prefix");
  Span b = family.read(descriptor + 24, 20);
  uint32_t neg = b.u32(0), pos = b.u32(4), imm = b.u32(8), fields = b.u32(12), fieldOff = b.u32(16);
  require(neg >= 2 && pos >= 10 && imm <= pos - 10, "class-bounds");
  require((flags & 0x80u) != 0, "not-generic-class");
  uint64_t pattern = rel32(family, descriptor + 48);
  require(pattern != 0, "missing-class-pattern");
  Span gen = family.read(descriptor + 52, 8);
  uint16_t params = gen.u16(0), reqs = gen.u16(2), keys = gen.u16(4), gflags = gen.u16(6);
  require(gflags == 0 && keys > 0 && keys <= 63 && params <= keys, "class-generic-header");
  Span pbytes = family.read(descriptor + 60, params);
  for (uint16_t i = 0; i < params; ++i)
    require(pbytes.u8(i) == 0x80u, "class-non-key-param");
  uint64_t cursor = descriptor + 60 + ((params + 3u) & ~3u);
  uint32_t wkeys = 0;
  for (uint16_t i = 0; i < reqs; ++i) {
    uint32_t req = family.read(cursor + 12ull * i, 4).u32(0);
    if (req & 0x80u) {
      require((req & 31u) == 0, "class-non-protocol-req");
      ++wkeys;
    }
  }
  require(params + wkeys == keys, "class-generic-key-count");
  cursor += 12ull * reqs;
  uint32_t init = kf & 3u;
  require(init == 0, "generic-class-init");
  if (kf & (1u << 15)) {
    Span vt = family.read(cursor, 8);
    uint32_t vo = vt.u32(0), vs = vt.u32(4);
    require(vo >= 10 && vo + vs <= pos, "class-vtable-bounds");
  }
  require(!fieldOff || fieldOff + fields <= pos, "class-field-offset-bounds");

  uint32_t pflags = family.read(pattern + 8, 4).u32(0);
  require((pflags & 2u) == 0 && (pflags & (1u << 31)) == 0 && (pflags & 1u) != 0, "class-pattern-flags");
  Span pExtra = family.read(pattern + 24, 6);
  uint16_t ro = pExtra.u16(0), meta = pExtra.u16(2), metaRo = pExtra.u16(4);
  Span eSpan = family.read(pattern + 36, 4);
  uint16_t extraOff = eSpan.u16(0), extraSz = eSpan.u16(2);
  uint16_t extra = uint16_t(extraOff + extraSz);
  std::array<std::pair<uint16_t, uint16_t>, 3> spans{{{meta, 5}, {ro, 9}, {metaRo, 9}}};
  std::sort(spans.begin(), spans.end());
  require(spans[0].first + spans[0].second <= spans[1].first && spans[1].first + spans[1].second <= spans[2].first &&
              spans[2].first + spans[2].second <= extra,
          "class-pattern-extra-overlap");
  return {descriptor, pattern, flags, neg, pos, imm, fields, fieldOff, pos - imm, params, keys, init, extra, ro, meta,
          metaRo};
}

std::vector<std::pair<uint32_t, uint64_t>> fieldOffsetGlobals(const Family &family, const SwiftReferences &refs,
                                                              const ClassLayout &layout) {
  uint64_t extraPat = rel32(family, layout.pattern + 32);
  Span eSpan = family.read(layout.pattern + 36, 4);
  uint16_t extraOff = eSpan.u16(0), extraSz = eSpan.u16(2);
  require(extraPat && extraOff <= layout.ro && layout.ro + 9 <= extraOff + extraSz, "class-ro-outside-extra");
  uint64_t ivars = refs.ptr(extraPat + 8ull * (layout.ro - extraOff) + 48);
  if (!ivars)
    return {};
  Span ih = family.read(ivars, 8);
  require(ih.u32(0) == 32 && ih.u32(4) == layout.fields, "class-pattern-ivars-differs");
  std::vector<std::pair<uint32_t, uint64_t>> out;
  for (uint32_t i = 0; i < layout.fields; ++i) {
    uint64_t addr = refs.ptr(ivars + 8 + 32ull * i);
    if (addr)
      out.emplace_back(i, addr);
  }
  return out;
}

std::vector<std::pair<uint64_t, uint64_t>> fieldOffsetWrites(const Family &family, const SwiftReferences &refs,
                                                             const ClassLayout &layout,
                                                             const std::vector<uint64_t> &offsets) {
  std::vector<std::pair<uint64_t, uint64_t>> writes;
  for (auto [field, addr] : fieldOffsetGlobals(family, refs, layout)) {
    uint64_t val = family.read(addr, 8).u64(0);
    if (val == offsets[field])
      continue;
    auto seg = refs.segment(addr);
    require(seg && (*seg == "__DATA" || *seg == "__DATA_DIRTY"), "field-offset-global-not-writable");
    writes.emplace_back(addr, offsets[field]);
  }
  return writes;
}

size_t normalizeWitnessInitializers(Catalog &cat, const Family &family, const SwiftReferences &refs) {
  std::unordered_map<uint64_t, std::vector<std::pair<uint32_t, uint64_t>>> cache;
  auto getSlots = [&](uint64_t desc) -> const std::vector<std::pair<uint32_t, uint64_t>> & {
    auto it = cache.find(desc);
    if (it != cache.end())
      return it->second;
    uint64_t proto = rel32(family, desc, true, &refs);
    require(proto != 0, "witness-no-protocol-descriptor");
    uint32_t flags = family.read(desc + 12, 4).u32(0);
    uint64_t start = proto + 24 + 12ull * family.read(proto + 12, 4).u32(0);
    uint32_t count = family.read(proto + 16, 4).u32(0);
    uint64_t pattern = rel32(family, desc + 8);
    uint64_t cursor = desc + 16 + ((flags & 64u) ? 4ull : 0ull) + 12ull * ((flags >> 8) & 255u) + 8ull * (flags >> 24);
    std::unordered_map<uint64_t, uint64_t> overrides;
    if (flags & 0x10000u) {
      uint32_t num = family.read(cursor, 4).u32(0);
      cursor += 4;
      for (uint32_t i = 0; i < num; ++i) {
        uint64_t a = cursor + 8ull * i;
        overrides[rel32(family, a, true, &refs)] = rel32(family, a + 4);
      }
      cursor += 8ull * num;
    }
    uint32_t patWords = (flags & 0x20000u) ? family.read(cursor, 2).u16(0) : (count + 1);
    std::vector<std::pair<uint32_t, uint64_t>> res;
    for (uint32_t i = 0; i < count; ++i) {
      uint64_t req = start + 8ull * i;
      uint32_t kind = family.read(req, 4).u32(0) & 15u;
      if (kind != 7 && kind != 8)
        continue;
      uint64_t val = (pattern && i + 1 < patWords) ? refs.ptr(pattern + 8ull * (i + 1)) : 0;
      if (auto oit = overrides.find(req); oit != overrides.end())
        val = oit->second;
      if (!val)
        val = rel32(family, req + 4);
      res.emplace_back(i + 1, val);
    }
    return cache.emplace(desc, std::move(res)).first->second;
  };

  size_t changedSlots = 0;
  for (auto &row : cat.witnesses) {
    uint64_t desc = refs.decode(cat, row.key.at(0));
    const auto &slots = getSlots(desc);
    bool changed = false;
    std::map<uint32_t, CatalogRef> ptrMap;
    for (const auto &p : row.pointers)
      ptrMap[p.offset] = p.ref;
    for (auto [word, val] : slots) {
      if ((val & 1u) == 0)
        continue;
      uint32_t off = row.metadataOffset + word * 8;
      require(off + 8 <= row.data.size(), "assoc-witness-slot-oob");
      CatalogRef initRef = refs.encode(cat, val);
      auto it = ptrMap.find(off);
      if (it == ptrMap.end() || it->second != initRef) {
        ptrMap[off] = initRef;
        std::memset(row.data.data() + off, 0, 8);
        changed = true;
        ++changedSlots;
      }
    }
    if (changed) {
      row.pointers.clear();
      row.pointers.reserve(ptrMap.size());
      for (const auto &[o, r] : ptrMap)
        row.pointers.push_back({o, r});
    }
  }
  return changedSlots;
}

} // namespace metadata
