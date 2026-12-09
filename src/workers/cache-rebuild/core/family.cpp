#include "family.h"
#include <algorithm>
#include <set>

namespace cache {

static const uint64_t PAGE = 4096;

CacheFile::CacheFile(const std::string &path) : file(path) {
  Span data = file.bytes();
  require(data.size >= 552 && !std::memcmp(data.data, "dyld_v1  x86_64\0", 16), "cache-architecture",
          [&] { return path; });
  headerSize = data.u32(16);
  uint32_t count = data.u32(20);
  require((headerSize == 552 || headerSize == 568) && count >= 1 && count <= 8, "cache-header-schema");
  for (uint32_t i = 0; i < count; i++) {
    Span row = data.sub(headerSize + static_cast<uint64_t>(i) * 32, 32);
    mappings.push_back({row.u64(0), row.u64(8), row.u64(16), row.u32(24), row.u32(28)});
  }
  signatureOffset = data.u64(40);
  signatureSize = data.u64(48);
  require(add(signatureOffset, signatureSize) == data.size, "signature-not-at-end");
  slideTableOffset = data.u32(312);
  require(data.u32(316) == count, "mapping-table-counts");
  for (uint32_t i = 0; i < count; i++) {
    const Mapping &m = mappings[i];
    require(m.size > 0 && m.size % PAGE == 0 && m.offset % PAGE == 0, "mapping-alignment");
    require((m.initial & ~m.maximum) == 0, "mapping-protection");
    require(add(m.offset, m.size) <= signatureOffset, "mapping-exceeds-signed-region");
    add(m.address, m.size);
    Span row = data.sub(slideTableOffset + static_cast<uint64_t>(i) * 56, 56);
    require(row.u64(0) == m.address && row.u64(8) == m.size && row.u64(16) == m.offset && row.u32(48) == m.maximum &&
                row.u32(52) == m.initial,
            "mapping-slide-tables-disagree");
    SlideRecord slide{row.u64(24), row.u64(32), row.u64(40)};
    if (slide.size)
      require(slide.offset > 0 && add(slide.offset, slide.size) <= signatureOffset, "slide-outside-signed-region");
    else
      require(slide.offset == 0, "slide-offset-without-size");
    slides.push_back(slide);
  }
  require(mappings[0].offset == 0, "text-not-at-file-start");
  require(mappings.back().maximum == 1, "last-mapping-not-read-only");
  for (size_t i = 0; i + 1 < mappings.size(); i++)
    require(mappings[i].offset + mappings[i].size == mappings[i + 1].offset &&
                mappings[i].address + mappings[i].size <= mappings[i + 1].address,
            "mappings-overlap-or-gap");
  require(mappings.back().offset + mappings.back().size == signatureOffset, "unmapped-data-before-signature");
}

std::string CacheFile::name() const {
  auto slash = file.path.rfind('/');
  return slash == std::string::npos ? file.path : file.path.substr(slash + 1);
}

std::optional<uint64_t> CacheFile::offsetOf(uint64_t address, uint64_t size) const {
  for (const Mapping &m : mappings)
    if (within(m.address, m.size, address, size))
      return m.offset + (address - m.address);
  return std::nullopt;
}

Family::Family(const std::string &path, std::optional<Contract> contract) {
  if (contract)
    require(contract->images > 0 && contract->images < 65536 && contract->subcaches < 128, "family-contract");
  files.push_back(std::make_unique<CacheFile>(path));
  Span data = main().bytes();
  base = main().mappings[0].address;
  uint32_t table = data.u32(392), count = data.u32(396);
  if (contract)
    require(count == contract->subcaches, "subcache-count-differs");
  else
    require(count >= 1 && count <= 64, "subcache-count");
  for (uint32_t i = 0; i < count; i++) {
    Span entry = data.sub(table + static_cast<uint64_t>(i) * 56, 56);
    uint64_t end = 0;
    auto suffix = entry.cstring(24, &end);
    char expected[8];
    snprintf(expected, sizeof expected, ".%02u", i + 1);
    require(suffix == expected, "subcache-suffix-order");
    if (contract)
      require(entry.from(end).zero(), "subcache-suffix-padding");
    files.push_back(std::make_unique<CacheFile>(path + std::string(suffix)));
    const CacheFile &sub = *files.back();
    require(entry.sub(0, 16).equals(sub.bytes().sub(88, 16)), "subcache-uuid");
    require(sub.mappings[0].address >= base && entry.u64(16) == sub.mappings[0].address - base, "subcache-address");
  }
  for (size_t f = 0; f < files.size(); f++)
    for (const Mapping &m : files[f]->mappings)
      extents.push_back({m.address, m.size, m.offset, f});
  std::sort(extents.begin(), extents.end(), [](const Extent &a, const Extent &b) {
    return a.address != b.address ? a.address < b.address : a.size < b.size;
  });
  for (size_t i = 0; i + 1 < extents.size(); i++)
    require(extents[i].address + extents[i].size <= extents[i + 1].address, "cache-mappings-overlap");
  uint32_t imageTable = data.u32(448), imageCount = data.u32(452);
  if (contract)
    require(imageCount == contract->images, "image-count-differs");
  else
    require(imageCount > 0 && imageCount < 65536, "image-count");
  std::set<std::string_view> seen;
  images.reserve(imageCount);
  for (uint32_t i = 0; i < imageCount; i++) {
    Span row = data.sub(imageTable + static_cast<uint64_t>(i) * 32, 32);
    uint64_t address = row.u64(0);
    uint32_t pathOffset = row.u32(24), word = row.u32(28);
    require(pathOffset <= data.size, "range-outside-input");
    auto name = data.sub(pathOffset, std::min<uint64_t>(4096, data.size - pathOffset)).cstring(0);
    // The last word is 0 in 552-byte headers; 568-byte headers (macOS 27) use it.
    require(!name.empty() && name[0] == '/' && (word == 0 || main().headerSize == 568), "image-identity");
    if (contract)
      require(read(address, 4).u32(0) == 0xfeedfacf, "image-header-missing");
    images.push_back({std::string(name), address});
  }
  for (uint32_t i = 0; i < imageCount; i++) {
    require(seen.insert(images[i].path).second, "duplicate-image-path", [&] { return images[i].path; });
    byAddress.emplace(images[i].address, i);
  }
}

Family::Family(std::vector<std::unique_ptr<CacheFile>> members, std::vector<ImageEntry> imageList)
    : files(std::move(members)), images(std::move(imageList)) {
  require(!files.empty() && !images.empty() && images.size() < 65536, "family-contract");
  base = main().mappings.at(0).address;
  for (size_t f = 0; f < files.size(); f++)
    for (const Mapping &m : files[f]->mappings)
      extents.push_back({m.address, m.size, m.offset, f});
  std::sort(extents.begin(), extents.end(), [](const Extent &a, const Extent &b) {
    return a.address != b.address ? a.address < b.address : a.size < b.size;
  });
  for (size_t i = 0; i + 1 < extents.size(); i++)
    require(extents[i].address + extents[i].size <= extents[i + 1].address, "cache-mappings-overlap");
  std::set<std::string_view> seen;
  for (size_t i = 0; i < images.size(); i++) {
    require(!images[i].path.empty() && images[i].path[0] == '/' && seen.insert(images[i].path).second,
            "duplicate-image-path", [&] { return images[i].path; });
    require(read(images[i].address, 4).u32(0) == 0xfeedfacf, "image-header-missing", [&] { return images[i].path; });
    byAddress.emplace(images[i].address, uint32_t(i));
  }
}

Location Family::locate(uint64_t address, uint64_t size) const {
  auto it = std::upper_bound(extents.begin(), extents.end(), address,
                             [](uint64_t a, const Extent &e) { return a < e.address; });
  if (it != extents.begin()) {
    --it;
    if (within(it->address, it->size, address, size))
      return {it->file, it->offset + (address - it->address)};
  }
  refuse("unmapped-cache-address", hex(address) + "+" + hex(size));
}

Span Family::read(uint64_t address, uint64_t size) const {
  Location at = locate(address, size);
  return files[at.file]->bytes().sub(at.offset, size);
}

std::string_view Family::cstringAt(uint64_t address, uint64_t limit) const {
  Location at = locate(address, 1);
  // The rest of the mapping that holds the first byte.
  uint64_t room = 0;
  for (const Mapping &m : files[at.file]->mappings)
    if (within(m.address, m.size, address, 1))
      room = m.size - (address - m.address);
  Span window = files[at.file]->bytes().sub(at.offset, std::min(room, limit));
  auto *nul = static_cast<const uint8_t *>(std::memchr(window.data, 0, window.size));
  require(nul != nullptr, "unterminated-string");
  return {reinterpret_cast<const char *>(window.data), static_cast<size_t>(nul - window.data)};
}

std::optional<uint32_t> Family::imageAt(uint64_t address) const {
  auto it = byAddress.find(address);
  if (it == byAddress.end())
    return std::nullopt;
  return it->second;
}

Span Family::pathTrie() const {
  Span data = main().bytes();
  return read(data.u64(264), data.u64(272));
}

const std::map<std::string, uint32_t, std::less<>> &Family::aliases() const {
  if (!aliasMap) {
    auto map = readPathTrie(pathTrie(), static_cast<uint32_t>(images.size()));
    for (uint32_t i = 0; i < images.size(); i++) {
      auto it = map.find(images[i].path);
      require(it != map.end() && it->second == i, "image-array-and-path-trie-disagree", [&] { return images[i].path; });
    }
    aliasMap = std::move(map);
  }
  return *aliasMap;
}

void Family::unchanged() const {
  for (auto &file : files)
    file->file.unchanged();
}

namespace {

size_t characters(std::string_view s) {
  size_t n = 0;
  for (unsigned char c : s)
    n += (c & 0xc0) != 0x80;
  return n;
}

std::string_view firstCharacter(std::string_view s) {
  size_t n = 1;
  while (n < s.size() && (static_cast<unsigned char>(s[n]) & 0xc0) == 0x80)
    n++;
  return s.substr(0, n);
}

struct PathWalk {
  Span data;
  uint32_t imageCount;
  std::map<std::string, uint32_t, std::less<>> result;
  std::vector<uint64_t> ancestors;
  uint64_t visits = 0;

  void node(uint64_t offset, const std::string &name) {
    require(std::find(ancestors.begin(), ancestors.end(), offset) == ancestors.end() && ancestors.size() < 512,
            "path-trie-cycle-or-depth");
    require(++visits <= 1000000 && characters(name) <= 4096, "path-trie-limit");
    ancestors.push_back(offset);
    uint64_t at = offset;
    uint64_t size = uleb(data, at);
    Span terminal = data.sub(at, size);
    if (size) {
      uint64_t end = 0;
      uint64_t index = uleb(terminal, end);
      require(end == terminal.size && index < imageCount && !name.empty() && name[0] == '/' && !result.count(name),
              "path-trie-terminal");
      result.emplace(name, static_cast<uint32_t>(index));
    }
    at += size;
    unsigned count = data.u8(at++);
    std::vector<std::pair<std::string, uint64_t>> children;
    std::set<std::string_view> initials;
    for (unsigned i = 0; i < count; i++) {
      uint64_t next = 0;
      auto label = data.cstring(at, &next);
      at = next;
      uint64_t child = uleb(data, at);
      require(!label.empty() && initials.insert(firstCharacter(label)).second && child < data.size,
              "path-trie-edge");
      children.emplace_back(std::string(label), child);
    }
    for (auto &[label, child] : children)
      node(child, name + label);
    ancestors.pop_back();
  }
};

} // namespace

std::map<std::string, uint32_t, std::less<>> readPathTrie(Span data, uint32_t imageCount) {
  PathWalk walk{data, imageCount, {}, {}, 0};
  walk.node(0, "");
  return std::move(walk.result);
}

} // namespace cache
