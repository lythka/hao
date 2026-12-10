#include "global_objc.h"
#include "../core/macho.h"
#include "../core/operation.h"
#include "../core/slide.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <map>
#include <numeric>
#include <set>
#include <tuple>
#include <unordered_map>
#include <unordered_set>

namespace tables {

namespace fs = std::filesystem;
using cache::add;
using cache::Family;
using cache::Span;

namespace {

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

uint64_t parseNumber(const json::Value &v) {
  if (v.isInteger())
    return v.u64();
  require(v.isString(), "invalid-address-type");
  const std::string &s = v.str();
  require(!s.empty(), "invalid-address-string");
  size_t pos = 0;
  unsigned long long n = std::stoull(s, &pos, 0);
  require(pos == s.size(), "invalid-address-string", s);
  return uint64_t(n);
}

uint8_t hexNib(char c) {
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
    out[i] = char((hexNib(hex[2 * i]) << 4) | hexNib(hex[2 * i + 1]));
  return out;
}

uint64_t relAddr(uint64_t base, int64_t delta) {
  if (delta >= 0)
    return add(base, uint64_t(delta));
  uint64_t mag = uint64_t(0) - uint64_t(delta);
  require(mag <= base, "relative-address-underflow");
  return base - mag;
}

void putLE(std::string &out, uint64_t val, unsigned n) {
  for (unsigned i = 0; i < n; ++i) {
    out.push_back(char(val & 0xff));
    val >>= 8;
  }
}

struct Extent {
  uint64_t lo, hi;
  const uint8_t *data;
};

struct FastReader {
  const Family &family;
  std::vector<Extent> extents;
  struct SlideRange {
    uint64_t lo, hi, valueMask, valueAdd;
    size_t slideIdx;
  };
  std::vector<SlideRange> slideRanges;
  const std::vector<cache::FamilySlide> &slides;

  FastReader(const Family &f, const std::vector<cache::FamilySlide> &s) : family(f), slides(s) {
    for (const auto &cf : f.files) {
      Span b = cf->bytes();
      for (const auto &m : cf->mappings)
        extents.push_back({m.address, add(m.address, m.size), b.at(m.offset, m.size)});
    }
    std::sort(extents.begin(), extents.end(), [](const Extent &a, const Extent &b) { return a.lo < b.lo; });
    for (size_t i = 0; i < slides.size(); ++i) {
      const auto &m = f.files[slides[i].file]->mappings[slides[i].mapping];
      slideRanges.push_back({m.address, add(m.address, m.size), slides[i].info.valueMask, slides[i].info.valueAdd, i});
    }
    std::sort(slideRanges.begin(), slideRanges.end(),
              [](const SlideRange &a, const SlideRange &b) { return a.lo < b.lo; });
  }

  std::optional<Span> tryRead(uint64_t addr, uint64_t size) const {
    auto it = std::upper_bound(extents.begin(), extents.end(), addr,
                               [](uint64_t a, const Extent &e) { return a < e.lo; });
    if (it == extents.begin())
      return std::nullopt;
    --it;
    if (addr + size < addr || addr + size > it->hi)
      return std::nullopt;
    return Span(it->data + (addr - it->lo), size);
  }

  // CachedReader.ptr: mask slide delta bits and add valueAdd for any address inside a slid mapping.
  uint64_t ptr(uint64_t addr) const {
    uint64_t raw = family.read(addr, 8).u64(0);
    auto it = std::upper_bound(slideRanges.begin(), slideRanges.end(), addr,
                               [](uint64_t a, const SlideRange &r) { return a < r.lo; });
    if (it != slideRanges.begin()) {
      --it;
      if (addr < it->hi) {
        uint64_t v = raw & it->valueMask;
        return v ? add(v, it->valueAdd) : 0;
      }
    }
    return raw;
  }

  // Exact slide-chain membership lookup (objc_tables.py:_slid).
  std::optional<uint64_t> trySlid(uint64_t addr) const {
    auto it = std::upper_bound(slideRanges.begin(), slideRanges.end(), addr,
                               [](uint64_t a, const SlideRange &r) { return a < r.lo; });
    if (it == slideRanges.begin())
      return std::nullopt;
    --it;
    if (addr + 8 > it->hi)
      return std::nullopt;
    const auto &info = slides[it->slideIdx].info;
    uint64_t off = addr - it->lo;
    std::optional<uint64_t> found;
    info.page(uint32_t(off / 4096), [&](uint64_t memberOff, uint64_t raw) {
      if (memberOff == off)
        found = info.decode(raw);
    });
    return found;
  }
};

struct NameEntry {
  std::string name;
  uint64_t address = 0;
  std::vector<std::pair<uint64_t, uint16_t>> objects;
};

struct ObjCTable {
  std::string kind;
  uint64_t address = 0, byteSize = 0;
  std::vector<NameEntry> entries;
  std::vector<std::string> objectOrder;
};

struct OrigObjC {
  uint64_t optsAddr = 0, optsSize = 0;
  std::array<uint64_t, 10> fields{};
  std::vector<std::array<uint64_t, 3>> headerRows; // mh, info, pbl
  std::vector<std::string> order;
  ObjCTable tables[3]; // selector, class, protocol
};

ObjCTable readObjCTable(const Family &family, uint64_t address, const std::string &kind) {
  bool isSel = (kind == "selector");
  Span head = family.read(address, 1056);
  uint32_t cap = head.u32(4), used = head.u32(8), shift = head.u32(12), mask = head.u32(16);
  require(!head.u32(0) && !head.u32(20) && cap > 0 && cap <= (1u << 22) && !(cap & (cap - 1)) && used > 0 &&
              used <= cap && shift == 64u - unsigned(__builtin_ctz(cap)) && mask < (1u << 22) && !(mask & (mask + 1)),
          "objc-table-header", kind);
  uint64_t checks = 1056ull + mask + 1, offsets = checks + cap, sz = offsets + 4ull * cap;
  Span prefix = family.read(address, sz);
  Span buckets, dups;
  std::vector<bool> claimed;
  if (!isSel) {
    buckets = family.read(add(address, sz), 8ull * cap);
    sz += 8ull * cap;
    uint32_t dupCount = family.read(add(address, sz), 4).u32(0);
    require(dupCount <= (1u << 22), "objc-table-duplicates", kind);
    sz += 4;
    dups = family.read(add(address, sz), 8ull * dupCount);
    sz += 8ull * dupCount;
    claimed.resize(dupCount, false);
  }
  ObjCTable out;
  out.kind = kind;
  out.address = address;
  out.byteSize = sz;
  out.entries.reserve(used);
  struct OrderKey {
    uint32_t group, pos;
    size_t entryIdx;
  };
  std::vector<OrderKey> orderKeys;
  orderKeys.reserve(used);
  std::unordered_set<std::string_view> seen;
  for (uint32_t b = 0; b < cap; ++b) {
    if ((b & 65535u) == 0)
      worker::running();
    int32_t delta = prefix.i32(offsets + 4ull * b);
    uint64_t val = isSel ? 0 : buckets.u64(8ull * b);
    if (!delta) {
      require(!prefix.u8(checks + b) && !val, "objc-empty-bucket", kind);
      continue;
    }
    uint64_t target = relAddr(address, delta);
    std::string_view name = family.cstringAt(target, 1u << 20);
    require(!name.empty() && seen.insert(name).second, "objc-table-key", kind);
    uint8_t wantCheck = uint8_t(((uint8_t(name[0]) & 7u) << 5) | (name.size() & 31u));
    require(prefix.u8(checks + b) == wantCheck, "objc-check-byte", kind);
    NameEntry e{std::string(name), target, {}};
    uint32_t grp = 1, pos = b;
    if (!isSel) {
      require(val != 0, "objc-missing-owner", kind);
      auto pushRaw = [&](uint64_t raw) {
        require((raw & 1) == 0, "objc-nested-duplicate", kind);
        uint64_t off = (raw >> 1) & ((1ull << 47) - 1);
        require(off != 0, "objc-null-object", kind);
        e.objects.emplace_back(add(family.base, off), uint16_t(raw >> 48));
      };
      if (val & 1) {
        uint64_t first = (val >> 1) & ((1ull << 47) - 1), cnt = val >> 48;
        require(cnt >= 2 && first <= claimed.size() && cnt <= claimed.size() - first, "objc-dup-range", kind);
        grp = 0;
        pos = uint32_t(first);
        for (uint64_t j = first; j < first + cnt; ++j) {
          require(!claimed[j], "objc-dup-overlap", kind);
          claimed[j] = true;
          pushRaw(dups.u64(8 * j));
        }
      } else {
        pushRaw(val);
      }
    }
    orderKeys.push_back({grp, pos, out.entries.size()});
    out.entries.push_back(std::move(e));
  }
  require(out.entries.size() == used && std::find(claimed.begin(), claimed.end(), false) == claimed.end(),
          "objc-table-count", kind);
  std::sort(orderKeys.begin(), orderKeys.end(),
            [](const OrderKey &a, const OrderKey &b) { return std::tie(a.group, a.pos) < std::tie(b.group, b.pos); });
  out.objectOrder.reserve(orderKeys.size());
  for (const auto &k : orderKeys)
    out.objectOrder.push_back(out.entries[k.entryIdx].name);
  return out;
}

OrigObjC readOriginalObjC(const Family &source) {
  OrigObjC out;
  Span main = source.main().bytes();
  out.optsAddr = add(source.base, main.u64(464));
  out.optsSize = main.u64(472);
  require(out.optsSize == 72 || out.optsSize == 136, "objc-opt-header-size");
  Span hdr = source.read(out.optsAddr, out.optsSize);
  out.fields[0] = hdr.u32(0);
  out.fields[1] = hdr.u32(4);
  require(out.fields[0] == (out.optsSize == 72 ? 2u : 4u) && out.fields[1] == 6u, "objc-opt-header-version");
  for (size_t i = 0; i < 8; ++i)
    out.fields[2 + i] = hdr.u64(8 + 8 * i);

  uint64_t roAddr = add(source.base, out.fields[2]), rwAddr = add(source.base, out.fields[3]);
  Span roHead = source.read(roAddr, 8), rwHead = source.read(rwAddr, 8);
  uint32_t count = roHead.u32(0);
  require(count > 0 && count < 65536 && roHead.u32(4) == 24 && rwHead.u32(0) == count && rwHead.u32(4) == 8,
          "objc-header-info-shape");
  Span rwData = source.read(add(rwAddr, 8), 8ull * count);
  require(std::all_of(rwData.data, rwData.data + rwData.size, [](uint8_t b) { return b == 0; }), "objc-header-rw-nonzero");
  Span rows = source.read(add(roAddr, 8), 24ull * count);
  uint64_t lastMh = 0;
  for (uint32_t i = 0; i < count; ++i) {
    uint64_t pos = 24ull * i, field = add(roAddr, 8 + pos);
    require(rows.i64(pos + 16) != 0, "objc-source-pbl-zero");
    uint64_t mh = relAddr(field, rows.i64(pos));
    uint64_t info = relAddr(add(field, 8), rows.i64(pos + 8));
    uint64_t pbl = relAddr(add(field, 16), rows.i64(pos + 16));
    auto img = source.imageAt(mh);
    require(mh > lastMh && info && pbl && img, "objc-source-header-identity");
    out.headerRows.push_back({mh, info, pbl});
    out.order.push_back(source.images[*img].path);
    lastMh = mh;
  }
  const char *kinds[3] = {"selector", "class", "protocol"};
  for (int i = 0; i < 3; ++i)
    out.tables[i] = readObjCTable(source, add(source.base, out.fields[4 + i]), kinds[i]);
  return out;
}

std::string buildOtw1Fixture(const std::vector<NameEntry> &entries, unsigned kindNum, uint64_t cacheBase,
                             uint64_t tableAddr, uint64_t reserve, const std::vector<std::string> *objectOrder) {
  require(!entries.empty() && entries.size() <= (1u << 22), "objc-entry-count");
  require(reserve >= 1056 && reserve <= (1u << 29), "objc-table-reserve");
  std::vector<size_t> byAddr(entries.size());
  std::iota(byAddr.begin(), byAddr.end(), 0);
  std::sort(byAddr.begin(), byAddr.end(),
            [&](size_t a, size_t b) { return entries[a].address < entries[b].address; });
  uint64_t stringsBase = entries[byAddr.front()].address;
  require(entries[byAddr.back()].address - stringsBase < (1ull << 32), "objc-string-base-overflow");

  std::unordered_map<std::string_view, uint32_t> nameToIdx;
  nameToIdx.reserve(entries.size());
  uint64_t totalObjs = 0;
  for (size_t i = 0; i < byAddr.size(); ++i) {
    const auto &e = entries[byAddr[i]];
    require(!e.name.empty() && e.name.size() < (1u << 20) && e.name.find('\0') == std::string::npos, "objc-name");
    require(nameToIdx.emplace(e.name, uint32_t(i)).second, "objc-dup-key");
    if (i > 0)
      require(e.address > entries[byAddr[i - 1]].address, "objc-aliased-name");
    int64_t rel = int64_t(e.address - tableAddr);
    require(rel != 0 && rel >= -(1ll << 31) && rel < (1ll << 31), "objc-key-relative-range");
    if (kindNum == 1)
      require(e.objects.empty(), "selector-has-objects");
    else {
      require(!e.objects.empty() && e.objects.size() < 65536, "objc-multiplicity");
      for (auto [addr, owner] : e.objects)
        require(addr > cacheBase && addr - cacheBase < (1ull << 47), "objc-obj-offset");
      totalObjs += e.objects.size();
    }
  }

  std::string out;
  out.reserve(48 + entries.size() * 32 + totalObjs * 14);
  out.append("OTW1", 4);
  putLE(out, kindNum, 4);
  putLE(out, entries.size(), 4);
  putLE(out, totalObjs, 4);
  putLE(out, stringsBase, 8);
  putLE(out, tableAddr, 8);
  putLE(out, cacheBase, 8);
  putLE(out, reserve, 8);
  for (size_t idx : byAddr) {
    const auto &e = entries[idx];
    putLE(out, e.address - stringsBase, 4);
    putLE(out, e.name.size(), 4);
    out.append(e.name);
    out.push_back('\0');
  }
  if (kindNum != 1) {
    require(objectOrder && objectOrder->size() == entries.size(), "objc-order-size");
    for (const auto &name : *objectOrder) {
      auto it = nameToIdx.find(name);
      require(it != nameToIdx.end(), "objc-order-key");
      const auto &e = entries[byAddr[it->second]];
      for (auto [addr, owner] : e.objects) {
        putLE(out, it->second, 4);
        putLE(out, addr, 8);
        putLE(out, owner, 2);
      }
    }
  }
  return out;
}

// Independent in-memory verification of objc-writer output against its OTW1 fixture (mirrors table_check.cpp).
void verifyObjCTable(Span fixture, Span output, uint64_t wantKeys, uint64_t wantValues) {
  require(fixture.size >= 48 && std::memcmp(fixture.data, "OTW1", 4) == 0, "objc-fixture-magic");
  uint32_t kind = fixture.u32(4), count = fixture.u32(8), objects = fixture.u32(12);
  uint64_t strings = fixture.u64(16), address = fixture.u64(24), base = fixture.u64(32), reserve = fixture.u64(40);
  require(count == wantKeys && objects == wantValues && output.size <= reserve, "objc-check-counts");
  struct Key {
    uint64_t addr;
    uint8_t check;
    bool seen = false;
    std::vector<uint64_t> values;
  };
  std::vector<Key> keys;
  keys.reserve(count);
  size_t pos = 48;
  for (uint32_t i = 0; i < count; ++i) {
    uint32_t off = fixture.u32(pos), len = fixture.u32(pos + 4);
    pos += 8;
    Span s = fixture.sub(pos, len + 1);
    pos += len + 1;
    require(s.u8(len) == 0, "objc-check-nul");
    keys.push_back({strings + off, uint8_t(((s.u8(0) & 7u) << 5) | (len & 31u)), false, {}});
  }
  for (uint32_t i = 0; i < objects; ++i) {
    uint32_t idx = fixture.u32(pos);
    uint64_t target = fixture.u64(pos + 4);
    uint16_t owner = fixture.u16(pos + 12);
    pos += 14;
    keys[idx].values.push_back((uint64_t(owner) << 48) | ((target - base) << 1));
  }
  require(pos == fixture.size, "objc-check-fixture-trailing");

  uint32_t ver = output.u32(0), cap = output.u32(4), used = output.u32(8), shift = output.u32(12),
           mask = output.u32(16), pad = output.u32(20);
  require(!ver && !pad && cap > 0 && !(cap & (cap - 1)) && used == count && shift == 64u - unsigned(__builtin_ctz(cap)) &&
              mask < (1u << 22) && !(mask & (mask + 1)),
          "objc-check-header");
  uint64_t checksAt = 1056ull + mask + 1, offsetsAt = checksAt + cap, end = offsetsAt + 4ull * cap;
  Span values, dups;
  std::vector<bool> refd;
  if (kind != 1) {
    values = output.sub(end, 8ull * cap);
    end += 8ull * cap;
    uint32_t dupCount = output.u32(end);
    end += 4;
    dups = output.sub(end, 8ull * dupCount);
    end += 8ull * dupCount;
    refd.resize(dupCount, false);
  }
  require(end == output.size, "objc-check-trailing");
  size_t found = 0;
  for (uint32_t b = 0; b < cap; ++b) {
    int32_t delta = output.i32(offsetsAt + 4ull * b);
    uint64_t val = kind == 1 ? 0 : values.u64(8ull * b);
    if (!delta) {
      require(!output.u8(checksAt + b) && !val, "objc-check-empty");
      continue;
    }
    uint64_t target = relAddr(address, delta);
    auto it = std::lower_bound(keys.begin(), keys.end(), target,
                               [](const Key &k, uint64_t t) { return k.addr < t; });
    require(it != keys.end() && it->addr == target && !it->seen && output.u8(checksAt + b) == it->check,
            "objc-check-key-mismatch");
    it->seen = true;
    ++found;
    if (kind == 1)
      continue;
    if (!(val & 1)) {
      require(val && it->values.size() == 1 && it->values[0] == val, "objc-check-owner");
    } else {
      uint64_t start = (val >> 1) & ((1ull << 47) - 1), n = val >> 48;
      require(n >= 2 && n == it->values.size() && start + n <= refd.size(), "objc-check-dup-range");
      for (uint64_t j = 0; j < n; ++j) {
        require(!refd[start + j] && it->values[j] == dups.u64(8 * (start + j)), "objc-check-dup-mismatch");
        refd[start + j] = true;
      }
    }
  }
  require(found == count && std::find(refd.begin(), refd.end(), false) == refd.end(), "objc-check-unvisited");
}

bool isIdentifier(Span data) {
  size_t len = 0;
  while (len < data.size && data.u8(len) != 0)
    ++len;
  if (len == 0 || len >= data.size)
    return false;
  uint8_t c0 = data.u8(0);
  if (!((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_' || c0 == '$'))
    return false;
  for (size_t i = 0; i < len; ++i) {
    uint8_t c = data.u8(i);
    bool ok = (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '$' ||
              c == '.';
    if (!ok)
      return false;
  }
  return true;
}

std::vector<uint64_t> templateClassObjects(const Family &source, const std::vector<cache::FamilySlide> &slides,
                                           const FastReader &reader) {
  std::unordered_set<uint64_t> ros;
  for (const auto &fs : slides) {
    const auto &m = source.files[fs.file]->mappings[fs.mapping];
    for (uint32_t p = 0; p < fs.info.pageCount; ++p) {
      if ((p & 4095u) == 0)
        worker::running();
      fs.info.page(p, [&](uint64_t off, uint64_t raw) {
        uint64_t val = fs.info.decode(raw);
        if ((val & 1) == 0)
          return;
        auto hdr = reader.tryRead(val & ~1ull, 8);
        if (!hdr)
          return;
        uint32_t stride = hdr->u32(0), count = hdr->u32(4);
        if (stride != 8 || count == 0 || count >= 65536)
          return;
        uint64_t field = m.address + off;
        for (uint64_t roOff : {32ull, 40ull, 64ull}) {
          uint64_t ro = field - roOff;
          auto namePtr = reader.trySlid(ro + 24);
          if (!namePtr)
            continue;
          auto nameBytes = reader.tryRead(*namePtr, 128);
          if (nameBytes && isIdentifier(*nameBytes))
            ros.insert(ro);
        }
      });
    }
  }
  std::vector<uint64_t> found;
  std::unordered_set<uint64_t> seen;
  for (const auto &fs : slides) {
    const auto &m = source.files[fs.file]->mappings[fs.mapping];
    for (uint32_t p = 0; p < fs.info.pageCount; ++p) {
      fs.info.page(p, [&](uint64_t off, uint64_t raw) {
        uint64_t ro = fs.info.decode(raw) & ~7ull;
        if (ros.count(ro) && seen.insert(ro).second)
          found.push_back(m.address + off - 32);
      });
    }
  }
  return found;
}

std::map<uint16_t, uint16_t> buildIndexMap(const std::vector<std::string> &origOrder,
                                           const std::vector<std::string> &finalOrder,
                                           const std::set<std::string> &dropped) {
  require(origOrder.size() < 65536 && finalOrder.size() < 65536, "objc-index-capacity");
  std::map<std::string, uint16_t> finalIdx;
  for (size_t i = 0; i < finalOrder.size(); ++i)
    require(finalIdx.emplace(finalOrder[i], uint16_t(i)).second, "dup-final-objc-order");
  for (const auto &d : dropped)
    require(!finalIdx.count(d), "dropped-image-still-in-final");
  std::map<uint16_t, uint16_t> mapping;
  std::set<uint16_t> usedVals;
  for (size_t i = 0; i < origOrder.size(); ++i) {
    if (dropped.count(origOrder[i]))
      continue;
    auto it = finalIdx.find(origOrder[i]);
    require(it != finalIdx.end(), "orig-objc-missing-from-final", origOrder[i]);
    mapping[uint16_t(i)] = it->second;
    require(usedVals.insert(it->second).second, "objc-index-map-merges");
  }
  return mapping;
}

void checkScalarEdits(const Family &source, const std::vector<cache::FamilySlide> &slides,
                      const std::vector<assemble::ByteEdit> &edits) {
  std::map<std::pair<size_t, uint32_t>, std::vector<uint64_t>> pageCache;
  std::set<uint64_t> seen;
  for (const auto &e : edits) {
    require(e.before.size() == 8 && e.after.size() == 8 && seen.insert(e.address).second, "scalar-edit-width");
    require(source.read(e.address, 8).equals(Span(e.before)), "scalar-original-differs");
    for (size_t si = 0; si < slides.size(); ++si) {
      const auto &m = source.files[slides[si].file]->mappings[slides[si].mapping];
      if (e.address + 8 <= m.address || e.address >= m.address + m.size)
        continue;
      require(cache::within(m.address, m.size, e.address, 8), "scalar-crosses-slide");
      uint32_t p0 = uint32_t((e.address - m.address) / 4096);
      uint32_t p1 = uint32_t((e.address + 7 - m.address) / 4096);
      for (uint32_t p = p0; p <= p1; ++p) {
        auto &slots = pageCache[{si, p}];
        if (slots.empty()) {
          slides[si].info.page(p, [&](uint64_t off, uint64_t) { slots.push_back(m.address + off); });
          if (slots.empty())
            slots.push_back(0); // sentinel for cached empty page
        }
        for (uint64_t slot : slots)
          if (slot != 0)
            require(slot + 8 <= e.address || slot >= e.address + 8, "scalar-overlaps-slide");
      }
    }
  }
}

std::string remapSwiftConformance(const Family &source, uint64_t address, const std::string &kind,
                                  const std::map<uint16_t, uint16_t> &idxMap, std::string &origBytesOut) {
  Span header = source.read(address, 1056);
  uint32_t cap = header.u32(0), occ = header.u32(4), shift = header.u32(8), mask = header.u32(12),
           sentinel = header.u32(16), rounded = header.u32(20);
  require(cap > 0 && cap <= (1u << 22) && !(cap & (cap - 1)) && occ <= cap && shift == 64u - unsigned(__builtin_ctz(cap)) &&
              mask < (1u << 22) && !(mask & (mask + 1)) && rounded == std::max(mask + 1, 4u) && sentinel == UINT32_MAX,
          "swift-owner-hash-header", kind);
  uint32_t offsets = 1056 + rounded + cap, prefix = offsets + 4 * cap;
  Span buckets = source.read(add(address, offsets), 4ull * cap);
  std::vector<uint32_t> starts;
  starts.reserve(occ);
  const uint32_t stride = 24, limit = 1000000;
  for (uint32_t i = 0; i < cap; ++i) {
    uint32_t pos = buckets.u32(4ull * i);
    if (pos != sentinel) {
      require(starts.size() < occ && pos >= prefix && (pos - prefix) % stride == 0 && (pos - prefix) / stride < limit,
              "swift-owner-bucket", kind);
      starts.push_back(pos);
    }
  }
  require(starts.size() == occ, "swift-owner-bucket-count", kind);
  std::sort(starts.begin(), starts.end());
  uint32_t end = prefix;
  if (!starts.empty()) {
    require(starts.front() == prefix, "swift-owner-hole", kind);
    end = starts.back();
    bool more = false;
    do {
      require((end - prefix) / stride < limit, "swift-owner-row-limit", kind);
      more = (source.read(add(address, end), stride).u64(16) & 1) != 0;
      end += stride;
    } while (more);
  }
  Span data = source.read(address, end);
  origBytesOut.assign(reinterpret_cast<const char *>(data.data), data.size);
  std::string out = origBytesOut;
  const bool foreign = (kind == "foreign");
  std::array<uint64_t, 4> prev{};
  for (size_t gi = 0; gi < starts.size(); ++gi) {
    uint32_t s = starts[gi], nxt = (gi + 1 < starts.size()) ? starts[gi + 1] : end;
    require(s < nxt, "swift-owner-bucket-alias", kind);
    uint64_t firstA = data.u64(s), firstB = data.u64(s + 8);
    struct Row {
      uint64_t a, b, newRaw;
    };
    std::vector<Row> group;
    for (uint32_t pos = s; pos < nxt; pos += stride) {
      uint64_t a = data.u64(pos), b = data.u64(pos + 8), raw = data.u64(pos + 16);
      require(a == firstA && b == firstB && bool(raw & 1) == (pos + stride < nxt), "swift-owner-dup-chain", kind);
      std::array<uint64_t, 4> cmp{a, 0, b, raw & ~1ull};
      if (foreign) {
        cmp[0] = a & ((1ull << 48) - 1);
        cmp[1] = a >> 48;
      }
      require(prev <= cmp, "swift-owner-row-order", kind);
      prev = cmp;
      auto it = idxMap.find(uint16_t(raw >> 48));
      require(it != idxMap.end(), "swift-owner-index-missing", kind);
      uint64_t newRaw = (uint64_t(it->second) << 48) | (raw & ((1ull << 48) - 2));
      group.push_back({a, b, newRaw});
    }
    std::sort(group.begin(), group.end(), [](const Row &x, const Row &y) { return x.newRaw < y.newRaw; });
    for (size_t k = 0; k < group.size(); ++k) {
      uint32_t pos = s + uint32_t(k) * stride;
      uint64_t w2 = group[k].newRaw | (k + 1 < group.size() ? 1ull : 0ull);
      std::memcpy(out.data() + pos, &group[k].a, 8);
      std::memcpy(out.data() + pos + 8, &group[k].b, 8);
      std::memcpy(out.data() + pos + 16, &w2, 8);
    }
  }
  require(std::memcmp(out.data(), origBytesOut.data(), prefix) == 0, "swift-hash-prefix-changed", kind);
  return out;
}

} // namespace

TablesInput parseTablesInput(const json::Value &doc) {
  require(doc.at("schema").u64() == 1, "tables-input-schema");
  TablesInput out;
  for (const auto &v : doc.at("replaced_images").list())
    out.replacedImages.push_back(v.str());
  for (const auto &r : doc.at("selectors").list())
    out.selectors.push_back({r.at("name").str(), parseNumber(r.at("address"))});
  for (const auto &r : doc.at("classes").list())
    out.classes.push_back(
        {r.at("name").str(), parseNumber(r.at("name_address")), parseNumber(r.at("address")), r.at("image").str()});
  for (const auto &r : doc.at("protocols").list())
    out.protocols.push_back(
        {r.at("name").str(), parseNumber(r.at("name_address")), parseNumber(r.at("address")), r.at("image").str()});
  for (const auto &r : doc.at("imageinfo").list())
    out.imageInfo.push_back({r.at("image").str(), parseHex(r.at("bytes_hex").str())});
  return out;
}

GlobalObjCResult buildGlobalObjC(const Family &source, const Family &candidate, const TablesInput &input,
                                 const assemble::MetadataLayout &layout, const std::string &objcWriterPath,
                                 const std::string &objcWriterSha256, const std::string &scratchDir,
                                 bool keepArtifacts) {
  if (!objcWriterSha256.empty())
    require(cache::MappedFile(objcWriterPath).sha256() == objcWriterSha256, "objc-writer-differs", objcWriterPath);

  // 1. Candidate ObjC image order (sorted by Mach-O header address).
  struct Identity {
    uint64_t mh;
    std::string image;
    uint64_t infoAddr;
  };
  std::vector<Identity> identities;
  std::map<std::string, uint64_t> finalImages;
  for (const auto &img : candidate.images) {
    worker::running();
    finalImages[img.path] = img.address;
    bool seen = false;
    for (const auto &sec : cache::sectionsOf(cache::cachedCommands(candidate, img.address))) {
      if (sec.segment.compare(0, 6, "__DATA") != 0 || sec.name != "__objc_imageinfo")
        continue;
      require(!seen && sec.size == 8, "objc-imageinfo-shape", img.path);
      identities.push_back({img.address, img.path, sec.address});
      seen = true;
    }
  }
  std::sort(identities.begin(), identities.end(), [](const Identity &a, const Identity &b) { return a.mh < b.mh; });
  require(!identities.empty() && identities.size() < 65536, "final-objc-count");
  for (size_t i = 0; i + 1 < identities.size(); ++i)
    require(identities[i].mh < identities[i + 1].mh, "final-objc-order-dup");

  GlobalObjCResult res;
  res.finalOrder.reserve(identities.size());
  std::map<std::string, uint16_t> finalIdx;
  for (size_t i = 0; i < identities.size(); ++i) {
    res.finalOrder.push_back(identities[i].image);
    finalIdx[identities[i].image] = uint16_t(i);
  }

  // 2. Read original source ObjC metadata and verify replaced-image contract.
  OrigObjC orig = readOriginalObjC(source);
  std::set<std::string> replaced(input.replacedImages.begin(), input.replacedImages.end()), expectedRepl;
  for (const auto &img : source.images) {
    auto it = finalImages.find(img.path);
    if (it == finalImages.end() || it->second != img.address)
      expectedRepl.insert(img.path);
  }
  require(replaced == expectedRepl, "objc-replacement-set-differs");
  for (const auto &p : replaced)
    require(finalImages.count(p) != 0, "objc-replacement-not-final", p);
  std::set<std::string> origOrderSet(orig.order.begin(), orig.order.end()), dropped;
  for (const auto &p : replaced)
    if (origOrderSet.count(p) && !finalIdx.count(p))
      dropped.insert(p);

  fs::path scratch(scratchDir);
  fs::path tabDir = keepArtifacts ? (scratch / "tables") : scratch;
  fs::path bootDir = keepArtifacts ? (scratch / "bootstrap") : scratch;
  fs::create_directories(tabDir);
  if (keepArtifacts)
    fs::create_directories(bootDir);

  // 3. Emit the 3 ObjC lookup tables via objc-writer + independent in-memory verification.
  uint64_t selectorBase = add(source.base, orig.fields[7]);
  for (int ti = 0; ti < 3; ++ti) {
    worker::running();
    auto &t = orig.tables[ti];
    std::string kind = t.kind;
    std::vector<NameEntry> entries;
    std::vector<std::string> objOrder;
    const std::vector<std::string> *orderPtr = nullptr;
    if (ti == 0) {
      entries = std::move(t.entries);
      t.entries.shrink_to_fit();
      entries.reserve(entries.size() + input.selectors.size());
      std::unordered_map<std::string_view, size_t> byName;
      byName.reserve(entries.size() + input.selectors.size());
      for (size_t i = 0; i < entries.size(); ++i)
        byName.emplace(entries[i].name, i);
      for (const auto &s : input.selectors) {
        int64_t rel = int64_t(s.address - selectorBase);
        require(rel >= -(1ll << 31) && rel < (1ll << 31), "selector-relative-range", s.name);
        auto it = byName.find(s.name);
        if (it != byName.end())
          require(entries[it->second].address == s.address, "existing-selector-moved", s.name);
        else {
          size_t idx = entries.size();
          entries.push_back({s.name, s.address, {}});
          byName.emplace(entries[idx].name, idx);
        }
      }
    } else {
      std::set<std::string> replOrig;
      for (const auto &p : replaced)
        if (origOrderSet.count(p))
          replOrig.insert(p);
      std::unordered_map<std::string, NameEntry> result;
      std::unordered_map<std::string, uint64_t> srcNames;
      result.reserve(t.entries.size());
      srcNames.reserve(t.entries.size());
      for (const auto &e : t.entries) {
        srcNames[e.name] = e.address;
        std::vector<std::pair<uint64_t, uint16_t>> objs;
        for (auto [addr, oi] : e.objects) {
          require(oi < orig.order.size(), "orig-objc-owner-range");
          if (!replOrig.count(orig.order[oi]))
            objs.emplace_back(addr, finalIdx.at(orig.order[oi]));
        }
        if (!objs.empty())
          result[e.name] = {e.name, e.address, std::move(objs)};
      }
      t.entries.clear();
      t.entries.shrink_to_fit();
      for (const auto &n : t.objectOrder)
        if (result.count(n))
          objOrder.push_back(n);
      t.objectOrder.clear();
      t.objectOrder.shrink_to_fit();
      const auto &adds = (ti == 1) ? input.classes : input.protocols;
      for (const auto &a : adds) {
        auto fi = finalIdx.find(a.image);
        require(fi != finalIdx.end(), "added-objc-owner-missing", a.image);
        auto sn = srcNames.find(a.name);
        require(sn == srcNames.end() || sn->second == a.nameAddress, "existing-objc-name-moved", a.name);
        auto it = result.find(a.name);
        if (it == result.end()) {
          it = result.emplace(a.name, NameEntry{a.name, a.nameAddress, {}}).first;
          objOrder.push_back(a.name);
        }
        require(it->second.address == a.nameAddress, "added-objc-name-differs", a.name);
        std::pair<uint64_t, uint16_t> obj{a.address, fi->second};
        require(std::find(it->second.objects.begin(), it->second.objects.end(), obj) == it->second.objects.end(),
                "dup-added-objc-obj", a.name);
        it->second.objects.push_back(obj);
      }
      entries.reserve(objOrder.size());
      for (const auto &n : objOrder)
        entries.push_back(std::move(result.at(n)));
      orderPtr = &objOrder;
    }

    const auto &slot = layout.slots.at(kind);
    std::string fixture = buildOtw1Fixture(entries, unsigned(ti + 1), source.base, slot.address, slot.reserve, orderPtr);
    uint64_t entryCount = entries.size(), valCount = 0;
    for (const auto &e : entries)
      valCount += e.objects.size();
    entries.clear();
    entries.shrink_to_fit();
    objOrder.clear();
    objOrder.shrink_to_fit();
    fs::path inPath = tabDir / (kind + ".input"), outPath = tabDir / (kind + ".bin");
    worker::writeNew(inPath.string(), fixture);
    auto proc = worker::runProcess({objcWriterPath, inPath.string(), outPath.string()});
    require(proc.code == 0, "objc-writer-failed", proc.err);
    std::string blob = cache::readFile(outPath.string(), 1u << 29);
    verifyObjCTable(Span(fixture), Span(blob), entryCount, valCount);
    std::string().swap(fixture);
    auto j = json::parse(proc.out);
    require(j.at("bytes").u64() == blob.size() && j.at("source_lookup_keys").u64() == entryCount &&
                j.at("source_lookup_values").u64() == valCount,
            "objc-writer-counts-differ", kind);
    if (!keepArtifacts) {
      fs::remove(inPath);
      fs::remove(outPath);
    }
    res.blobs.push_back({kind, slot.address, std::move(blob)});
  }

  // 4. Relative list-list owner index edits (including Swift template class objects) + scalar slide check.
  auto sourceSlides = cache::familySlides(source);
  FastReader fast(source, sourceSlides);
  auto idxMap = buildIndexMap(orig.order, res.finalOrder, dropped);
  auto templates = templateClassObjects(source, sourceSlides, fast);
  std::set<uint64_t> objects;
  for (const auto &img : source.images) {
    for (const auto &sec : cache::sectionsOf(cache::cachedCommands(source, img.address))) {
      if (sec.name != "__objc_classlist" && sec.name != "__objc_nlclslist")
        continue;
      require((sec.size % 8) == 0, "classlist-alignment");
      for (uint64_t off = 0; off < sec.size; off += 8) {
        uint64_t cls = fast.ptr(sec.address + off);
        require(cls != 0, "null-classlist-object");
        objects.insert(cls);
        uint64_t meta = fast.ptr(cls);
        require(meta != 0, "null-metaclass");
        objects.insert(meta);
      }
    }
  }
  size_t listed = objects.size();
  for (uint64_t cls : templates) {
    require((fast.ptr(cls + 32) & ~7ull) != 0, "template-class-no-ro");
    objects.insert(cls);
  }
  res.templateClassCount = objects.size() - listed;

  std::set<uint64_t> seenLists;
  std::vector<assemble::ByteEdit> listEdits;
  for (uint64_t cls : objects) {
    uint64_t ro = fast.ptr(cls + 32) & ~7ull;
    require(ro != 0, "null-class-ro");
    for (uint64_t roOff : {32ull, 40ull, 64ull}) {
      uint64_t val = fast.ptr(ro + roOff);
      if ((val & 1) == 0)
        continue;
      uint64_t addr = val & ~1ull;
      if (!seenLists.insert(addr).second)
        continue;
      Span hdr = source.read(addr, 8);
      uint32_t stride = hdr.u32(0), count = hdr.u32(4);
      require(stride == 8 && count > 0 && count < 65536, "relative-list-header");
      for (uint32_t i = 0; i < count; ++i) {
        uint64_t field = addr + 8 + 8ull * i;
        uint64_t raw = source.read(field, 8).u64(0);
        auto it = idxMap.find(uint16_t(raw & 65535u));
        require(it != idxMap.end(), "relative-list-owner-missing");
        int64_t delta = int64_t(raw >> 16);
        if (delta & (1ll << 47))
          delta -= (1ll << 48);
        source.read(relAddr(field, delta), 8);
        uint64_t nw = (raw & ~65535ull) | it->second;
        if (nw != raw) {
          std::string before(8, '\0'), after(8, '\0');
          std::memcpy(before.data(), &raw, 8);
          std::memcpy(after.data(), &nw, 8);
          listEdits.push_back({field, std::move(before), std::move(after), "conditional ObjC list owner index"});
        }
        ++res.relativeEntriesCount;
      }
    }
  }
  res.relativeListsCount = seenLists.size();
  res.relativeEditsCount = listEdits.size();
  checkScalarEdits(source, sourceSlides, listEdits);

  // 5. Bootstrap header-info blobs (ro, rw, imageinfo with pbl = 0) + roundtrip check.
  std::map<std::string, std::string> infos;
  for (size_t i = 0; i < orig.order.size(); ++i) {
    Span b = source.read(orig.headerRows[i][1], 8);
    infos[orig.order[i]] = std::string(reinterpret_cast<const char *>(b.data), 8);
  }
  std::set<std::string> seenUpdates;
  for (const auto &u : input.imageInfo) {
    require(u.bytes.size() == 8 && seenUpdates.insert(u.image).second, "dup-or-bad-imageinfo", u.image);
    infos[u.image] = u.bytes;
  }
  uint64_t roAddr = layout.slots.at("ro").address, rwAddr = layout.slots.at("rw").address,
           iiAddr = layout.slots.at("imageinfo").address;
  std::string roBlob, rwBlob, iiBlob;
  putLE(roBlob, identities.size(), 4);
  putLE(roBlob, 24, 4);
  putLE(rwBlob, identities.size(), 4);
  putLE(rwBlob, 8, 4);
  rwBlob.append(identities.size() * 8, '\0');
  iiBlob.reserve(identities.size() * 8);
  for (size_t i = 0; i < identities.size(); ++i) {
    auto it = infos.find(identities[i].image);
    require(it != infos.end(), "missing-final-imageinfo", identities[i].image);
    Span inf(it->second);
    require(inf.u32(0) == 0 && (inf.u32(4) & 8u) != 0, "objc-imageinfo-not-optimized", identities[i].image);
    uint64_t field = roAddr + 8 + 24ull * i;
    int64_t dMh = int64_t(identities[i].mh - field);
    int64_t dInfo = int64_t((iiAddr + 8ull * i) - (field + 8));
    putLE(roBlob, uint64_t(dMh), 8);
    putLE(roBlob, uint64_t(dInfo), 8);
    putLE(roBlob, 0, 8);
    iiBlob.append(it->second);
  }
  require(roBlob.size() <= layout.slots.at("ro").reserve && rwBlob.size() <= layout.slots.at("rw").reserve &&
              iiBlob.size() <= layout.slots.at("imageinfo").reserve,
          "header-allocation-too-small");
  if (keepArtifacts) {
    worker::writeNew((bootDir / "ro.bin").string(), roBlob);
    worker::writeNew((bootDir / "rw.bin").string(), rwBlob);
    worker::writeNew((bootDir / "imageinfo.bin").string(), iiBlob);
  }
  res.blobs.push_back({"ro", roAddr, std::move(roBlob)});
  res.blobs.push_back({"rw", rwAddr, std::move(rwBlob)});
  res.blobs.push_back({"imageinfo", iiAddr, std::move(iiBlob)});

  // 6. Swift owner-index remaps (type, metadata, foreign, descriptor_indexes).
  Span swiftHdr = source.read(add(source.base, source.main().bytes().u64(376)), 104);
  require(swiftHdr.u32(0) == 3 && swiftHdr.u32(4) == 0, "swift-opt-header-version");
  std::set<uint64_t> swiftRoots;
  bool ended = false;
  for (size_t i = 0; i < 12; ++i) {
    uint64_t off = swiftHdr.u64(8 + 8 * i);
    if (off)
      require(!ended && swiftRoots.insert(off).second, "swift-root-gap");
    else {
      require(i >= 5, "swift-root-missing");
      ended = true;
    }
  }
  const char *sKinds[3] = {"type", "metadata", "foreign"};
  for (int i = 0; i < 3; ++i) {
    worker::running();
    uint64_t addr = add(source.base, swiftHdr.u64(8 + 8 * i));
    std::string origData;
    std::string remapped = remapSwiftConformance(source, addr, sKinds[i], idxMap, origData);
    if (keepArtifacts)
      worker::writeNew((bootDir / (std::string("swift-") + sKinds[i] + ".bin")).string(), remapped);
    res.byteEdits.push_back({addr, std::move(origData), std::move(remapped),
                             std::string("Swift owner-index remap ") + sKinds[i]});
  }
  uint64_t dataRoot = add(source.base, swiftHdr.u64(32));
  Span pHead = source.read(dataRoot, 48);
  require(pHead.u32(0) == 1 && (pHead.u32(4) == 4 || pHead.u32(4) == 5), "swift-prespec-version");
  uint64_t descAddr = fast.ptr(add(dataRoot, 40));
  uint64_t descCount = source.read(descAddr, 8).u64(0);
  require(descCount > 0 && descCount <= (1u << 24), "swift-descriptor-count");
  uint64_t auxAddr = descAddr + 8 + 8 * descCount;
  Span auxSpan = source.read(auxAddr, descCount * 2);
  std::string origAux(reinterpret_cast<const char *>(auxSpan.data), auxSpan.size), newAux = origAux;
  uint64_t occupied = 0;
  for (uint64_t i = 0; i < descCount; ++i) {
    if ((i & 65535u) == 0)
      worker::running();
    if (fast.ptr(descAddr + 8 + 8 * i) != 0) {
      uint16_t cur = auxSpan.u16(i * 2);
      auto it = idxMap.find(cur);
      require(it != idxMap.end(), "descriptor-owner-missing");
      std::memcpy(newAux.data() + i * 2, &it->second, 2);
      ++occupied;
    }
  }
  require(occupied > 0, "swift-descriptor-empty");
  res.descriptorCount = descCount;
  res.descriptorOccupied = occupied;
  if (keepArtifacts)
    worker::writeNew((bootDir / "swift-descriptor-indexes.bin").string(), newAux);
  res.byteEdits.push_back(
      {auxAddr, std::move(origAux), std::move(newAux), "Swift owner-index remap descriptor_indexes"});

  // 7. Global ObjC optimization roots (dyld header + libobjc __objc_opt_ro).
  auto libobjcIt = std::find_if(source.images.begin(), source.images.end(),
                                [](const cache::ImageEntry &e) { return e.path == "/usr/lib/libobjc.A.dylib"; });
  require(libobjcIt != source.images.end(), "libobjc-missing");
  uint64_t legacyAddr = 0;
  for (const auto &sec : cache::sectionsOf(cache::cachedCommands(source, libobjcIt->address)))
    if (sec.segment == "__TEXT" && sec.name == "__objc_opt_ro") {
      require(legacyAddr == 0, "legacy-objc-root-ambiguous");
      legacyAddr = sec.address;
    }
  require(legacyAddr != 0, "legacy-objc-root-missing");
  Span origRootSpan = source.read(orig.optsAddr, orig.optsSize);
  Span origLegSpan = source.read(legacyAddr, 48);
  std::string origRoot(reinterpret_cast<const char *>(origRootSpan.data), origRootSpan.size);
  std::string origLeg(reinterpret_cast<const char *>(origLegSpan.data), origLegSpan.size);
  std::string newRoot = origRoot, newLeg = origLeg;
  require(origLegSpan.u32(0) == 16 && origLegSpan.u32(4) == 6, "legacy-objc-root-version");
  require(origLegSpan.i32(16) == 0 && origLegSpan.i32(20) == 0 && origLegSpan.i32(28) == 0, "legacy-compat-nonempty");
  bool legacySel = (origLegSpan.i32(8) != 0) || (orig.optsSize == 72);
  struct RootField {
    size_t fldIdx, legByteOff;
    const char *slot;
  };
  for (const auto &rf : std::array<RootField, 5>{{{2, 12, "ro"}, {3, 24, "rw"}, {4, 8, "selector"}, {5, 32, "class"},
                                                  {6, 36, "protocol"}}}) {
    uint64_t target = layout.slots.at(rf.slot).address;
    require(target > source.base, "objc-root-target");
    uint64_t relBase = target - source.base;
    if (std::string_view(rf.slot) == "selector" && !legacySel) {
      std::memcpy(newRoot.data() + 8 + 8 * (rf.fldIdx - 2), &relBase, 8);
      continue;
    }
    require(relAddr(legacyAddr, origLegSpan.i32(rf.legByteOff)) == add(source.base, orig.fields[rf.fldIdx]),
            "legacy-global-roots-differ", rf.slot);
    int64_t delta = int64_t(target - legacyAddr);
    require(delta != 0 && delta >= -(1ll << 31) && delta < (1ll << 31), "legacy-root-overflow", rf.slot);
    int32_t d32 = int32_t(delta);
    std::memcpy(newRoot.data() + 8 + 8 * (rf.fldIdx - 2), &relBase, 8);
    std::memcpy(newLeg.data() + rf.legByteOff, &d32, 4);
  }
  require(relAddr(legacyAddr, origLegSpan.i64(40)) == add(source.base, orig.fields[7]), "legacy-sel-base-differs");
  res.byteEdits.push_back({orig.optsAddr, origRoot, newRoot, "global ObjC root"});
  res.byteEdits.push_back({legacyAddr, origLeg, newLeg, "global ObjC root"});
  for (auto &e : listEdits)
    res.byteEdits.push_back(std::move(e));

  if (keepArtifacts) {
    json::Array orderArr;
    for (const auto &p : res.finalOrder)
      orderArr.emplace_back(p);
    worker::writeNew((tabDir / "objc-order.json").string(), json::dump(json::Value(std::move(orderArr))) + "\n");
    json::Array rootArr;
    auto pushRoot = [&](uint64_t addr, const std::string &bef, const std::string &aft) {
      char buf[32];
      std::snprintf(buf, sizeof buf, "0x%llx", static_cast<unsigned long long>(addr));
      json::Object o;
      o.set("address", buf);
      o.set("expected", cache::hexBytes(reinterpret_cast<const uint8_t *>(bef.data()), bef.size()));
      o.set("replacement", cache::hexBytes(reinterpret_cast<const uint8_t *>(aft.data()), aft.size()));
      rootArr.emplace_back(std::move(o));
    };
    pushRoot(orig.optsAddr, origRoot, newRoot);
    pushRoot(legacyAddr, origLeg, newLeg);
    worker::writeNew((bootDir / "root-edits.json").string(),
                     json::dump(json::Value(std::move(rootArr)), {true, false}) + "\n");
    json::Array relArr;
    for (size_t i = 6; i < res.byteEdits.size(); ++i) {
      const auto &e = res.byteEdits[i];
      json::Object o;
      o.set("address", e.address);
      o.set("expected", cache::hexBytes(reinterpret_cast<const uint8_t *>(e.before.data()), e.before.size()));
      o.set("replacement", cache::hexBytes(reinterpret_cast<const uint8_t *>(e.after.data()), e.after.size()));
      relArr.emplace_back(std::move(o));
    }
    json::Object relDoc;
    relDoc.set("class_and_metaclass_objects", objects.size());
    relDoc.set("template_objects", res.templateClassCount);
    relDoc.set("lists", res.relativeListsCount);
    relDoc.set("entries", res.relativeEntriesCount);
    relDoc.set("changed_entries", res.relativeEditsCount);
    relDoc.set("edits", std::move(relArr));
    worker::writeNew((tabDir / "relative-list-index-edits.json").string(),
                     json::dump(json::Value(std::move(relDoc)), {true, false}) + "\n");
  }
  return res;
}

void checkDisjointFromProvider(const GlobalObjCResult &globalRes, const std::vector<assemble::Blob> &providerBlobs,
                               const std::vector<assemble::ByteEdit> &providerByteEdits,
                               const std::vector<assemble::PointerEdit> &providerPointerEdits) {
  std::vector<std::pair<uint64_t, uint64_t>> own;
  for (const auto &b : globalRes.blobs)
    own.push_back({b.address, add(b.address, b.data.size())});
  for (const auto &e : globalRes.byteEdits)
    own.push_back({e.address, add(e.address, e.before.size())});
  std::sort(own.begin(), own.end());
  for (size_t i = 0; i + 1 < own.size(); ++i)
    require(own[i].second <= own[i + 1].first, "global-objc-overlap");
  auto check = [&](uint64_t s, uint64_t len) {
    uint64_t e = add(s, len);
    auto it = std::lower_bound(own.begin(), own.end(), s,
                               [](const std::pair<uint64_t, uint64_t> &r, uint64_t st) { return r.second <= st; });
    require(it == own.end() || !(it->first < e && s < it->second), "global-provider-overlap");
  };
  for (const auto &b : providerBlobs)
    check(b.address, b.data.size());
  for (const auto &e : providerByteEdits)
    check(e.address, e.before.size());
  for (const auto &p : providerPointerEdits)
    check(p.address, 8);
}

namespace {

json::Value readJsonFile(const fs::path &p) {
  cache::MappedFile mf(p.string());
  return json::parse(std::string_view(reinterpret_cast<const char *>(mf.bytes().data), mf.bytes().size));
}

int run() {
  std::string sourcePath = hao_req_string("source-family"), candPath = hao_req_string("candidate-family"),
              planPath = hao_req_string("plan"), allocPath = hao_req_string("allocation"),
              tablesInputPath = hao_req_string("tables-input"), writerPath = hao_req_string("objc-writer"),
              writerSha = hao_req_string_or("objc-writer-sha256", "");
  int64_t images = hao_req_int("images"), subcaches = hao_req_int("subcaches");
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  hao_phase_t phase = {"global-objc", "tables", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase("global-objc");
  return worker::guarded([&]() -> int {
    fs::path out = hao_out();
    require(fs::is_empty(out), "output-not-empty", out.string());
    Family source(sourcePath);
    Family candidate(candPath, cache::Contract{uint32_t(images), uint32_t(subcaches)});
    json::Value plan = readJsonFile(planPath);
    json::Value allocDoc = readJsonFile(allocPath);
    assemble::MetadataLayout layout = assemble::parseAndValidateLayout(allocDoc, candidate, plan);
    TablesInput input = parseTablesInput(readJsonFile(tablesInputPath));
    GlobalObjCResult res =
        buildGlobalObjC(source, candidate, input, layout, writerPath, writerSha, out.string(), true);
    source.unchanged();
    candidate.unchanged();
    json::Object rep;
    rep.set("final_objc_count", res.finalOrder.size());
    rep.set("template_objects", res.templateClassCount);
    rep.set("relative_lists", res.relativeListsCount);
    rep.set("relative_entries", res.relativeEntriesCount);
    rep.set("relative_edits", res.relativeEditsCount);
    rep.set("descriptors", res.descriptorCount);
    rep.set("descriptors_occupied", res.descriptorOccupied);
    worker::writeNew((out / "report.json").string(), json::dump(json::Value(std::move(rep))) + "\n");
    return hao_done();
  });
}

cache::Operation operation("global-objc", run);

} // namespace
} // namespace tables
