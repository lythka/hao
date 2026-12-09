#include "baselines.h"
#include "../core/macho.h"
#include "../core/slide.h"
#include <algorithm>
#include <unordered_set>

namespace prepare {

namespace {

const uint32_t LOADER_SET_VERSION = 0x9593b355; // PrebuiltLoaderSet versionHash of 26B131's dyld

json::Value O(std::initializer_list<std::pair<const char *, json::Value>> rows) {
  json::Object o;
  for (auto &row : rows)
    o.set(row.first, row.second);
  return o;
}

// A document written piece by piece into one output file.
struct Document {
  worker::Outputs::Stream file;
  json::Stream json;
  Document(worker::Outputs &outputs, const std::string &name)
      : file(outputs, name), json([this](std::string_view text) { file.write(text); }) {}
  void close() {
    json.finish();
    file.close();
  }
};

// ---- ObjC -----------------------------------------------------------------------------------------------------

struct ObjcHeader {
  uint64_t address, size;
  uint64_t fields[8]; // the eight 64-bit values after version and flags
};

ObjcHeader objcHeader(const Family &family) {
  Span main = family.main().bytes();
  uint64_t offset = main.u64(464), size = main.u64(472);
  require(size == 72 || size == 136, "objc-optimization-header-extent");
  Span raw = family.read(add(family.base, offset), 72);
  require(raw.u32(0) == (size == 72 ? 2u : 4u) && raw.u32(4) == 6, "objc-optimization-header-version");
  ObjcHeader header{family.base + offset, size, {}};
  for (int i = 0; i < 8; i++)
    header.fields[i] = raw.u64(8 + 8 * i);
  return header;
}

std::string_view nameAt(const Family &family, uint64_t address) {
  Location at = family.locate(address, 1);
  uint64_t room = 0;
  for (const Mapping &m : family.files[at.file]->mappings)
    if (within(m.address, m.size, address, 1))
      room = m.size - (address - m.address);
  uint64_t maximum = std::min<uint64_t>(1 << 20, room);
  Span window = family.files[at.file]->bytes().sub(at.offset, maximum);
  auto *nul = static_cast<const uint8_t *>(std::memchr(window.data, 0, window.size));
  require(nul != nullptr, "objc-name-without-terminator");
  return {reinterpret_cast<const char *>(window.data), static_cast<size_t>(nul - window.data)};
}

} // namespace

ObjcTable readObjcTable(const Family &family, uint64_t address, bool selectors) {
  Span header = family.read(address, 1056);
  uint32_t version = header.u32(0), capacity = header.u32(4), occupied = header.u32(8), shift = header.u32(12),
           mask = header.u32(16);
  require(version == 0 && header.u32(20) == 0, "objc-hash-version");
  require(capacity > 0 && capacity <= (1u << 22) && (capacity & (capacity - 1)) == 0, "objc-capacity");
  require(occupied > 0 && occupied <= capacity, "objc-occupied-count");
  require(shift == 64u - static_cast<unsigned>(__builtin_ctz(capacity)), "objc-hash-shift");
  require(mask < (1u << 22) && ((mask + 1) & mask) == 0, "objc-hash-mask");
  uint64_t checksAt = 1056ull + mask + 1, offsetsAt = checksAt + capacity, prefixSize = offsetsAt + 4ull * capacity;
  Span prefix = family.read(address, prefixSize);
  uint64_t used = 0;
  for (uint32_t b = 0; b < capacity; b++)
    used += prefix.i32(offsetsAt + 4ull * b) != 0;
  require(used == occupied, "objc-bucket-count");
  ObjcTable table{address, prefix, {}, {}, {}};
  Span values, duplicates;
  uint64_t duplicateCount = 0;
  if (!selectors) {
    values = family.read(address + prefixSize, capacity * 8ull);
    duplicateCount = family.read(address + prefixSize + capacity * 8ull, 4).u32(0);
    require(duplicateCount <= (1u << 22), "objc-duplicate-count");
    table.data = family.read(address, prefixSize + capacity * 8ull + 4 + duplicateCount * 8);
    duplicates = table.data.from(prefixSize + capacity * 8ull + 4);
    for (uint64_t i = 0; i < duplicateCount; i++)
      require(!(duplicates.u64(8 * i) & 1), "objc-nested-duplicate");
  }
  const uint64_t field47 = (1ull << 47) - 1;
  std::unordered_set<std::string_view> names;
  names.reserve(occupied * 2);
  std::vector<std::pair<uint64_t, uint64_t>> ranges;
  table.entries.reserve(occupied);
  for (uint32_t bucket = 0; bucket < capacity; bucket++) {
    int32_t offset = prefix.i32(offsetsAt + 4ull * bucket);
    if (!offset) {
      require(prefix.u8(checksAt + bucket) == 0, "objc-empty-bucket-has-check-byte");
      require(selectors || values.u64(8ull * bucket) == 0, "objc-empty-bucket-has-object");
      continue;
    }
    uint64_t target = address + static_cast<uint64_t>(static_cast<int64_t>(offset));
    std::string_view name = nameAt(family, target);
    require(!name.empty() && name.size() < (1 << 20), "objc-key");
    require(names.insert(name).second, "objc-key-duplicate");
    require(prefix.u8(checksAt + bucket) == (((static_cast<uint8_t>(name[0]) & 7) << 5) | (name.size() & 31)),
            "objc-key-check-byte");
    NameEntry entry{name, target, static_cast<uint32_t>(table.objects.size()), 0, 1, bucket};
    if (!selectors) {
      uint64_t raw = values.u64(8ull * bucket);
      require(raw != 0, "objc-bucket-without-object");
      auto object = [&](uint64_t v) {
        uint64_t where = family.base + ((v >> 1) & field47);
        require(where != family.base, "objc-null-object-offset");
        table.objects.emplace_back(where, static_cast<uint32_t>(v >> 48));
      };
      if (raw & 1) {
        uint64_t start = (raw >> 1) & field47, count = raw >> 48;
        require(count >= 2 && start + count <= duplicateCount, "objc-duplicate-range");
        ranges.emplace_back(start, start + count);
        for (uint64_t i = 0; i < count; i++)
          object(duplicates.u64(8 * (start + i)));
        entry.orderMajor = 0, entry.orderMinor = start;
      } else {
        object(raw);
      }
      entry.objectCount = static_cast<uint32_t>(table.objects.size()) - entry.firstObject;
    }
    table.entries.push_back(entry);
  }
  std::sort(ranges.begin(), ranges.end());
  uint64_t position = 0;
  for (auto &[start, end] : ranges) {
    require(start == position, "objc-duplicate-array-overlap-or-hole");
    position = end;
  }
  require(position == duplicateCount, "objc-duplicate-array-unused-records");
  table.order.resize(table.entries.size());
  for (uint32_t i = 0; i < table.order.size(); i++)
    table.order[i] = i;
  std::sort(table.order.begin(), table.order.end(), [&](uint32_t a, uint32_t b) {
    const NameEntry &x = table.entries[a], &y = table.entries[b];
    return std::tie(x.orderMajor, x.orderMinor, x.name) < std::tie(y.orderMajor, y.orderMinor, y.name);
  });
  return table;
}

namespace {

// The entries in the order of sort_keys over their names.
std::vector<uint32_t> byName(const ObjcTable &table) {
  std::vector<uint32_t> order(table.entries.size());
  std::vector<bool> plain(table.entries.size());
  for (uint32_t i = 0; i < order.size(); i++) {
    order[i] = i;
    plain[i] = validUtf8(table.entries[i].name);
  }
  std::sort(order.begin(), order.end(), [&](uint32_t a, uint32_t b) {
    if (plain[a] && plain[b])
      return table.entries[a].name < table.entries[b].name;
    return json::keyBefore(table.entries[a].name, table.entries[b].name);
  });
  return order;
}

// Pointers of the cache as the kernel would slide them, read through the slide information's masks.
struct SlidPointers {
  const Family &family;
  struct Range {
    uint64_t lo, hi, mask, add;
  };
  std::vector<Range> ranges;
  explicit SlidPointers(const Family &f) : family(f) {
    for (auto &file : family.files)
      for (size_t i = 0; i < file->mappings.size(); i++) {
        if (!file->slides[i].size)
          continue;
        Span header = file->bytes().sub(file->slides[i].offset, 40);
        require(header.u32(0) == 2, "only-slide-v2");
        ranges.push_back({file->mappings[i].address, file->mappings[i].address + file->mappings[i].size, header.u64(24),
                          header.u64(32)});
      }
  }
  uint64_t ptr(uint64_t address) const {
    uint64_t raw = family.read(address, 8).u64(0);
    for (auto &r : ranges)
      if (r.lo <= address && address < r.hi) {
        raw &= ~r.mask;
        return raw ? raw + r.add : 0;
      }
    return raw;
  }
};

void canonicalDocument(worker::Outputs &outputs, const std::string &name, const ObjcTable &table,
                       const std::vector<uint32_t> &sorted, const std::vector<uint64_t> *addresses = nullptr) {
  Document doc(outputs, name);
  doc.json.beginObject();
  for (uint32_t i : sorted) {
    doc.json.key(table.entries[i].name);
    doc.json.number(addresses ? (*addresses)[i] : table.entries[i].address);
  }
  doc.json.end();
  doc.close();
}

void tableJson(json::Stream &out, const ObjcTable &table) {
  out.beginObject();
  out.key("address"), out.number(table.address);
  out.key("entries"), out.beginArray();
  for (auto &entry : table.entries) {
    out.beginObject();
    out.key("address"), out.number(entry.address);
    out.key("name"), out.string(entry.name);
    out.key("objects"), out.beginArray();
    for (uint32_t i = 0; i < entry.objectCount; i++) {
      out.beginArray();
      out.number(table.objects[entry.firstObject + i].first);
      out.number(table.objects[entry.firstObject + i].second);
      out.end();
    }
    out.end();
    out.end();
  }
  out.end();
  out.key("object_order"), out.beginArray();
  for (uint32_t i : table.order)
    out.string(table.entries[i].name);
  out.end();
  out.key("sha256"), out.string(Sha256::hexOf(table.data));
  out.key("size"), out.number(table.data.size);
  out.end();
}

void objcBaselines(const Family &family, worker::Outputs &outputs, unsigned threads) {
  ObjcHeader header = objcHeader(family);
  SlidPointers source(family);
  uint64_t selectorBase = family.base + header.fields[5];
  // The header-info array gives each ObjC image its index.
  uint64_t info = family.base + header.fields[0];
  Span head = family.read(info, 8);
  uint32_t count = head.u32(0), stride = head.u32(4);
  require(count > 0 && count < 65536 && (stride == 16 || stride == 24), "objc-header-info-array");
  std::vector<const std::string *> objcImages;
  for (uint32_t i = 0; i < count; i++) {
    uint64_t field = info + 8 + static_cast<uint64_t>(i) * stride;
    uint64_t header64 = field + static_cast<uint64_t>(family.read(field, 8).i64(0));
    auto index = family.imageAt(header64);
    require(index.has_value(), "objc-header-index-without-image");
    objcImages.push_back(&family.images[*index].path);
  }
  auto libobjc = family.aliases().find("/usr/lib/libobjc.A.dylib");
  require(libobjc != family.aliases().end() && family.images[libobjc->second].path == "/usr/lib/libobjc.A.dylib",
          "libobjc-missing");
  std::vector<uint64_t> roots;
  for (auto &section : sectionsOf(cachedCommands(family, family.images[libobjc->second].address)))
    if (section.segment == "__TEXT" && section.name == "__objc_opt_ro")
      roots.push_back(section.address);
  require(roots.size() == 1, "legacy-objc-root-missing-or-ambiguous");

  // Selector, class and protocol tables are independent; each is read and written on its own.
  static const struct {
    const char *kind;
    int field;
  } kinds[] = {{"class", 3}, {"protocol", 4}, {"selector", 2}};
  ObjcTable tables[3];
  parallel(3, threads, [&](size_t k) {
    tables[k] = readObjcTable(family, family.base + header.fields[kinds[k].field], k == 2);
    std::vector<uint32_t> sorted = byName(tables[k]);
    canonicalDocument(outputs, std::string("source-metadata/") + kinds[k].kind + "-canonical.json", tables[k], sorted);
    if (k != 1)
      return;
    // The canonical protocol is the one Apple flagged: never chosen by order.
    std::vector<uint64_t> canonical(tables[k].entries.size());
    for (size_t i = 0; i < tables[k].entries.size(); i++) {
      const NameEntry &entry = tables[k].entries[i];
      std::vector<uint64_t> candidates;
      for (uint32_t o = 0; o < entry.objectCount; o++) {
        uint64_t address = tables[k].objects[entry.firstObject + o].first;
        if ((family.read(address + 68, 4).u32(0) & (1u << 29)) &&
            std::find(candidates.begin(), candidates.end(), address) == candidates.end())
          candidates.push_back(address);
      }
      require(candidates.size() == 1, "canonical-protocol-flag-missing-or-ambiguous", [&] { return std::string(entry.name); });
      uint64_t nameAddress = source.ptr(candidates[0] + 8);
      require(nameAddress != 0, "objc-null-string");
      std::string_view stored = family.cstringAt(nameAddress, 65536);
      require(validUtf8(stored), "objc-string-not-utf8");
      require(stored == entry.name, "canonical-protocol-name-differs", [&] { return std::string(entry.name); });
      canonical[i] = candidates[0];
    }
    canonicalDocument(outputs, "source-metadata/protocol-objects.json", tables[k], sorted, &canonical);
  });

  Document doc(outputs, "source-metadata/objc-baseline.json");
  json::Stream &out = doc.json;
  out.beginObject();
  out.key("legacy_objc_root"), out.number(roots[0]);
  out.key("objc_order"), out.beginArray();
  for (auto *path : objcImages)
    out.string(*path);
  out.end();
  out.key("objc_root"), out.number(header.address);
  out.key("schema"), out.number(1);
  out.key("selector_base"), out.number(selectorBase);
  out.key("tables"), out.beginObject();
  for (int k = 0; k < 3; k++) {
    out.key(kinds[k].kind);
    tableJson(out, tables[k]);
  }
  out.end();
  out.end();
  doc.close();
}

// ---- Swift ----------------------------------------------------------------------------------------------------

SwiftHead swiftHead(Span data) {
  require(data.size >= 1056, "swift-hash-header-truncated");
  SwiftHead h{data.u32(0), data.u32(4), data.u32(8), data.u32(12), data.u32(16), data.u32(20), 0};
  require(h.capacity > 0 && h.capacity <= (1u << 22) && (h.capacity & (h.capacity - 1)) == 0, "swift-hash-capacity");
  require(h.occupied <= h.capacity, "swift-hash-occupied-count");
  require(h.shift == 64u - static_cast<unsigned>(__builtin_ctz(h.capacity)), "swift-hash-shift");
  require(h.mask < (1u << 22) && ((h.mask + 1) & h.mask) == 0, "swift-hash-mask");
  require(h.rounded == std::max<uint32_t>(h.mask + 1, 4) && h.sentinel == 0xffffffff, "swift-hash-shape");
  h.byteSize = 1056ull + h.rounded + 5ull * h.capacity;
  return h;
}

// The value array is dense: its end is found from the last bucket's chain.
uint64_t swiftValuesEnd(const Family &family, const SwiftTable &t, const std::vector<uint32_t> &starts) {
  if (starts.empty())
    return t.head.byteSize;
  uint64_t end = starts.back();
  for (uint32_t i = 0; i < 1000000; i++) {
    uint64_t raw = family.read(t.address + end, t.stride).u64(t.stride - 8);
    end += t.stride;
    if (!(t.pointer ? raw >> 63 : raw & 1))
      return end;
  }
  refuse("swift-duplicate-chain-unterminated");
}

// One bucket's chain of values with the same key; returns its length and marks its rows as seen.
uint32_t swiftChain(const Family &family, SwiftTable &t, uint32_t start, std::vector<bool> &seen) {
  Span data = t.data;
  uint64_t pos = start;
  uint32_t length = 0;
  while (true) {
    require(pos < t.end && !seen[(pos - t.head.byteSize) / t.stride], "swift-duplicate-chain-overlap");
    bool duplicate;
    if (t.pointer) {
      uint32_t keyOffset = data.u32(pos), count = data.u32(pos + 4);
      require(count > 0 && count <= 64 && keyOffset % 8 == 0 && keyOffset >= t.end, "swift-pointer-key-array");
      require(keyOffset + count * 8ull < (1ull << 32), "swift-key-offset-overflow");
      Span keys = family.read(t.address + keyOffset, count * 8ull);
      t.maximumEnd = std::max<uint64_t>(t.maximumEnd, keyOffset + count * 8ull);
      if (length)
        require(data.u32(start + 4) == count && family.read(t.address + data.u32(start), count * 8ull).equals(keys),
                "swift-duplicate-chain-changes-key");
      duplicate = data.u64(pos + 8) >> 63;
    } else {
      require(!length || (data.u64(pos) == data.u64(start) && data.u64(pos + 8) == data.u64(start + 8)),
              "swift-duplicate-chain-changes-key");
      duplicate = data.u64(pos + 16) & 1;
    }
    seen[(pos - t.head.byteSize) / t.stride] = true;
    length++;
    if (!duplicate)
      return length;
    pos += t.stride;
  }
}

// The builder's order of values: by key, then value, the duplicate bit aside.
void swiftValueOrder(const SwiftTable &t) {
  Span data = t.data;
  auto key = [&](uint64_t pos) {
    uint64_t a = data.u64(pos), b = data.u64(pos + 8), raw = data.u64(pos + 16) & ~1ull;
    return t.foreign ? std::make_tuple(a & ((1ull << 48) - 1), a >> 48, b, raw) : std::make_tuple(a, b, raw, uint64_t(0));
  };
  for (uint64_t pos = t.head.byteSize; pos + t.stride < t.end; pos += t.stride)
    require(key(pos) <= key(pos + t.stride), "swift-value-order");
}

void swiftTableDocument(const Family &family, const SwiftTable &t, json::Stream &out) {
  Span data = t.data;
  const SwiftHead &head = t.head;
  out.beginObject();
  out.key("address"), out.number(t.address);
  out.key("groups"), out.beginArray();
  for (auto &[start, length] : t.groups) {
    out.beginArray();
    for (uint32_t i = 0; i < length; i++)
      out.number(start + i * t.stride);
    out.end();
  }
  out.end();
  out.key("header"), out.beginObject();
  out.key("byte_size"), out.number(head.byteSize);
  out.key("capacity"), out.number(head.capacity);
  out.key("mask"), out.number(head.mask);
  out.key("occupied"), out.number(head.occupied);
  out.key("rounded_tab_size"), out.number(head.rounded);
  out.key("sentinel"), out.number(head.sentinel);
  out.key("shift"), out.number(head.shift);
  out.end();
  out.key("kind"), out.string(t.kind);
  out.key("pointer_keys"), out.beginArray();
  if (t.pointer)
    for (uint64_t pos = head.byteSize; pos < t.end; pos += t.stride) {
      out.beginArray();
      out.number(pos);
      out.beginArray();
      Span keys = family.read(t.address + data.u32(pos), data.u32(pos + 4) * 8ull);
      for (uint32_t i = 0; i < data.u32(pos + 4); i++)
        out.number(keys.u64(8ull * i));
      out.end();
      out.end();
    }
  out.end();
  out.key("rows"), out.beginArray();
  for (uint64_t pos = head.byteSize; pos < t.end; pos += t.stride) {
    out.beginArray();
    out.number(pos);
    if (t.pointer)
      out.number(data.u32(pos)), out.number(data.u32(pos + 4)), out.number(data.u64(pos + 8));
    else
      out.number(data.u64(pos)), out.number(data.u64(pos + 8)), out.number(data.u64(pos + 16));
    out.end();
  }
  out.end();
  out.key("sha256"), out.string(Sha256::hexOf(family.read(t.address, t.maximumEnd)));
  out.end();
}

} // namespace

SwiftTable readSwiftTable(const Family &family, uint64_t address, const char *kind) {
  SwiftTable t{};
  t.kind = kind, t.address = address;
  t.pointer = std::string_view(kind) == "pointer", t.foreign = std::string_view(kind) == "foreign";
  t.stride = t.pointer ? 16 : 24;
  t.head = swiftHead(family.read(address, 1056));
  Span prefix = family.read(address, t.head.byteSize);
  uint64_t offsetsAt = 1056ull + t.head.rounded + t.head.capacity;
  std::vector<uint32_t> starts;
  for (uint32_t b = 0; b < t.head.capacity; b++) {
    uint32_t o = prefix.u32(offsetsAt + 4ull * b);
    if (o != t.head.sentinel)
      starts.push_back(o);
  }
  std::sort(starts.begin(), starts.end());
  require(starts.size() == t.head.occupied && std::adjacent_find(starts.begin(), starts.end()) == starts.end(),
          "swift-bucket-count-or-alias");
  for (uint32_t o : starts)
    require(o >= t.head.byteSize && (o - t.head.byteSize) % t.stride == 0, "swift-value-offset");
  t.end = t.maximumEnd = swiftValuesEnd(family, t, starts);
  uint64_t rows = (t.end - t.head.byteSize) / t.stride, visited = 0;
  require(rows <= 1000000, "swift-value-count");
  t.data = family.read(address, t.end);
  std::vector<bool> seen(rows);
  for (uint32_t start : starts) {
    uint32_t length = swiftChain(family, t, start, seen);
    t.groups.emplace_back(start, length);
    visited += length;
  }
  require(visited == rows, "swift-value-array-has-holes");
  if (!t.pointer)
    swiftValueOrder(t);
  return t;
}

namespace {

void swiftBaseline(const Family &family, worker::Outputs &outputs) {
  Span main = family.main().bytes();
  uint64_t offset = main.u64(376), size = main.u64(384);
  require(size == 104, "swift-optimization-header-size");
  Span raw = family.read(add(family.base, offset), size);
  require(raw.u32(0) == 3 && raw.u32(4) == 0, "swift-optimization-header");
  uint64_t offsets[12];
  for (int i = 0; i < 12; i++)
    offsets[i] = raw.u64(8 + 8 * i);
  for (int i = 0; i < 4; i++)
    require(offsets[i] != 0, "swift-table-offset-absent");
  require(offsets[4] != 0, "prespecialization-hash-table-absent");
  bool zero = false;
  std::vector<uint64_t> pointers, all;
  for (int i = 4; i < 12; i++) {
    if (!offsets[i])
      zero = true;
    else {
      require(!zero, "prespecialization-hash-offsets-noncontiguous");
      pointers.push_back(offsets[i]);
    }
  }
  for (uint64_t o : offsets)
    if (o)
      all.push_back(o);
  std::sort(all.begin(), all.end());
  require(std::adjacent_find(all.begin(), all.end()) == all.end(), "swift-roots-aliased");
  Document doc(outputs, "source-metadata/swift-baseline.json");
  json::Stream &out = doc.json;
  out.beginObject();
  out.key("header"), out.beginObject();
  out.key("foreign"), out.number(offsets[2]);
  out.key("metadata"), out.number(offsets[1]);
  out.key("pointer_tables"), out.beginArray();
  for (uint64_t p : pointers)
    out.number(p);
  out.end();
  out.key("prespecialization"), out.number(offsets[3]);
  out.key("type"), out.number(offsets[0]);
  out.key("version"), out.number(3);
  out.end();
  out.key("schema"), out.number(1);
  out.key("tables"), out.beginArray();
  static const char *kinds[] = {"type", "metadata", "foreign"};
  for (int i = 0; i < 3; i++)
    swiftTableDocument(family, readSwiftTable(family, family.base + offsets[i], kinds[i]), out);
  for (uint64_t p : pointers)
    swiftTableDocument(family, readSwiftTable(family, family.base + p, "pointer"), out);
  out.end();
  out.end();
  doc.close();
}

// ---- Prebuilt loader sets ---------------------------------------------------------------------------------------

BindTarget bindTarget(uint64_t word, uint64_t cachedCount, uint64_t appCount) {
  uint64_t kind = word >> 62;
  require(kind <= 2, "bind-target-kind");
  BindTarget t{};
  if (kind == 1) {
    t.kind = BindTarget::Absolute;
    t.value = (word >> 8) & ((1ull << 54) - 1);
    if (t.value & (1ull << 53))
      t.value |= 0xc0000000000000ull;
    t.value |= (word & 255) << 56;
    return t;
  }
  uint64_t ref = word & 65535;
  t.app = ref & 0x8000;
  t.index = ref & 0x7fff;
  require(t.index < (t.app ? appCount : cachedCount), "bind-loader-reference-outside-set");
  if (kind == 2) {
    t.kind = BindTarget::FunctionVariant;
    t.variant = (word >> 16) & 1023, t.value = (word >> 26) & ((1ull << 36) - 1);
    return t;
  }
  t.kind = BindTarget::ImageOffset;
  t.value = (word >> 24) & ((1ull << 38) - 1);
  if (t.value & (1ull << 37))
    t.value |= 0x00ffffc000000000ull;
  t.value |= ((word >> 16) & 255) << 56;
  return t;
}

// One loader of a set. LOADER is its bytes up to the next thing in the set.
Loader readLoader(Span loader, uint32_t index, uint32_t offset, uint64_t cachedCount, uint32_t count, bool app) {
  Span fixed = loader.sub(0, 448);
  Loader l{};
  l.index = index, l.offset = offset, l.flags = fixed.u16(4);
  require(fixed.u32(0) == 0x6c347964 && (l.flags & 1) && ((l.flags & 2) != 0) != app &&
              fixed.u16(6) == (index | (app ? 0x8000u : 0u)),
          "loader-identity-or-reference");
  uint16_t pathOffset = loader.u16(32), depsOffset = loader.u16(34), kindOffset = loader.u16(36), bits = loader.u16(44),
           regionsOffset = loader.u16(46), depCount = loader.u16(48), bindOffset = loader.u16(50);
  l.validationOffset = loader.u16(42);
  uint32_t bindCount = loader.u32(52);
  require(pathOffset >= 448, "loader-path-in-fixed-header");
  uint64_t regionCount = bits >> 5; // eleven bits after five flags
  const std::pair<uint64_t, uint64_t> arrays[] = {{depsOffset, depCount * 2ull},
                                                  {kindOffset, kindOffset ? depCount : 0u},
                                                  {l.validationOffset, l.validationOffset ? 56u : 0u},
                                                  {regionsOffset, regionCount * 16},
                                                  {bindOffset, bindCount * 8ull}};
  for (auto &[start, extent] : arrays) {
    require(!extent || start >= 448, "loader-array-in-fixed-header");
    loader.sub(start, extent);
  }
  l.path = loader.cstring(pathOffset);
  require(!l.path.empty() && l.path[0] == '/', "loader-path-not-absolute");
  for (uint32_t i = 0; i < depCount; i++) {
    uint16_t dep = loader.u16(depsOffset + 2ull * i);
    require(dep == 0x7fff || (dep & 0x7fffu) < ((dep & 0x8000) ? count : cachedCount), "dependent-loader-reference");
    l.dependencies.push_back(dep);
    uint8_t attribute = kindOffset ? loader.u8(kindOffset + static_cast<uint64_t>(i)) : 0;
    require(attribute <= 15, "dependency-attributes");
    l.attributes.push_back(attribute);
  }
  for (uint64_t n = 0; n < regionCount; n++) {
    Span region = loader.sub(regionsOffset + n * 16, 16);
    uint64_t word = region.u64(0);
    l.regions.push_back({word & ((1ull << 59) - 1), static_cast<uint32_t>((word >> 59) & 7), (word & (1ull << 62)) != 0,
                         (word >> 63) != 0, region.u32(8), region.u32(12)});
  }
  for (uint32_t n = 0; n < bindCount; n++)
    l.binds.push_back(bindTarget(loader.u64(bindOffset + 8ull * n), cachedCount, count));
  uint32_t overrideOffset = loader.u32(92), overrideCount = loader.u32(96);
  loader.sub(overrideOffset, overrideCount * 8ull);
  for (uint32_t n = 0; n < overrideCount; n++)
    l.overrides.push_back(bindTarget(loader.u64(overrideOffset + 8ull * n), cachedCount, count));
  l.uuid = loader.sub(8, 16), l.sectionLocations = loader.sub(104, 344);
  l.cpuSubtype = loader.u32(24), l.properties = bits & 31u;
  l.exportsOffset = loader.u64(64), l.exportsSize = loader.u32(72), l.objcInfoOffset = loader.u32(56);
  l.twinIndex = loader.u16(60);
  if (l.validationOffset) {
    Span info = loader.sub(l.validationOffset, 56);
    require(info.u8(52) <= 1 && info.u8(53) <= 1, "file-validation-flags");
    l.validation = LoaderValidation{info.u64(0), info.sub(32, 20), info.u8(52) != 0, info.u8(53) != 0};
  }
  return l;
}

json::Value bindDocument(const BindTarget &t) {
  switch (t.kind) {
  case BindTarget::Absolute:
    return O({{"kind", "absolute"}, {"value", t.value}});
  case BindTarget::FunctionVariant:
    return O({{"kind", "function_variant"}, {"app", t.app}, {"index", t.index}, {"variant", t.variant}, {"table_offset", t.value}});
  default:
    return O({{"kind", "image_offset"}, {"app", t.app}, {"index", t.index}, {"offset", t.value}});
  }
}

json::Value loaderDocument(const Loader &l) {
  json::Array dependencies, attributes, regions, binds, overrides;
  for (uint16_t dep : l.dependencies)
    dependencies.push_back(static_cast<unsigned>(dep));
  for (uint8_t attribute : l.attributes)
    attributes.push_back(static_cast<unsigned>(attribute));
  for (auto &r : l.regions)
    regions.push_back(O({{"vm_offset", r.vmOffset}, {"protection", r.protection}, {"zero_fill", r.zeroFill},
                         {"read_only_data", r.readOnlyData}, {"file_offset", r.fileOffset}, {"file_size", r.fileSize}}));
  for (auto &b : l.binds)
    binds.push_back(bindDocument(b));
  for (auto &b : l.overrides)
    overrides.push_back(bindDocument(b));
  json::Value row = O({{"path", l.path}, {"index", l.index}, {"offset", l.offset}, {"flags", static_cast<unsigned>(l.flags)},
                       {"uuid", hexBytes(l.uuid.data, 16)}, {"cpu_subtype", l.cpuSubtype}, {"properties", l.properties},
                       {"dependencies", std::move(dependencies)}, {"dependency_attributes", std::move(attributes)},
                       {"regions", std::move(regions)}, {"binds", std::move(binds)}, {"exports_offset", l.exportsOffset},
                       {"exports_size", l.exportsSize}, {"objc_info_offset", l.objcInfoOffset},
                       {"twin_index", static_cast<unsigned>(l.twinIndex)},
                       {"file_validation_offset", static_cast<unsigned>(l.validationOffset)},
                       {"override_bind_count", l.overrides.size()}, {"override_binds", std::move(overrides)},
                       {"section_locations", hexBytes(l.sectionLocations.data, 344)}});
  if (l.validation)
    row.dict().set("validation", O({{"slice_offset", l.validation->sliceOffset}, {"cdhash", hexBytes(l.validation->cdhash.data, 20)},
                                    {"check_inode_mtime", l.validation->checkInodeMtime},
                                    {"check_cdhash", l.validation->checkCdhash}}));
  return row;
}

json::Value setDocument(const LoaderSet &set) {
  json::Array rows, missing;
  for (auto &l : set.loaders)
    rows.push_back(loaderDocument(l));
  for (auto path : set.missingPaths)
    missing.push_back(path);
  return O({{"length", set.length}, {"version", hex(set.version)}, {"loaders", std::move(rows)},
            {"objc_maps", json::Array{set.objcMaps[0], set.objcMaps[1], set.objcMaps[2]}},
            {"swift_maps", json::Array{set.swiftMaps[0], set.swiftMaps[1], set.swiftMaps[2]}},
            {"must_be_missing_count", set.missingPaths.size()}, {"must_be_missing_paths", std::move(missing)}});
}

} // namespace

LoaderSet readLoaderSet(Span data, uint64_t cachedCount, bool app) {
  Span head = data.sub(0, 20);
  LoaderSet set{};
  set.version = head.u32(4), set.length = head.u32(8);
  uint32_t count = head.u32(12), array = head.u32(16);
  require(head.u32(0) == 0x73703464 && set.version == LOADER_SET_VERSION && set.length == data.size, "loader-set-schema-or-length");
  require(count > 0 && count < 0x7fff && (app || count == cachedCount), "loader-set-count");
  require(array == 80, "loader-array-offset");
  Span offsets = data.sub(array, 4ull * count);
  for (uint32_t i = 0; i + 1 < count; i++)
    require(offsets.u32(4ull * i) < offsets.u32(4ull * i + 4), "loaders-overlap-or-unordered");
  require(offsets.u32(0) >= array + count * 4ull, "loaders-overlap-or-unordered");
  // A loader ends where the next one or the next table of the set begins.
  static const unsigned metadata[] = {24, 28, 36, 40, 44, 48, 64, 68, 72};
  std::vector<uint32_t> marks;
  for (unsigned at : metadata) {
    uint32_t value = data.u32(at);
    require(!value || (value >= 80 && value < set.length), "loader-set-metadata-offset");
    marks.push_back(value);
  }
  for (uint32_t index = 0; index < count; index++) {
    uint32_t offset = offsets.u32(4ull * index);
    uint64_t boundary = index + 1 < count ? offsets.u32(4ull * index + 4) : data.size;
    for (uint32_t mark : marks)
      if (mark > offset)
        boundary = std::min<uint64_t>(boundary, mark);
    set.loaders.push_back(readLoader(data.sub(offset, boundary - offset), index, offset, cachedCount, count, app));
  }
  uint32_t missingCount = data.u32(32), missingOffset = data.u32(36);
  require(!missingCount || (missingOffset >= 80 && missingOffset < set.length), "missing-path-array-outside-set");
  uint64_t at = missingOffset;
  for (uint32_t i = 0; i < missingCount; i++) {
    uint64_t next = 0;
    std::string_view path = data.cstring(at, &next);
    require(!path.empty() && path[0] == '/', "missing-path-not-absolute");
    set.missingPaths.push_back(path);
    at = next;
  }
  for (int i = 0; i < 3; i++)
    set.objcMaps[i] = data.u32(40 + 4 * i), set.swiftMaps[i] = data.u32(64 + 4 * i);
  return set;
}

namespace {

void loaderBaselines(const Family &family, worker::Outputs &outputs, const std::string &named, unsigned threads) {
  Span main = family.main().bytes();
  uint64_t cachedAddress = main.u64(328);
  uint32_t cachedLength = family.read(add(cachedAddress, 8), 4).u32(0);
  require(cachedLength >= 80 && cachedLength <= (1u << 29), "cached-loader-extent");
  Span cachedBytes = family.read(cachedAddress, cachedLength);
  // Sets of another dyld are recorded undecoded: only their extent is needed without prebuilt loaders.
  uint32_t version = family.read(cachedAddress + 4, 4).u32(0);
  bool decodable = version == LOADER_SET_VERSION;
  {
    json::Value decoded;
    if (decodable) {
      LoaderSet set = readLoaderSet(cachedBytes, family.images.size(), false);
      require(set.loaders.size() == family.images.size(), "cached-loader-identities-differ");
      for (size_t i = 0; i < set.loaders.size(); i++)
        require(set.loaders[i].path == family.images[i].path, "cached-loader-identities-differ");
      decoded = setDocument(set);
    }
    Document doc(outputs, "source-metadata/cached-loader-baseline.json");
    doc.json.value(O({{"schema", 1}, {"address", cachedAddress}, {"length", cachedLength}, {"version_hash", version},
                      {"sha256", Sha256::hexOf(cachedBytes)}, {"decoded", decoded}}));
    doc.close();
  }
  // The program trie maps each program (and /cdhash/ names) to the offset of its set in the pool.
  uint64_t trieAddress = main.u64(352);
  uint32_t trieSize = main.u32(360);
  uint64_t pool = main.u64(336), poolSize = main.u64(344);
  // Offsets are below the pool's size; the trie reader's index is 32 bits wide, as the pool's size must be.
  require(poolSize <= UINT32_MAX, "program-pool-size");
  auto entries = readPathTrie(family.read(trieAddress, trieSize), static_cast<uint32_t>(poolSize));
  std::vector<uint32_t> sets;
  json::Array paths;
  json::Object entryJson;
  for (auto &[path, offset] : entries) {
    sets.push_back(offset);
    entryJson.set(path, offset);
    if (path.rfind("/cdhash/", 0) != 0)
      paths.push_back(path);
  }
  std::sort(sets.begin(), sets.end());
  sets.erase(std::unique(sets.begin(), sets.end()), sets.end());
  std::vector<json::Value> records(sets.size());
  parallel(sets.size(), threads, [&](size_t number) {
    uint64_t relative = sets[number];
    require(poolSize >= 20 && relative <= poolSize - 20, "program-set-outside-pool");
    uint32_t length = family.read(pool + relative + 8, 4).u32(0);
    require(length >= 80 && length <= poolSize - relative, "program-set-extent-outside-pool");
    Span raw = family.read(pool + relative, length);
    json::Value decoded;
    if (decodable)
      decoded = setDocument(readLoaderSet(raw, family.images.size(), true));
    char name[64];
    snprintf(name, sizeof name, "source-metadata/program-baselines/%04zu.json", number);
    std::string text = json::dump(O({{"schema", 1}, {"address", pool + relative}, {"sha256", Sha256::hexOf(raw)},
                                     {"decoded", decoded}})) + "\n";
    outputs.add(name, text);
    records[number] = O({{"pool_offset", relative}, {"path", named + "/" + name}, {"size", text.size()},
                         {"sha256", Sha256::hexOf(Span(text))}});
  });
  json::Array recordJson(records.begin(), records.end());
  Document doc(outputs, "source-metadata/program-inventory.json");
  doc.json.value(O({{"schema", 1}, {"entries", std::move(entryJson)}, {"required_paths", std::move(paths)},
                    {"sets", std::move(recordJson)}, {"complete_final_filesystem", false},
                    {"classification", "source Apple program inventory; final filesystem closure not checked here"}}));
  doc.close();
}

} // namespace

void sourceMetadata(const Family &family, worker::Outputs &outputs, const std::string &named, unsigned threads) {
  // Three independent jobs; each writes its own documents.
  parallel(3, threads, [&](size_t job) {
    unsigned share = std::max(1u, threads / 3);
    if (job == 0)
      objcBaselines(family, outputs, share);
    else if (job == 1)
      swiftBaseline(family, outputs);
    else
      loaderBaselines(family, outputs, named, share);
  });
}

} // namespace prepare
