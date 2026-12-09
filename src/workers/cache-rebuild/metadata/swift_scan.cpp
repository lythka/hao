#include "../core/json.h"
#include "../core/macho.h"
#include "../core/slide.h"
#include "hao_worker.h"
#include "swift_rows.h"
#include <array>

namespace intake {
namespace {
using cache::Family;
using cache::json::Value;
constexpr uint32_t magic = 0x31435753;

template <typename T> void append(Bytes &bytes, T value) {
  auto data = reinterpret_cast<const uint8_t *>(&value);
  bytes.insert(bytes.end(), data, data + sizeof(value));
}

// A word in a slid mapping is decoded only if it belongs to its page's chain.
class PointerReader {
  const Family &family;
  std::vector<cache::FamilySlide> slides;
  const cache::FamilySlide *last = nullptr;
  uint32_t page = 0;
  std::map<uint64_t, uint64_t> decoded;

public:
  explicit PointerReader(const Family &f)
      : family(f), slides(cache::familySlides(f)) {}
  uint64_t read(uint64_t address) {
    uint64_t raw = family.read(address, 8).u64(0);
    for (const auto &slide : slides) {
      const auto &m = family.files[slide.file]->mappings[slide.mapping];
      if (!cache::within(m.address, m.size, address, 8))
        continue;
      uint64_t offset = address - m.address;
      if (last != &slide || page != offset / 4096) {
        last = &slide;
        page = static_cast<uint32_t>(offset / 4096);
        decoded.clear();
        slide.info.page(page, [&](uint64_t at, uint64_t word) {
          decoded.emplace(at, slide.info.decode(word));
        });
      }
      const auto i = decoded.find(offset);
      return i == decoded.end() ? raw : i->second;
    }
    return raw;
  }
};

std::pair<uint64_t, std::string_view>
foreignName(const Family &family, uint64_t address, bool importInfo) {
  uint64_t start = address,
           end = address + family.cstringAt(address, 1 << 20).size();
  if (importInfo) {
    uint64_t cursor = end;
    for (;;) {
      const auto component = cache::add(cursor, 1);
      auto value = family.cstringAt(component, 1 << 20);
      cursor = cache::add(component, value.size());
      require(cursor - address <= 65536, "swift-import-info-size");
      if (value.empty())
        break;
      if (value.front() == 'N') {
        start = component + 1;
        end = cursor;
      } else if (value.front() == 'S' || value.front() == 'R') {
        end = cursor;
      }
    }
  }
  require(end >= start && end - start < 65536, "swift-name-extent");
  return {start, family.read(start, end - start).text()};
}

struct Table {
  Bytes bytes;
  uint32_t count = 0;
  void row(uint64_t key, uint64_t protocol, uint64_t value,
           std::string_view name = {}) {
    require(count < 1000000 && bytes.size() + 24 + name.size() <= 128ULL << 20,
            "swift-input-size");
    ++count;
    append(bytes, key);
    append(bytes, protocol);
    append(bytes, value);
    bytes.insert(bytes.end(), name.begin(), name.end());
  }
};

void verifyMembers(const Family &family, const Value &members) {
  require(members.list().size() == family.files.size(), "swift-family-files");
  for (size_t i = 0; i < family.files.size(); ++i) {
    const auto &file = *family.files[i];
    const auto &record = members.list()[i];
    require(file.file.path == record.at("path").str() &&
                file.file.size() == record.at("size").u64(),
            "swift-family-file");
    File stream(file.file.path);
    cache::Sha256 hash;
    for (uint64_t at = 0; at < file.file.size();) {
      running();
      const uint64_t length =
          std::min<uint64_t>(8 << 20, file.file.size() - at);
      auto block = stream.read(at, length);
      hash.update(block.data(), block.size());
      at += length;
    }
    stream.verify();
    require(hash.hex() == record.at("sha256").str(), "swift-family-pin");
  }
}
} // namespace

std::map<std::string, std::string> scanSwift(const fs::path &source,
                                             const std::string &expected) {
  auto text = cache::readFile(source, 128 << 20);
  require(cache::Sha256::hexOf(cache::Span(text)) == expected,
          "swift-scan-input-changed");
  auto spec = cache::json::parse(text);
  const auto &members = spec.at("members");
  const auto images = spec.at("images").u64();
  require(images > 0 && images < 65536 && members.list().size() > 1 &&
              members.list().size() <= 65,
          "swift-family-counts");
  Family family(
      members.list()[0].at("path").str(),
      cache::Contract{static_cast<uint32_t>(images),
                      static_cast<uint32_t>(members.list().size() - 1)});
  hao_total(images);
  verifyMembers(family, members);
  PointerReader reader(family);
  std::map<uint64_t, uint64_t> owners;
  for (const auto &row : spec.at("owners").list()) {
    const auto address = row.u64();
    require(owners.size() < 65535 && family.imageAt(address).has_value() &&
                owners.emplace(address, owners.size()).second,
            "swift-owner");
  }
  std::map<std::string_view, std::vector<uint64_t>> classes;
  for (const auto &row : spec.at("classes").list()) {
    require(row.list().size() == 2, "swift-class-row");
    auto name = family.cstringAt(row.list()[0].u64(), 1 << 20);
    auto [it, inserted] = classes.try_emplace(name);
    require(inserted, "swift-class-duplicate");
    for (const auto &target : row.list()[1].list())
      it->second.push_back(target.u64());
  }

  auto offset = [&](uint64_t address) {
    require(address >= family.base && address - family.base < (1ULL << 47),
            "swift-relative-range");
    family.read(address, 1);
    return address - family.base;
  };
  auto relative = [&](uint64_t field, bool indirect) {
    const auto delta = family.read(field, 4).i32(0);
    auto target = field + static_cast<int64_t>(indirect ? delta & ~1 : delta);
    return indirect && (delta & 1) ? reader.read(target) : target;
  };
  std::array<Table, 3> tables;
  for (uint32_t i = 0; i < tables.size(); ++i) {
    append(tables[i].bytes, magic);
    append(tables[i].bytes, i);
    append(tables[i].bytes, uint32_t{0});
  }
  std::map<std::string_view, uint64_t> firstForeign;
  std::map<std::string, uint64_t> stats;
  for (const auto &image : family.images) {
    running();
    for (const auto &sect :
         cache::sectionsOf(cache::cachedCommands(family, image.address))) {
      if (sect.segment != "__TEXT" || sect.name != "__swift5_proto")
        continue;
      require(sect.size % 4 == 0 && sect.size / 4 <= 1000000,
              "swift-section-size");
      require(!sect.size || owners.count(image.address),
              "swift-image-has-no-owner");
      ++stats["images"];
      for (uint64_t i = 0; i < sect.size; i += 4) {
        if ((i & 4095) == 0)
          running();
        auto descriptor = relative(cache::add(sect.address, i), false);
        auto protocol = relative(descriptor, true);
        ++stats["descriptors"];
        if (!protocol) {
          ++stats["weak_protocols"];
          continue;
        }
        auto b = offset(protocol);
        auto value =
            (owners.at(image.address) << 48) | (offset(descriptor) << 1);
        auto kind = (family.read(descriptor + 12, 4).u32(0) >> 3) & 7;
        require(kind <= 3, "swift-type-reference-kind");
        uint64_t field = descriptor + 4;
        // The type-reference kind implies indirection even when the delta's low
        // bit is clear.
        const auto delta = family.read(field, 4).i32(0);
        bool indirect = kind == 1 || kind == 3;
        auto target =
            field + static_cast<int64_t>(indirect ? delta & ~1 : delta);
        if (indirect)
          target = reader.read(target);
        if (!target) {
          ++stats["weak_types"];
          continue;
        }
        if (kind < 2) {
          tables[0].row(offset(target), b, value);
          auto flags = family.read(target, 4).u32(0) >> 16;
          if ((flags & 3) == 2) {
            auto [at, name] =
                foreignName(family, relative(target + 8, false), flags & 4);
            auto first = firstForeign.emplace(name, offset(at)).first;
            tables[2].row(first->second | (uint64_t(name.size()) << 48), b,
                          value, name);
          }
        } else if (kind == 2) {
          auto it = classes.find(family.cstringAt(target, 1 << 20));
          stats["unresolved_class_names"] +=
              it == classes.end() || it->second.empty();
          if (it != classes.end())
            for (auto address : it->second)
              tables[1].row(offset(address), b, value);
        } else {
          tables[1].row(offset(target), b, value);
        }
      }
    }
    hao_add(1);
  }
  std::map<std::string, std::string> outputs;
  cache::json::Object counts, scan;
  const char *names[] = {"type", "metadata", "foreign"};
  for (unsigned i = 0; i < tables.size(); ++i) {
    auto &t = tables[i];
    std::memcpy(t.bytes.data() + 8, &t.count, 4);
    outputs.emplace(std::string(names[i]) + ".input",
                    canonicalSwiftRows(t.bytes, false));
    counts.set(names[i], t.count);
  }
  for (auto &[key, value] : stats)
    scan.set(key, value);
  cache::json::Object report;
  report.set("counts", counts);
  report.set("scan", scan);
  outputs.emplace("scan.json", cache::json::dump(report));
  family.unchanged();
  return outputs;
}
} // namespace intake
