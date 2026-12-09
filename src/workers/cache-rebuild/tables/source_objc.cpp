#include "core/family.h"
#include "core/json.h"
#include "core/operation.h"
#include "hao_worker.h"
#include "intake.h"
#include "worker.h"
#include "source_swift.h"
#include "llvm/Support/FormatVariadic.h"
#include <algorithm>
#include <numeric>
#include <unordered_set>

namespace {
using cache::add;
using cache::Family;
using cache::require;
using cache::Span;
using llvm::json::Array;
using llvm::json::Object;
using llvm::json::Value;

uint64_t relative(uint64_t address, int64_t delta) {
  if (delta >= 0)
    return add(address, static_cast<uint64_t>(delta));
  auto magnitude = uint64_t(0) - static_cast<uint64_t>(delta);
  require(magnitude <= address, "objc-source-relative");
  return address - magnitude;
}

void put(std::string &out, uint64_t word, unsigned size) {
  for (unsigned i = 0; i < size; ++i) {
    out.push_back(static_cast<char>(word & 255));
    word >>= 8;
  }
}

struct Header {
  uint64_t root, ro, rw;
  std::array<uint64_t, 3> tables;
  Array fields, rows, order;
};

Header readHeader(const Family &family) {
  auto main = family.main().bytes();
  uint64_t root = add(family.base, main.u64(464)), size = main.u64(472);
  require(size == 72 || size == 136, "objc-source-root-size");
  auto data = family.read(root, size);
  require(data.u32(0) == (size == 72 ? 2 : 4) && data.u32(4) == 6,
          "objc-source-root");
  auto target = [&](size_t i) { return add(family.base, data.u64(i)); };
  Header h{root, target(8), target(16), {target(24), target(32), target(40)},
           {},   {},        {}};
  h.fields.push_back(data.u32(0));
  h.fields.push_back(data.u32(4));
  for (size_t i = 8; i < 72; i += 8)
    h.fields.push_back(data.u64(i));
  auto ro = family.read(h.ro, 8), rw = family.read(h.rw, 8);
  uint32_t count = ro.u32(0);
  require(count > 0 && count < 65536 && ro.u32(4) == 24 && rw.u32(0) == count &&
              rw.u32(4) == 8,
          "objc-source-header-shape");
  auto writable = family.read(add(h.rw, 8), 8ull * count);
  require(std::all_of(writable.data, writable.data + writable.size,
                      [](uint8_t v) { return !v; }),
          "objc-source-header-rw");
  auto rows = family.read(add(h.ro, 8), 24ull * count);
  uint64_t last = 0;
  for (size_t i = 0; i < count; ++i) {
    uint64_t pos = 24 * i, field = add(h.ro, 8 + pos);
    require(rows.i64(pos + 16) != 0, "objc-source-loader");
    auto mh = relative(field, rows.i64(pos)),
         info = relative(add(field, 8), rows.i64(pos + 8)),
         loader = relative(add(field, 16), rows.i64(pos + 16));
    auto image = family.imageAt(mh);
    require(mh > last && info && loader && image,
            "objc-source-header-identity");
    h.rows.push_back(Array{mh, info, loader});
    h.order.push_back(family.images[*image].path);
    last = mh;
  }
  return h;
}

struct Key {
  uint64_t address;
  std::string_view name;
  std::vector<uint64_t> owners;
  uint32_t group, position;
};

Object readTable(const Family &family, uint64_t address, unsigned kind,
                 const char *name, worker::Outputs *logical) {
  auto head = family.read(address, 1056);
  uint32_t capacity = head.u32(4), used = head.u32(8), mask = head.u32(16);
  require(!head.u32(0) && !head.u32(20) && capacity && capacity <= 1u << 22 &&
              !(capacity & (capacity - 1)) && used && used <= capacity &&
              head.u32(12) ==
                  64u - static_cast<unsigned>(__builtin_ctz(capacity)) &&
              mask < 1u << 22 && !(mask & (mask + 1)),
          "objc-source-table-header");
  uint64_t checks = 1056ull + mask + 1, offsets = checks + capacity,
           size = offsets + 4ull * capacity;
  auto prefix = family.read(address, size);
  Span buckets, duplicates;
  std::vector<bool> claimed;
  if (kind != 1) {
    buckets = family.read(add(address, size), 8ull * capacity);
    size += 8ull * capacity;
    uint32_t count = family.read(add(address, size), 4).u32(0);
    require(count <= 1u << 22, "objc-source-duplicates");
    size += 4;
    duplicates = family.read(add(address, size), 8ull * count);
    size += 8ull * count;
    claimed.resize(count);
  }
  std::vector<Key> keys;
  std::unordered_set<std::string_view> seen;
  keys.reserve(used);
  uint64_t ownerCount = 0;
  for (size_t i = 0; i < capacity; ++i) {
    if (!(i % 65536))
      worker::running();
    int64_t delta = prefix.i32(offsets + 4 * i);
    uint64_t value = kind == 1 ? 0 : buckets.u64(8 * i);
    if (!delta) {
      require(!prefix.u8(checks + i) && !value, "objc-source-empty-bucket");
      continue;
    }
    auto target = relative(address, delta);
    auto text = family.cstringAt(target, 1u << 20);
    require(!text.empty() && seen.insert(text).second, "objc-source-table-key");
    require(prefix.u8(checks + i) ==
                (((uint8_t(text.front()) & 7) << 5) | (text.size() & 31)),
            "objc-source-check-byte");
    Key key{target, text, {}, 1, static_cast<uint32_t>(i)};
    if (kind != 1) {
      require(value, "objc-source-missing-owner");
      if (value & 1) {
        auto first = (value >> 1) & ((1ull << 47) - 1), count = value >> 48;
        require(count >= 2 && first <= claimed.size() &&
                    count <= claimed.size() - first,
                "objc-source-duplicate-range");
        key.group = 0;
        key.position = static_cast<uint32_t>(first);
        for (size_t j = first; j < first + count; ++j) {
          require(!claimed[j], "objc-source-duplicate-overlap");
          claimed[j] = true;
          key.owners.push_back(duplicates.u64(8 * j));
        }
      } else
        key.owners.push_back(value);
      for (auto v : key.owners)
        require(!(v & 1) && ((v >> 1) & ((1ull << 47) - 1)),
                "objc-source-owner");
    }
    ownerCount += key.owners.size();
    keys.push_back(std::move(key));
  }
  require(keys.size() == used &&
              std::find(claimed.begin(), claimed.end(), false) == claimed.end(),
          "objc-source-table-count");
  if (logical) {
    // OTW1 is the existing logical input to Apple's writer. Name addresses are
    // ascending; duplicate-owner groups precede single-owner groups in bucket
    // order.
    std::sort(keys.begin(), keys.end(),
              [](const Key &a, const Key &b) { return a.address < b.address; });
    auto first = keys.front().address;
    require(keys.back().address - first <= UINT32_MAX &&
                ownerCount <= UINT32_MAX,
            "objc-source-fixture-range");
    std::string fixture = "OTW1";
    put(fixture, kind, 4);
    put(fixture, keys.size(), 4);
    put(fixture, ownerCount, 4);
    put(fixture, first, 8);
    put(fixture, address, 8);
    put(fixture, family.base, 8);
    put(fixture, size, 8);
    for (const auto &k : keys) {
      put(fixture, k.address - first, 4);
      put(fixture, k.name.size(), 4);
      fixture.append(k.name);
      fixture.push_back(0);
    }
    if (kind != 1) {
      std::vector<size_t> indices(keys.size());
      std::iota(indices.begin(), indices.end(), 0);
      std::sort(indices.begin(), indices.end(), [&](auto a, auto b) {
        return std::tie(keys[a].group, keys[a].position) <
               std::tie(keys[b].group, keys[b].position);
      });
      for (auto index : indices)
        for (auto raw : keys[index].owners) {
          put(fixture, index, 4);
          put(fixture, add(family.base, (raw >> 1) & ((1ull << 47) - 1)), 8);
          put(fixture, raw >> 48, 2);
        }
    }
    logical->add(std::string(name) + ".input", fixture);
  }
  return Object{{"address", address}, {"capacity", capacity},
                {"bytes", size},      {"offsets", offsets},
                {"entries", used},    {"owners", ownerCount}};
}

int run() {
  std::string capture = hao_req_string("capture"),
              expected = hao_req_string("capture-sha256");
  auto fixtures = hao_req_int_or("fixtures", 0),
       swift = hao_req_int_or("swift-owners", 0),
       threads = hao_req_int_or("threads", 1);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (fixtures < 0 || fixtures > 1)
    return hao_stop("bad-request", "field", "fixtures", "problem", "range",
                    nullptr);
  if (swift < 0 || swift > 1)
    return hao_stop("bad-request", "field", "swift-owners", "problem", "range", nullptr);
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range",
                    nullptr);
  const hao_phase_t phase = {"objc-source", "bytes", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&] {
    auto text = cache::readFile(capture, 16u << 20);
    require(cache::Sha256::hexOf(Span(text)) == expected,
            "objc-source-capture");
    auto doc = cache::json::parse(text);
    require(doc.at("schema").u64() == 1, "objc-source-schema");
    auto imageCount = doc.at("images").u64(),
         files = doc.at("cache_files").u64();
    require(imageCount && imageCount < 65536 && files > 1 && files <= 65,
            "objc-source-counts");
    Family family(doc.at("main").str(),
                  cache::Contract{static_cast<uint32_t>(imageCount),
                                  static_cast<uint32_t>(files - 1)});
    std::map<std::string, const cache::json::Value *> pins;
    for (const auto &row : doc.at("files").list())
      require(pins.emplace(row.at("path").str(), &row).second,
              "objc-source-duplicate-pin");
    uint64_t bytes = 0;
    for (auto &file : family.files)
      bytes = add(bytes, file->file.size());
    require(bytes <= INT64_MAX, "objc-source-size");
    hao_total(bytes);
    for (const auto &f : family.files) {
      const auto &path = f->file.path;
      auto pin = pins.find(path);
      require(pin != pins.end() &&
                  pin->second->at("size").u64() == f->file.size(),
              "objc-source-file-size");
      try {
        intake::File file(path);
        file.hash();
        file.verify();
        require(file.sha == pin->second->at("sha256").str(),
                "objc-source-file-hash");
      } catch (const intake::Stop &e) {
        cache::refuse(e.reason, e.path.string());
      }
    }
    worker::Outputs out;
    auto h = readHeader(family);
    Object tables;
    const char *names[] = {"selector", "class", "protocol"};
    for (size_t i = 0; i < 3; ++i)
      tables[names[i]] = readTable(family, h.tables[i], i + 1, names[i],
                                   fixtures ? &out : nullptr);
    Object result{
        {"base", family.base},           {"root", h.root},
        {"fields", std::move(h.fields)}, {"rows", std::move(h.rows)},
        {"order", std::move(h.order)},   {"tables", std::move(tables)}};
    if (swift)
      result["swift"] = tables::swiftOwners(family, out);
    family.unchanged();
    out.add("source-objc.json",
            llvm::formatv("{0:2}\n", Value(std::move(result))).str());
    out.publish();
    return out.accept();
  });
}
cache::Operation op("objc-source", run);
} // namespace
