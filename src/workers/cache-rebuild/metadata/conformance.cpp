// Operation "swift-conformance" and in-process conformance::rebuild:
// replaces dyld_rebuild/swift_conformance.py:regenerate without Python.
#include "conformance.h"
#include "../core/macho.h"
#include "../core/operation.h"
#include "../core/slide.h"
#include "../core/writer.h"
#include "../worker.h"
#include "hao_worker.h"
#include "swift_rows.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <map>
#include <set>
#include <unordered_map>

namespace conformance {
namespace {
namespace fs = std::filesystem;
namespace json = cache::json;
using cache::add;
using cache::Family;
using cache::Span;

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

constexpr uint32_t kSwc1Magic = 0x31435753;
constexpr const char *kKinds[3] = {"type", "metadata", "foreign"};

uint64_t relAddr(uint64_t base, int64_t delta) {
  if (delta >= 0)
    return add(base, static_cast<uint64_t>(delta));
  uint64_t mag = uint64_t(0) - static_cast<uint64_t>(delta);
  require(mag <= base, "conformance-relative-underflow");
  return base - mag;
}

// Decodes slid pointers in writable mappings on demand, caching one 4 KiB page at a time.
class PointerReader {
  const Family &family;
  std::vector<cache::FamilySlide> slides;
  const cache::FamilySlide *last = nullptr;
  uint32_t page = 0;
  std::unordered_map<uint64_t, uint64_t> decoded;

public:
  explicit PointerReader(const Family &f) : family(f), slides(cache::familySlides(f)) {}
  uint64_t read(uint64_t address) {
    uint64_t raw = family.read(address, 8).u64(0);
    for (const auto &s : slides) {
      const auto &m = family.files[s.file]->mappings[s.mapping];
      if (!cache::within(m.address, m.size, address, 8))
        continue;
      uint64_t off = address - m.address;
      if (last != &s || page != off / 4096) {
        last = &s;
        page = static_cast<uint32_t>(off / 4096);
        decoded.clear();
        s.info.page(page, [&](uint64_t at, uint64_t word) { decoded.emplace(at, s.info.decode(word)); });
      }
      auto it = decoded.find(off);
      return it == decoded.end() ? raw : it->second;
    }
    return raw;
  }
};

struct ObjcContext {
  std::unordered_map<uint64_t, uint64_t> owners;
  std::unordered_map<std::string_view, std::vector<uint64_t>> classes;
};

ObjcContext readObjcContext(const Family &family) {
  auto main = family.main().bytes();
  uint64_t root = add(family.base, main.u64(464)), size = main.u64(472);
  require(size == 72 || size == 136, "objc-header-size");
  auto hdr = family.read(root, 72);
  require(hdr.u32(0) == (size == 72 ? 2u : 4u) && hdr.u32(4) == 6u, "objc-header-version");
  uint64_t ro = add(family.base, hdr.u64(8)), classTable = add(family.base, hdr.u64(32));

  ObjcContext ctx;
  auto roHead = family.read(ro, 8);
  uint32_t count = roHead.u32(0);
  require(count > 0 && count < 65536 && roHead.u32(4) == 24, "objc-owner-table");
  auto rows = family.read(add(ro, 8), 24ull * count);
  for (uint32_t i = 0; i < count; ++i) {
    uint64_t field = add(ro, 8 + 24ull * i);
    uint64_t mh = relAddr(field, rows.i64(24ull * i));
    require(family.imageAt(mh).has_value() && ctx.owners.emplace(mh, i).second, "objc-owner-identity");
  }

  auto th = family.read(classTable, 1056);
  uint32_t cap = th.u32(4), used = th.u32(8), mask = th.u32(16);
  require(!th.u32(0) && !th.u32(20) && cap && cap <= (1u << 22) && !(cap & (cap - 1)) && used && used <= cap &&
              mask < (1u << 22) && !(mask & (mask + 1)),
          "objc-class-table-header");
  uint64_t offsetsAt = 1056ull + mask + 1 + cap, prefixSize = offsetsAt + 4ull * cap;
  auto prefix = family.read(classTable, prefixSize);
  auto values = family.read(add(classTable, prefixSize), 8ull * cap);
  uint32_t dupCount = family.read(add(classTable, prefixSize + 8ull * cap), 4).u32(0);
  require(dupCount <= (1u << 22), "objc-class-duplicates");
  auto dups = family.read(add(classTable, prefixSize + 8ull * cap + 4), 8ull * dupCount);
  ctx.classes.reserve(used);
  for (uint32_t i = 0; i < cap; ++i) {
    if ((i & 65535) == 0)
      worker::running();
    int32_t delta = prefix.i32(offsetsAt + 4ull * i);
    if (!delta)
      continue;
    auto name = family.cstringAt(relAddr(classTable, delta), 1u << 20);
    uint64_t raw = values.u64(8ull * i);
    require(raw != 0, "objc-class-missing-value");
    auto &vec = ctx.classes[name];
    auto pushObj = [&](uint64_t v) { vec.push_back(add(family.base, (v >> 1) & ((1ull << 47) - 1))); };
    if (raw & 1) {
      uint64_t first = (raw >> 1) & ((1ull << 47) - 1), n = raw >> 48;
      require(n >= 2 && first + n <= dupCount, "objc-class-dup-range");
      for (uint64_t j = 0; j < n; ++j)
        pushObj(dups.u64(8ull * (first + j)));
    } else {
      pushObj(raw);
    }
  }
  return ctx;
}

std::pair<uint64_t, std::string_view> foreignName(const Family &family, uint64_t address, bool importInfo) {
  uint64_t start = address, end = add(address, family.cstringAt(address, 1 << 20).size());
  if (importInfo) {
    uint64_t cursor = end;
    for (;;) {
      uint64_t comp = add(cursor, 1);
      auto val = family.cstringAt(comp, 1 << 20);
      cursor = add(comp, val.size());
      require(cursor - address <= 65536, "swift-import-info-size");
      if (val.empty())
        break;
      if (val.front() == 'N') {
        start = comp + 1;
        end = cursor;
      } else if (val.front() == 'S' || val.front() == 'R') {
        end = cursor;
      }
    }
  }
  require(end >= start && end - start < 65536, "swift-name-extent");
  return {start, family.read(start, end - start).text()};
}

template <typename T> void appendWord(intake::Bytes &out, T v) {
  auto p = reinterpret_cast<const uint8_t *>(&v);
  out.insert(out.end(), p, p + sizeof(v));
}

struct RawTable {
  intake::Bytes bytes;
  uint32_t count = 0;
  void init(uint32_t kind) {
    appendWord(bytes, kSwc1Magic);
    appendWord(bytes, kind);
    appendWord(bytes, uint32_t{0});
  }
  void addRow(uint64_t k, uint64_t p, uint64_t v, std::string_view name = {}) {
    require(count < 1000000 && bytes.size() + 24 + name.size() <= (128ull << 20), "swift-input-size");
    ++count;
    appendWord(bytes, k);
    appendWord(bytes, p);
    appendWord(bytes, v);
    bytes.insert(bytes.end(), name.begin(), name.end());
  }
};

struct SwiftRoots {
  std::array<uint64_t, 3> tables{};
  std::vector<uint64_t> otherRoots;
};

SwiftRoots readSwiftRoots(const Family &family) {
  auto hdr = family.read(add(family.base, family.main().bytes().u64(376)), 104);
  require(hdr.u32(0) == 3 && !hdr.u32(4), "swift-root-version");
  SwiftRoots r;
  std::set<uint64_t> seen;
  bool ended = false;
  for (size_t i = 0; i < 12; ++i) {
    uint64_t off = hdr.u64(8 + 8 * i);
    if (!off) {
      require(i >= 5, "swift-root-missing");
      ended = true;
      continue;
    }
    require(!ended && seen.insert(off).second, "swift-root-alias");
    uint64_t addr = add(family.base, off);
    if (i < 3)
      r.tables[i] = addr;
    else
      r.otherRoots.push_back(addr);
  }
  return r;
}

using RowKey = std::array<uint64_t, 3>;

struct DecodedTable {
  uint64_t byteSize = 0, groups = 0;
  std::vector<RowKey> rows;
};

DecodedTable decodeConformanceTable(Span mem, bool foreign) {
  require(mem.size >= 1056, "swift-table-short");
  uint32_t cap = mem.u32(0), occ = mem.u32(4), shift = mem.u32(8), mask = mem.u32(12), sent = mem.u32(16),
           rounded = mem.u32(20);
  require(cap && cap <= (1u << 22) && !(cap & (cap - 1)) && occ <= cap &&
              shift == 64u - static_cast<unsigned>(__builtin_ctz(cap)) && mask < (1u << 22) && !(mask & (mask + 1)) &&
              rounded == std::max(mask + 1, 4u) && sent == UINT32_MAX,
          "swift-table-header");
  uint32_t offsetsAt = 1056 + rounded + cap, prefix = offsetsAt + 4 * cap;
  std::vector<uint32_t> starts;
  starts.reserve(occ);
  for (uint32_t i = 0; i < cap; ++i) {
    uint32_t pos = mem.u32(offsetsAt + 4ull * i);
    if (pos != sent) {
      require(pos >= prefix && (pos - prefix) % 24 == 0 && (pos - prefix) / 24 < 1000000, "swift-table-bucket");
      starts.push_back(pos);
    }
  }
  require(starts.size() == occ, "swift-table-occupied");
  std::sort(starts.begin(), starts.end());
  uint32_t end = prefix;
  if (!starts.empty()) {
    require(starts.front() == prefix, "swift-table-hole");
    end = starts.back();
    bool more = false;
    do {
      require((end - prefix) / 24 < 1000000, "swift-table-limit");
      more = (mem.u64(end + 16) & 1) != 0;
      end += 24;
    } while (more);
  }
  DecodedTable out{end, occ, {}};
  out.rows.reserve((end - prefix) / 24);
  std::array<uint64_t, 4> prev{};
  for (size_t i = 0; i < starts.size(); ++i) {
    uint32_t start = starts[i], next = i + 1 < starts.size() ? starts[i + 1] : end;
    require(start < next, "swift-table-alias");
    uint64_t ka = mem.u64(start), kb = mem.u64(start + 8);
    for (uint32_t p = start; p < next; p += 24) {
      uint64_t a = mem.u64(p), b = mem.u64(p + 8), raw = mem.u64(p + 16);
      require(a == ka && b == kb && bool(raw & 1) == (p + 24 < next), "swift-table-chain");
      std::array<uint64_t, 4> ord = foreign ? std::array<uint64_t, 4>{a & ((1ull << 48) - 1), a >> 48, b, raw & ~1ull}
                                            : std::array<uint64_t, 4>{a, 0, b, raw & ~1ull};
      require(prev <= ord, "swift-table-order");
      prev = ord;
      out.rows.push_back({a, b, raw & ~1ull});
    }
  }
  return out;
}

std::vector<RowKey> readSwc1Rows(Span in, uint32_t expectKind) {
  require(in.size >= 12 && in.u32(0) == kSwc1Magic && in.u32(4) == expectKind, "swc1-header");
  uint32_t count = in.u32(8);
  std::vector<RowKey> rows;
  rows.reserve(count);
  uint64_t pos = 12;
  for (uint32_t i = 0; i < count; ++i) {
    uint64_t a = in.u64(pos), b = in.u64(pos + 8), raw = in.u64(pos + 16);
    pos += 24;
    if (expectKind == 2)
      pos = add(pos, a >> 48);
    rows.push_back({a, b, raw});
  }
  require(pos == in.size, "swc1-trailing");
  return rows;
}

std::pair<uint64_t, uint64_t> rowDiff(const std::vector<RowKey> &before, const std::vector<RowKey> &after) {
  std::map<RowKey, int64_t> delta;
  for (const auto &r : after)
    ++delta[r];
  for (const auto &r : before)
    --delta[r];
  uint64_t added = 0, removed = 0;
  for (const auto &[_, n] : delta) {
    if (n > 0)
      added += static_cast<uint64_t>(n);
    else if (n < 0)
      removed += static_cast<uint64_t>(-n);
  }
  return {added, removed};
}

std::pair<std::array<std::string, 3>, std::map<std::string, uint64_t>> scanFamily(const Family &family) {
  ObjcContext objc = readObjcContext(family);
  PointerReader ptr(family);
  auto offset = [&](uint64_t addr) {
    require(addr >= family.base && addr - family.base < (1ull << 47), "swift-relative-range");
    family.read(addr, 1);
    return addr - family.base;
  };
  auto relative = [&](uint64_t field, bool indirect) {
    int32_t delta = family.read(field, 4).i32(0);
    uint64_t target = relAddr(field, indirect ? (delta & ~1) : delta);
    return indirect && (delta & 1) ? ptr.read(target) : target;
  };
  std::array<RawTable, 3> raw;
  for (uint32_t i = 0; i < 3; ++i)
    raw[i].init(i);
  std::unordered_map<std::string_view, uint64_t> firstForeign;
  std::map<std::string, uint64_t> stats;
  for (const auto &image : family.images) {
    worker::running();
    for (const auto &sect : cache::sectionsOf(cache::cachedCommands(family, image.address))) {
      if (sect.segment != "__TEXT" || sect.name != "__swift5_proto")
        continue;
      require(sect.size % 4 == 0 && sect.size / 4 <= 1000000, "swift-section-size");
      require(!sect.size || objc.owners.count(image.address), "swift-image-has-no-owner");
      ++stats["images"];
      uint64_t owner = sect.size ? objc.owners.at(image.address) : 0;
      for (uint64_t i = 0; i < sect.size; i += 4) {
        if ((i & 4095) == 0)
          worker::running();
        uint64_t desc = relative(add(sect.address, i), false);
        uint64_t proto = relative(desc, true);
        ++stats["descriptors"];
        if (!proto) {
          ++stats["weak_protocols"];
          continue;
        }
        uint64_t b = offset(proto), val = (owner << 48) | (offset(desc) << 1);
        uint32_t kind = (family.read(desc + 12, 4).u32(0) >> 3) & 7;
        require(kind <= 3, "swift-type-reference-kind");
        uint64_t field = desc + 4;
        int32_t delta = family.read(field, 4).i32(0);
        bool indirect = kind == 1 || kind == 3;
        uint64_t target = relAddr(field, indirect ? (delta & ~1) : delta);
        if (indirect)
          target = ptr.read(target);
        if (!target) {
          ++stats["weak_types"];
          continue;
        }
        if (kind < 2) {
          raw[0].addRow(offset(target), b, val);
          uint32_t flags = family.read(target, 4).u32(0) >> 16;
          if ((flags & 3) == 2) {
            auto [at, name] = foreignName(family, relative(target + 8, false), (flags & 4) != 0);
            auto it = firstForeign.emplace(name, offset(at)).first;
            raw[2].addRow(it->second | (uint64_t(name.size()) << 48), b, val, name);
          }
        } else if (kind == 2) {
          auto it = objc.classes.find(family.cstringAt(target, 1 << 20));
          stats["unresolved_class_names"] += (it == objc.classes.end() || it->second.empty());
          if (it != objc.classes.end())
            for (uint64_t addr : it->second)
              raw[1].addRow(offset(addr), b, val);
        } else {
          raw[1].addRow(offset(target), b, val);
        }
      }
    }
    hao_add(1);
  }
  std::array<std::string, 3> inputs;
  for (uint32_t i = 0; i < 3; ++i) {
    std::memcpy(raw[i].bytes.data() + 8, &raw[i].count, 4);
    inputs[i] = intake::canonicalSwiftRows(raw[i].bytes, false);
  }
  return {std::move(inputs), std::move(stats)};
}

// Finds the exact byte extent of an existing conformance table inside FAMILY.
DecodedTable readExistingTable(const Family &family, uint64_t addr, bool foreign) {
  auto loc = family.locate(addr, 1056);
  const auto &cf = *family.files[loc.file];
  uint64_t maxAvail = 0;
  for (const auto &m : cf.mappings)
    if (cache::within(m.address, m.size, addr, 1056)) {
      maxAvail = m.address + m.size - addr;
      break;
    }
  require(maxAvail >= 1056, "swift-existing-table-mapping");
  return decodeConformanceTable(cf.bytes().sub(loc.offset, maxAvail), foreign);
}

} // namespace

Result rebuild(const Family &family, const std::string &writerPath, const std::string &writerSha256,
               const std::string &scratchDir, unsigned) {
  if (!writerSha256.empty())
    require(cache::MappedFile(writerPath).sha256() == writerSha256, "writer-differs", writerPath);
  auto [inputs, stats] = scanFamily(family);
  SwiftRoots roots = readSwiftRoots(family);
  Result out;
  out.scanStats = std::move(stats);
  std::vector<std::pair<uint64_t, uint64_t>> extents;
  for (uint32_t i = 0; i < 3; ++i) {
    worker::running();
    std::string kind = kKinds[i];
    std::string inPath = scratchDir + "/" + kind + ".input", binPath = scratchDir + "/" + kind + ".bin";
    worker::writeNew(inPath, inputs[i]);
    auto proc = worker::runProcess({writerPath, inPath, binPath});
    require(proc.code == 0, "conformance-writer-failed", proc.err);
    std::string blob = cache::readFile(binPath, 256ull << 20);
    DecodedTable emitted = decodeConformanceTable(Span(blob), i == 2);
    require(emitted.byteSize == blob.size(), "conformance-trailing-bytes", kind);
    auto expected = readSwc1Rows(Span(inputs[i]), i);
    require(emitted.rows == expected, "conformance-roundtrip-differs", kind);
    auto j = json::parse(proc.out);
    require(j.at("keys").u64() == emitted.groups && j.at("values").u64() == expected.size() &&
                j.at("bytes").u64() == blob.size() && j.at("misses_checked").u64() == emitted.groups,
            "conformance-oracle-counts", kind);

    uint64_t addr = roots.tables[i];
    DecodedTable old = readExistingTable(family, addr, i == 2);
    require(blob.size() <= old.byteSize, "conformance-exceeds-reservation", kind);
    extents.push_back({addr, add(addr, old.byteSize)});
    auto loc = family.locate(addr, old.byteSize);
    const auto &cf = *family.files[loc.file];
    for (size_t m = 0; m < cf.mappings.size(); ++m) {
      if (cache::within(cf.mappings[m].address, cf.mappings[m].size, addr, old.byteSize))
        require((cf.mappings[m].initial & 2) == 0 && cf.slides[m].size == 0, "conformance-mapping-writable", kind);
    }
    std::string padded = blob;
    padded.resize(old.byteSize, '\0');
    if (!Span(padded).equals(family.read(addr, old.byteSize)))
      out.overlays.push_back({loc.file, loc.offset, std::move(padded)});
    auto [added, removed] = rowDiff(old.rows, expected);
    out.tables[i] = {kind, cache::Sha256::hexOf(Span(blob)), addr, old.byteSize, blob.size(),
                     emitted.groups, expected.size(), emitted.groups, added, removed};
  }
  std::sort(extents.begin(), extents.end());
  for (size_t i = 0; i + 1 < extents.size(); ++i)
    require(extents[i].second <= extents[i + 1].first, "conformance-reservations-overlap");
  for (auto [lo, hi] : extents)
    for (uint64_t r : roots.otherRoots)
      require(!(lo <= r && r < hi), "conformance-overlaps-prespecialization");
  return out;
}

namespace {

cache::Written writeSignedFile(const fs::path &dst, const cache::CacheFile &src,
                               const std::vector<std::pair<uint64_t, Span>> &overlays, unsigned threads) {
  static const uint8_t zero[16] = {};
  cache::Content content(src.signatureOffset);
  content.source(0, src.bytes().sub(0, src.signatureOffset));
  content.overlay(88, Span(zero, 16));
  for (const auto &[off, bytes] : overlays)
    content.overlay(off, bytes);
  content.seal();
  cache::WriteOptions opt;
  opt.threads = threads;
  opt.hashOnWrite = true;
  opt.original = &src.file;
  opt.stopping = [] { return hao_stopping(); };
  opt.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
  return cache::writeSigned(dst.string(), content, cache::inspectSignature(src.bytes(), false).identifier,
                            src.mappings.at(0).size, opt);
}

int run() {
  std::string familyPath = hao_req_string("family"), writerPath = hao_req_string("writer"),
              writerSha = hao_req_string_or("writer-sha256", ""),
              stage = hao_req_string_or("stage", "metadata-bootstrap");
  int64_t images = hao_req_int("images"), subcaches = hao_req_int("subcaches"),
          threads = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (images <= 0 || images >= 65536 || subcaches <= 0 || subcaches > 64 || threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "family", "problem", "geometry", nullptr);
  hao_phase_t phases[] = {{"swift-conformance", "images", HAO_UNKNOWN, 5}, {"write-conformance", "bytes", HAO_UNKNOWN, 5}};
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

    Family family(familyPath, cache::Contract{uint32_t(images), uint32_t(subcaches)});
    require(stage == "metadata-bootstrap" ||
                (family.main().bytes().u64(336) == 0 && family.main().bytes().u64(344) == 0),
            "conformance-after-programs");
    hao_phase("swift-conformance");
    hao_total(images);
    fs::path tablesDir = out / "tables", famDir = out / "family";
    fs::create_directory(tablesDir);
    fs::create_directory(famDir);
    Result res = rebuild(family, writerPath, writerSha, tablesDir.string(), unsigned(threads));

    hao_phase("write-conformance");
    std::map<size_t, std::vector<std::pair<uint64_t, Span>>> byFile;
    for (const auto &o : res.overlays)
      byFile[o.file].emplace_back(o.offset, Span(o.bytes));
    std::map<size_t, std::array<uint8_t, 16>> uuids;
    std::map<std::string, cache::Written> written;
    uint64_t totalWrite = family.main().bytes().size;
    for (const auto &[idx, _] : byFile)
      if (idx > 0)
        totalWrite += family.files[idx]->bytes().size;
    hao_total(static_cast<int64_t>(totalWrite));

    for (size_t i = 1; i < family.files.size(); ++i) {
      fs::path dst = famDir / family.files[i]->name();
      if (byFile.count(i)) {
        auto w = writeSignedFile(dst, *family.files[i], byFile[i], unsigned(threads));
        uuids[i] = w.uuid;
        written[family.files[i]->name()] = w;
      } else {
        worker::cloneFile(family.files[i]->file.path, dst.string());
      }
    }
    auto mainOverlays = byFile[0];
    uint32_t suboff = family.main().bytes().u32(392);
    for (const auto &[idx, id] : uuids)
      mainOverlays.emplace_back(suboff + 56ull * (idx - 1), Span(id.data(), 16));
    written[family.main().name()] = writeSignedFile(famDir / family.main().name(), family.main(), mainOverlays, unsigned(threads));

    // Read back the three conformance tables from the written family.
    Family checked((famDir / family.main().name()).string(), cache::Contract{uint32_t(images), uint32_t(subcaches)});
    SwiftRoots roots = readSwiftRoots(checked);
    for (uint32_t i = 0; i < 3; ++i) {
      auto t = readExistingTable(checked, roots.tables[i], i == 2);
      require(cache::Sha256::hexOf(checked.read(roots.tables[i], t.byteSize)) == res.tables[i].sha256,
              "conformance-readback-differs", kKinds[i]);
    }
    json::Object rep, tabObj, scanObj;
    rep.set("schema", 1);
    rep.set("stage", "swift-conformance-regenerated");
    rep.set("cache_uuid", cache::hexBytes(checked.main().bytes().at(88, 16), 16));
    for (const auto &[k, v] : res.scanStats)
      scanObj.set(k, v);
    rep.set("scan", std::move(scanObj));
    for (const auto &t : res.tables) {
      json::Object row;
      row.set("address", t.address);
      row.set("bytes", t.bytes);
      row.set("original_bytes", t.originalBytes);
      row.set("keys", t.keys);
      row.set("values", t.values);
      row.set("misses_checked", t.missesChecked);
      row.set("added", t.added);
      row.set("removed", t.removed);
      row.set("sha256", t.sha256);
      tabObj.set(t.kind, std::move(row));
    }
    rep.set("tables", std::move(tabObj));
    worker::writeNew((famDir / "report.json").string(), json::dump(json::Value(std::move(rep))) + "\n");
    family.unchanged();
    cleaner.kept = true;
    return hao_done();
  });
}

cache::Operation operation("swift-conformance", run);
} // namespace
} // namespace conformance
