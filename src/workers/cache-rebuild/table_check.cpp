#include "intake.h"
#include "llvm/Support/FormatVariadic.h"
#include <algorithm>
#include <string_view>
#include <unordered_set>

namespace intake {
namespace {
// OTW1 fields and Apple lookup-table records are packed little-endian.
class Cursor {
  const Bytes &bytes;
  size_t pos = 0;

public:
  explicit Cursor(const Bytes &data) : bytes(data) {}
  const uint8_t *take(size_t n) {
    require(n <= bytes.size() - pos, "objc-table-truncated");
    auto p = bytes.data() + pos;
    pos += n;
    return p;
  }
  uint64_t integer(size_t n) {
    auto p = take(n);
    uint64_t result = 0;
    for (size_t i = 0; i < n; ++i)
      result |= uint64_t(p[i]) << (8 * i);
    return result;
  }
  bool done() const { return pos == bytes.size(); }
};

struct Key {
  uint64_t address;
  uint8_t check;
  bool seen = false;
  std::vector<uint64_t> values;
};

Bytes readBounded(File &file) {
  require(file.size > 0 && file.size <= 1u << 29, "objc-table-file-size",
          file.path);
  auto bytes = file.read(0, file.size);
  file.verify();
  return bytes;
}

uint64_t word(const uint8_t *data, size_t n) {
  uint64_t value = 0;
  for (size_t i = 0; i < n; ++i)
    value |= uint64_t(data[i]) << (8 * i);
  return value;
}
} // namespace

std::map<std::string, std::string> checkObjCTable(const fs::path &fixture,
                                                  const fs::path &table) {
  File specFile(fixture), tableFile(table);
  const auto input = readBounded(specFile), output = readBounded(tableFile);
  Cursor spec(input), emitted(output);
  require(!memcmp(spec.take(4), "OTW1", 4), "objc-table-fixture");
  const auto kind = spec.integer(4), count = spec.integer(4),
             objects = spec.integer(4);
  const auto strings = spec.integer(8), address = spec.integer(8),
             base = spec.integer(8), reserve = spec.integer(8);
  require(kind >= 1 && kind <= 3 && count && count <= 1u << 22 &&
              count <= input.size() / 10 && objects <= input.size() / 14 &&
              (kind != 1 || !objects) && output.size() <= reserve,
          "objc-table-fixture");
  std::vector<Key> keys;
  std::unordered_set<std::string_view> names;
  keys.reserve(count);
  for (size_t i = 0; i < count; ++i) {
    if (!(i % 65536))
      running();
    auto offset = spec.integer(4), length = spec.integer(4);
    require(length && length < 1u << 20 && offset <= UINT64_MAX - strings,
            "objc-table-key");
    const auto *bytes = spec.take(length + 1);
    std::string_view name(reinterpret_cast<const char *>(bytes), length);
    require(!bytes[length] && name.find('\0') == name.npos &&
                names.insert(name).second &&
                (keys.empty() || keys.back().address < strings + offset),
            "objc-table-key");
    keys.push_back({strings + offset,
                    static_cast<uint8_t>(((bytes[0] & 7) << 5) | (length & 31)),
                    false,
                    {}});
  }
  for (size_t i = 0; i < objects; ++i) {
    auto index = spec.integer(4), target = spec.integer(8),
         owner = spec.integer(2);
    require(index < count && target > base && target - base < (1ull << 47),
            "objc-table-value");
    keys[index].values.push_back((owner << 48) | ((target - base) << 1));
  }
  require(spec.done(), "objc-table-fixture-trailing");
  const auto version = emitted.integer(4), capacity = emitted.integer(4),
             used = emitted.integer(4);
  const auto shift = emitted.integer(4), mask = emitted.integer(4),
             padding = emitted.integer(4);
  require(!version && !padding && capacity && capacity <= 1u << 22 &&
              !(capacity & (capacity - 1)) &&
              shift == 64u - static_cast<unsigned>(__builtin_ctzll(capacity)) &&
              used == count && used <= capacity && mask < 1u << 22 &&
              !(mask & (mask + 1)),
          "objc-table-header");
  emitted.take(1056 - 24 + mask + 1);
  const auto *checks = emitted.take(capacity),
             *offsets = emitted.take(4 * capacity);
  const uint8_t *values = nullptr, *dups = nullptr;
  std::vector<bool> referenced;
  if (kind != 1) {
    values = emitted.take(8 * capacity);
    auto total = emitted.integer(4);
    require(total <= 1u << 22, "objc-table-duplicates");
    dups = emitted.take(8 * total);
    referenced.resize(total);
  }
  require(emitted.done(), "objc-table-trailing");
  size_t found = 0;
  for (size_t b = 0; b < capacity; ++b) {
    if (!(b % 65536))
      running();
    uint32_t rawOffset = word(offsets + 4 * b, 4);
    uint64_t value = values ? word(values + 8 * b, 8) : 0;
    if (!rawOffset) {
      require(!checks[b] && !value, "objc-table-empty-bucket");
      continue;
    }
    int64_t delta = rawOffset < 0x80000000u ? int64_t(rawOffset)
                                            : int64_t(rawOffset) - (1ll << 32);
    require(delta < 0 ? address >= static_cast<uint64_t>(-delta)
                      : address <= UINT64_MAX - static_cast<uint64_t>(delta),
            "objc-table-key-range");
    auto target = address + delta;
    auto it = std::lower_bound(
        keys.begin(), keys.end(), target,
        [](const Key &key, uint64_t wanted) { return key.address < wanted; });
    require(it != keys.end() && it->address == target && !it->seen &&
                checks[b] == it->check,
            "objc-table-key-mismatch");
    it->seen = true;
    ++found;
    if (!values)
      continue;
    if (!(value & 1)) {
      require(value && it->values.size() == 1 && it->values[0] == value,
              "objc-table-owner-mismatch");
      continue;
    }
    auto start = (value >> 1) & ((1ull << 47) - 1), n = value >> 48;
    require(n >= 2 && n == it->values.size() && start <= referenced.size() &&
                n <= referenced.size() - start,
            "objc-table-duplicate-range");
    for (size_t j = 0; j < n; ++j) {
      require(!referenced[start + j] &&
                  it->values[j] == word(dups + 8 * (start + j), 8),
              "objc-table-duplicate-mismatch");
      referenced[start + j] = true;
    }
  }
  require(found == count && std::find(referenced.begin(), referenced.end(),
                                      false) == referenced.end(),
          "objc-table-incomplete");
  json::Object result{{"input_sha256", digest(input)},
                      {"sha256", digest(output)},
                      {"names", int64_t(count)},
                      {"values", int64_t(objects)}};
  return {{"table-check.json",
           llvm::formatv("{0:2}\n", json::Value(std::move(result))).str()}};
}
} // namespace intake
