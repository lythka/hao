// PrebuiltLoaderSets as the generator writes them, and the program path trie: loader_generation.read_set,
// program_pool.main_identity, lookup_tables.write_path_trie.
#include "loaders.h"
#include "../core/family.h"
#include <cstring>
#include <memory>

namespace loaders {
namespace {
constexpr uint32_t SET_MAGIC = 0x73703464, SET_VERSION = 0x9593b355, LOADER_MAGIC = 0x6c347964;
// The set's metadata offsets (loader_generation.read_set: 24, 28, 36, 40, 44, 48, 64, 68, 72).
constexpr unsigned META[] = {24, 28, 36, 40, 44, 48, 64, 68, 72};

std::string cstring(cache::Span s, uint64_t at) {
  auto rest = s.from(at);
  auto end = static_cast<const uint8_t *>(memchr(rest.data, 0, rest.size));
  cache::require(end != nullptr, "loader-set-string");
  return std::string(reinterpret_cast<const char *>(rest.data), end - rest.data);
}
} // namespace

std::vector<Loader> readSet(cache::Span data, uint32_t cachedCount, bool app) {
  using cache::require;
  require(data.size >= 80 && data.u32(0) == SET_MAGIC && data.u32(4) == SET_VERSION && data.u32(8) == data.size,
          "loader-set-header");
  uint32_t count = data.u32(12), array = data.u32(16);
  require(count > 0 && count < 0x7fff && (app || count == cachedCount) && array == 80, "loader-set-count");
  std::vector<uint32_t> offsets(count);
  for (uint32_t i = 0; i < count; ++i)
    offsets[i] = data.u32(array + 4ull * i);
  for (uint32_t i = 1; i < count; ++i)
    require(offsets[i - 1] < offsets[i], "loader-set-order");
  require(offsets[0] >= array + 4ull * count, "loader-set-order");
  for (auto at : META) {
    auto v = data.u32(at);
    require(!v || (v >= 80 && v < data.size), "loader-set-metadata");
  }
  std::vector<Loader> rows;
  rows.reserve(count);
  for (uint32_t i = 0; i < count; ++i) {
    uint64_t end = i + 1 < count ? offsets[i + 1] : data.size;
    for (auto at : META)
      if (auto v = data.u32(at); v > offsets[i])
        end = std::min<uint64_t>(end, v);
    auto loader = data.sub(offsets[i], end - offsets[i]);
    require(loader.size >= 448, "loader-extent");
    auto flags = loader.u16(4), ref = loader.u16(6);
    require(loader.u32(0) == LOADER_MAGIC && (flags & 1) && bool(flags & 2) != app &&
                ref == (i | (app ? 0x8000 : 0)),
            "loader-identity");
    auto pathOffset = loader.u16(32);
    require(pathOffset >= 448, "loader-path");
    Loader row{cstring(loader, pathOffset), offsets[i], flags, {}};
    require(!row.path.empty() && row.path[0] == '/', "loader-path");
    std::memcpy(row.uuid.data(), loader.at(8, 16), 16);
    rows.push_back(std::move(row));
  }
  return rows;
}

MainIdentity mainIdentity(cache::Span data) {
  using cache::require;
  require(data.u32(0) == SET_MAGIC && data.u32(4) == SET_VERSION && data.u32(8) == data.size && data.u32(12) > 0,
          "program-set-header");
  auto loader = data.from(data.u32(data.u32(16)));
  require(loader.u32(0) == LOADER_MAGIC && loader.u16(6) == 0x8000, "program-main-loader");
  MainIdentity id{cstring(loader, loader.u16(32)), {}, false};
  if (auto fvi = loader.u16(42)) {
    auto row = loader.sub(fvi, 56);
    require(row.u8(52) <= 1 && row.u8(53) <= 1, "program-validation-flags");
    static const char hex[] = "0123456789abcdef";
    for (unsigned b = 32; b < 52; ++b)
      id.cdhash += {hex[row.u8(b) >> 4], hex[row.u8(b) & 15]};
    id.checkCdhash = row.u8(53);
  }
  return id;
}

std::string writePathTrie(const std::map<std::string, uint64_t> &entries, uint64_t limit) {
  using cache::require;
  struct Node {
    std::optional<uint64_t> value;
    std::map<uint8_t, std::unique_ptr<Node>> children;
    std::vector<std::pair<std::string, Node *>> edges;
    uint64_t offset = 0;
  };
  require(limit > 0 && limit < (1ull << 32), "path-trie-limit");
  Node root;
  for (const auto &[name, value] : entries) {
    require(!name.empty() && name[0] == '/' && name.find('\0') == std::string::npos && name.size() <= 4096,
            "path-trie-name");
    for (unsigned char c : name)
      require(c < 128, "path-trie-name");
    require(value < limit, "path-trie-value");
    Node *node = &root;
    for (unsigned char c : name) {
      auto &child = node->children[c];
      if (!child)
        child = std::make_unique<Node>();
      node = child.get();
    }
    node->value = value;
  }
  std::vector<Node *> nodes;
  std::function<void(Node *, unsigned)> compress = [&](Node *node, unsigned depth) {
    require(depth < 512, "path-trie-depth");
    nodes.push_back(node);
    for (auto &[byte, owned] : node->children) {
      std::string label(1, char(byte));
      Node *child = owned.get();
      while (!child->value && child->children.size() == 1) {
        auto &only = *child->children.begin();
        label += char(only.first);
        child = only.second.get();
      }
      node->edges.emplace_back(std::move(label), child);
      compress(child, depth + 1);
    }
    require(node->edges.size() <= 255, "path-trie-edges");
  };
  compress(&root, 0);
  auto uleb = [](std::string &out, uint64_t v) {
    do {
      uint8_t b = v & 127;
      v >>= 7;
      out.push_back(char(b | (v ? 128 : 0)));
    } while (v);
  };
  auto encode = [&](const Node *node) {
    std::string terminal, body;
    if (node->value)
      uleb(terminal, *node->value);
    uleb(body, terminal.size());
    body += terminal;
    body.push_back(char(node->edges.size()));
    for (const auto &[label, child] : node->edges) {
      body += label;
      body.push_back('\0');
      uleb(body, child->offset);
    }
    return body;
  };
  for (int round = 0; round < 128; ++round) {
    uint64_t cursor = 0;
    bool changed = false;
    for (auto *node : nodes) {
      if (node->offset != cursor) {
        node->offset = cursor;
        changed = true;
      }
      cursor += encode(node).size();
    }
    require(cursor < (1ull << 32), "path-trie-size");
    if (!changed) {
      std::string result;
      for (auto *node : nodes)
        result += encode(node);
      auto back = cache::readPathTrie(cache::Span(result), static_cast<uint32_t>(limit));
      require(back.size() == entries.size(), "path-trie-roundtrip");
      for (const auto &[name, value] : entries) {
        auto found = back.find(name);
        require(found != back.end() && found->second == value, "path-trie-roundtrip");
      }
      return result;
    }
  }
  cache::refuse("path-trie-offsets");
}
} // namespace loaders
