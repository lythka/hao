#include "inventory.h"
#include "hao_worker.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/FormatVariadic.h"
#include <cstring>
#include <map>
#include <set>

namespace intake {
namespace {
using View = llvm::ArrayRef<uint8_t>;
View span(View b, uint64_t at, uint64_t size) {
  require(at <= b.size() && size <= b.size() - at, "program-pool-extent");
  return b.slice(at, size);
}
template <class T> T word(View b, uint64_t at) {
  T v;
  auto s = span(b, at, sizeof(T));
  memcpy(&v, s.data(), sizeof(T));
  return v;
}
uint64_t uleb(View b, uint64_t &at) {
  uint64_t result = 0;
  for (unsigned shift = 0; shift <= 63; shift += 7) {
    uint8_t v = word<uint8_t>(b, at++);
    require(shift < 63 || v <= 1, "program-trie-integer");
    result |= uint64_t(v & 127) << shift;
    if (!(v & 128))
      return result;
  }
  throw Stop("program-trie-integer", {});
}
std::string text(View b, uint64_t &at) {
  require(at < b.size(), "program-pool-string");
  auto *p = b.data() + at;
  auto *end = static_cast<const uint8_t *>(memchr(p, 0, b.size() - at));
  require(end != nullptr, "program-pool-string");
  std::string s(reinterpret_cast<const char *>(p), end - p);
  require(json::isUTF8(s), "program-pool-utf8");
  at += s.size() + 1;
  return s;
}
struct Trie {
  View bytes;
  uint64_t poolSize;
  std::map<uint64_t, std::set<std::string>> byOffset;
  std::set<std::string> paths;
  std::set<uint64_t> ancestors;
  size_t visits = 0;
  void visit(uint64_t at, const std::string &name) {
    running();
    require(ancestors.size() < 512 && ancestors.insert(at).second &&
                ++visits <= 1000000 && name.size() <= 4096,
            "program-trie-cycle-or-depth");
    auto start = at;
    uint64_t length = uleb(bytes, at);
    View term = span(bytes, at, length);
    at += length;
    if (length) {
      uint64_t p = 0;
      auto offset = uleb(term, p);
      require(p == length && offset < poolSize && !name.empty() &&
                  name[0] == '/' && paths.insert(name).second,
              "program-trie-terminal");
      byOffset[offset].insert(name);
    }
    auto count = word<uint8_t>(bytes, at++);
    std::set<std::string> initials;
    for (unsigned i = 0; i < count; ++i) {
      auto label = text(bytes, at);
      auto child = uleb(bytes, at);
      require(!label.empty() && child < bytes.size(), "program-trie-edge");
      // Labels are UTF-8; compare the first Unicode scalar (Python's label[0]).
      auto c = static_cast<unsigned char>(label[0]);
      size_t width = c < 128 ? 1 : c < 224 ? 2 : c < 240 ? 3 : 4;
      require(initials.insert(label.substr(0, width)).second,
              "program-trie-edge");
      visit(child, name + label);
    }
    ancestors.erase(start);
  }
};
json::Object identity(View set) {
  require(word<uint32_t>(set, 0) == 0x73703464 &&
              word<uint32_t>(set, 4) == 0x9593b355 &&
              word<uint32_t>(set, 8) == set.size() &&
              word<uint32_t>(set, 12) > 0,
          "program-pool-header");
  auto main = word<uint32_t>(set, word<uint32_t>(set, 16));
  require(main <= set.size(), "program-pool-main");
  auto loader = set.drop_front(main);
  require(word<uint32_t>(loader, 0) == 0x6c347964 &&
              word<uint16_t>(loader, 6) == 0x8000,
          "program-pool-loader");
  uint64_t p = word<uint16_t>(loader, 32);
  json::Object info{
      {"path", text(loader, p)}, {"cdhash", nullptr}, {"check_cdhash", false}};
  if (auto fvi = word<uint16_t>(loader, 42)) {
    auto v = span(loader, fvi, 56);
    require(v[52] <= 1 && v[53] <= 1, "program-validation-flags");
    info["cdhash"] = llvm::toHex(v.slice(32, 20), true);
    info["check_cdhash"] = bool(v[53]);
  }
  return info;
}
} // namespace

json::Object programInventoryOf(llvm::ArrayRef<uint8_t> pool, llvm::ArrayRef<uint8_t> trie) {
  require(!pool.empty() && !trie.empty(), "program-inventory-size");
  uint64_t poolSize = pool.size();
  Trie tree{trie, poolSize};
  tree.visit(0, "");
  json::Object rows, keys;
  for (const auto &[offset, names] : tree.byOffset) {
    running();
    require(offset % 8 == 0, "program-set-alignment");
    span(pool, offset, 20);
    auto size = word<uint32_t>(pool, offset + 8);
    auto info = identity(span(pool, offset, size));
    std::string path = info.getString("path")->str();
    require(!rows.get(path), "program-path-duplicate");
    json::Array aliases;
    for (const auto &key : names) {
      aliases.push_back(key);
      keys[key] = path;
    }
    info["offset"] = int64_t(offset);
    info["size"] = int64_t(size);
    info["keys"] = std::move(aliases);
    rows[path] = std::move(info);
  }
  return json::Object{{"rows", std::move(rows)}, {"keys", std::move(keys)}};
}

std::map<std::string, std::string>
programInventory(const fs::path &source, const std::string &expected) {
  File f(source);
  require(f.size >= 16 && f.size <= (384ULL << 20), "program-inventory-size",
          source);
  auto bytes = f.read(0, f.size);
  f.verify();
  require(digest(bytes) == expected, "program-inventory-changed", source);
  View input(bytes);
  auto poolSize = word<uint64_t>(input, 0);
  auto trieSize = word<uint64_t>(input, 8);
  auto pool = span(input, 16, poolSize);
  auto trie = span(input, 16 + poolSize, trieSize);
  require(poolSize && trieSize && trieSize == input.size() - 16 - poolSize,
          "program-inventory-size");
  auto inventory = programInventoryOf(pool, trie);
  hao_total(int64_t(inventory.getObject("rows")->size()));
  hao_add(int64_t(inventory.getObject("rows")->size()));
  return {{"inventory.json", llvm::formatv("{0}\n", json::Value(std::move(inventory))).str()}};
}
} // namespace intake
