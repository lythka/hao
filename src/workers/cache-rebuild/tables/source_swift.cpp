#include "source_swift.h"
#include "core/slide.h"
#include <algorithm>
#include <array>
#include <set>
#include <tuple>
#include <vector>

namespace tables {
namespace {
using cache::add;
using cache::Family;
using cache::require;
using llvm::json::Object;

void appendOffset(std::string &bytes, uint32_t value) {
  bytes.append(reinterpret_cast<const char *>(&value), sizeof(value));
}

Object conformance(const Family &family, uint64_t address,
                   const std::string &kind, worker::Outputs &out) {
  const auto header = family.read(address, 1056);
  const uint32_t capacity = header.u32(0), occupied = header.u32(4),
                 shift = header.u32(8), mask = header.u32(12),
                 sentinel = header.u32(16), rounded = header.u32(20);
  require(capacity && capacity <= 1u << 22 && !(capacity & (capacity - 1)) &&
              occupied <= capacity && shift == 64u - __builtin_ctz(capacity) &&
              mask < 1u << 22 && !(mask & (mask + 1)) &&
              rounded == std::max(mask + 1, 4u) && sentinel == UINT32_MAX,
          "swift-owner-hash-header");
  const uint32_t offsets = 1056 + rounded + capacity,
                 prefix = offsets + 4 * capacity;
  const auto buckets = family.read(add(address, offsets), 4ull * capacity);
  std::vector<uint32_t> starts;
  starts.reserve(occupied);
  constexpr uint32_t stride = 24, limit = 1000000;
  for (uint32_t i = 0; i < capacity; ++i) {
    if (!(i % 65536))
      worker::running();
    const auto pos = buckets.u32(4ull * i);
    if (pos != sentinel) {
      require(starts.size() < occupied && pos >= prefix &&
                  (pos - prefix) % stride == 0 &&
                  (pos - prefix) / stride < limit,
              "swift-owner-bucket");
      starts.push_back(pos);
    }
  }
  require(starts.size() == occupied, "swift-owner-bucket-count");
  std::sort(starts.begin(), starts.end());
  uint32_t end = prefix;
  if (!starts.empty()) {
    require(starts.front() == prefix, "swift-owner-hole");
    end = starts.back();
    bool more;
    do {
      require((end - prefix) / stride < limit, "swift-owner-row-limit");
      if (!(((end - prefix) / stride) % 65536))
        worker::running();
      more = family.read(add(address, end), stride).u64(16) & 1;
      end += stride;
    } while (more);
  }
  auto data = family.read(address, end);
  std::array<uint64_t, 4> previous{};
  const bool foreign = kind == "foreign";
  std::string groups;
  for (size_t i = 0; i < starts.size(); ++i) {
    const uint32_t start = starts[i],
                   next = i + 1 < starts.size() ? starts[i + 1] : end;
    require(start < next, "swift-owner-bucket-alias");
    const auto first = data.u64(start), second = data.u64(start + 8);
    for (uint32_t pos = start; pos < next; pos += stride) {
      if (!(((pos - prefix) / stride) % 65536))
        worker::running();
      const auto a = data.u64(pos), b = data.u64(pos + 8),
                 raw = data.u64(pos + 16);
      require(a == first && b == second &&
                  bool(raw & 1) == (pos + stride < next),
              "swift-owner-duplicate-chain");
      std::array<uint64_t, 4> key{a, 0, b, raw & ~uint64_t(1)};
      if (foreign) {
        key[0] = a & ((1ull << 48) - 1);
        key[1] = a >> 48;
      }
      require(previous <= key, "swift-owner-row-order");
      previous = key;
    }
    appendOffset(groups, start);
  }
  out.add("swift-" + kind + ".groups", groups);
  out.add("swift-" + kind + ".source", data.text());
  return Object{{"address", address}, {"bytes", end}, {"groups", occupied}};
}

Object descriptors(const Family &family, uint64_t root, worker::Outputs &out) {
  auto head = family.read(root, 48);
  require(head.u32(0) == 1 && (head.u32(4) == 4 || head.u32(4) == 5),
          "swift-owner-prespecialization-version");
  const auto slides = cache::familySlides(family);
  // CachedReader.ptr removes the slide bits for words in a slid mapping.
  auto pointer = [&](uint64_t address, uint64_t raw) {
    for (const auto &slide : slides) {
      const auto &mapping = family.files[slide.file]->mappings[slide.mapping];
      if (cache::within(mapping.address, mapping.size, address, 8)) {
        const auto value = raw & slide.info.valueMask;
        return value ? add(value, slide.info.valueAdd) : uint64_t(0);
      }
    }
    return raw;
  };
  const auto descriptor = pointer(add(root, 40), head.u64(40));
  const auto count = family.read(descriptor, 8).u64(0);
  require(count > 0 && count <= 1u << 24, "swift-owner-descriptor-count");
  const auto start = add(descriptor, 8), aux = add(start, count * 8);
  const auto words = family.read(start, count * 8);
  std::string slots;
  for (uint32_t i = 0; i < count; ++i) {
    if (!(i % 65536))
      worker::running();
    const auto offset = 8ull * i;
    if (pointer(start + offset, words.u64(offset)))
      appendOffset(slots, i);
  }
  require(!slots.empty(), "swift-owner-descriptors-empty");
  out.add("swift-descriptor.slots", slots);
  out.add("swift-descriptor.source", family.read(aux, count * 2).text());
  return Object{{"address", aux},
                {"descriptors", count},
                {"occupied", static_cast<uint32_t>(slots.size() / 4)}};
}
} // namespace

Object swiftOwners(const Family &family, worker::Outputs &out) {
  auto main = family.main().bytes();
  auto header = family.read(add(family.base, main.u64(376)), 104);
  require(header.u32(0) == 3 && !header.u32(4), "swift-owner-root-version");
  std::set<uint64_t> roots;
  bool end = false;
  for (size_t i = 0; i < 12; ++i) {
    auto offset = header.u64(8 + 8 * i);
    if (offset)
      require(!end && roots.insert(offset).second,
              "swift-owner-root-alias-or-gap");
    else {
      require(i >= 5, "swift-owner-root-missing");
      end = true;
    }
  }
  Object result;
  const char *kinds[] = {"type", "metadata", "foreign"};
  for (size_t i = 0; i < 3; ++i)
    result[kinds[i]] = conformance(
        family, add(family.base, header.u64(8 + 8 * i)), kinds[i], out);
  result["descriptors"] =
      descriptors(family, add(family.base, header.u64(32)), out);
  return result;
}
} // namespace tables
