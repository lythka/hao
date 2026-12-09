#include "../intake.h"
#include "model.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/ConvertUTF.h"
#include <AppleArchive/AppleArchive.h>
#include <uuid/uuid.h>
#include <unordered_map>

namespace intake {
namespace {
unsigned width(uint64_t n) {
  return n < 256 ? 1 : n < 65536 ? 2 : n <= UINT32_MAX ? 4 : 8;
}
void put(std::string &out, uint64_t n, unsigned bytes) {
  while (bytes) {
    --bytes;
    out.push_back(static_cast<char>(n >> (8 * bytes)));
  }
}
void integer(std::string &out, uint64_t n) {
  unsigned bytes = width(n);
  if (n > INT64_MAX) {
    out.push_back(0x14);
    put(out, 0, 8);
  } else {
    out.push_back(0x10 + llvm::Log2_32(bytes));
  }
  put(out, n, bytes);
}
void length(std::string &out, unsigned tag, size_t count) {
  out.push_back(tag | std::min<size_t>(count, 15));
  if (count >= 15) integer(out, count);
}

// Object order is part of the release pin. Keep dictionary key order,
// intern scalar values, and preserve shared containers (the two cache lookups).
struct Node {
  std::string data;
  std::vector<size_t> children;
};
class Plist {
  std::vector<Node> nodes;
  std::unordered_map<std::string, size_t> scalars;
  std::vector<size_t> containers;

  size_t scalar(std::string value) {
    auto [it, fresh] = scalars.emplace(value, nodes.size());
    if (fresh) nodes.push_back({std::move(value), {}});
    return it->second;
  }
  size_t flatten(const json::Value &v) {
    running();
    std::string data;
    if (auto s = v.getAsString()) {
      if (llvm::all_of(*s, [](unsigned char c){ return c < 128; })) {
        length(data, 0x50, s->size());
        data += s->str();
      } else {
        llvm::SmallVector<llvm::UTF16, 64> utf16;
        require(llvm::convertUTF8ToUTF16String(*s, utf16), "atlas-text");
        length(data, 0x60, utf16.size());
        for (auto c : utf16) put(data, c, 2);
      }
      return scalar(std::move(data));
    }
    if (auto n = v.getAsUINT64()) {
      integer(data, *n);
      return scalar(std::move(data));
    }
    if (auto o = v.getAsObject()) {
      if (auto hex = o->getString("bytes")) {
        std::string binary;
        require(llvm::tryGetFromHex(*hex, binary), "atlas-bytes");
        length(data, 0x40, binary.size());
        return scalar(data + binary);
      }
      if (auto ref = o->getInteger("ref")) {
        require(*ref >= 0 && size_t(*ref) < containers.size(), "atlas-ref");
        return containers[*ref];
      }
    }
    const auto id = nodes.size();
    nodes.emplace_back();
    containers.push_back(id);
    std::vector<size_t> children;
    if (auto list = v.getAsArray()) {
      length(data, 0xa0, list->size());
      for (const auto &item : *list) children.push_back(flatten(item));
    } else {
      auto pairs = object(v, {}).getArray("pairs");
      require(pairs, "atlas-dictionary");
      length(data, 0xd0, pairs->size());
      for (unsigned i : {0, 1}) {
        for (const auto &item : *pairs) {
          auto row = item.getAsArray();
          require(row && row->size() == 2 && (*row)[0].getAsString(), "atlas-key");
          children.push_back(flatten((*row)[i]));
        }
      }
    }
    nodes[id] = {std::move(data), std::move(children)};
    return id;
  }
public:
  std::string encode(const json::Value &model) {
    flatten(model);
    std::string out = "bplist00";
    const auto refs = width(nodes.size());
    std::vector<size_t> offsets;
    for (auto &node : nodes) {
      running();
      offsets.push_back(out.size());
      out += node.data;
      for (auto child : node.children) put(out, child, refs);
    }
    auto table = out.size();
    auto bytes = width(table);
    for (auto offset : offsets) put(out, offset, bytes);
    out.append(6, '\0');
    out.push_back(bytes);
    out.push_back(refs);
    for (uint64_t n : {uint64_t(nodes.size()), uint64_t(0), uint64_t(table)}) put(out, n, 8);
    return out;
  }
};

std::string header(const std::string &path, const std::string &target, size_t length) {
  std::unique_ptr<std::remove_pointer_t<AAHeader>, decltype(&AAHeaderDestroy)>
      h(AAHeaderCreate(), AAHeaderDestroy);
  require(h && AAHeaderAppendFieldUInt(h.get(), AA_FIELD_TYP, target.empty() ? 'F' : 'L') == 0 &&
          AAHeaderAppendFieldCString(h.get(), AA_FIELD_PAT, path.c_str()) >= 0, "archive-header");
  int rc = target.empty() ? AAHeaderAppendFieldBlob(h.get(), AA_FIELD_DAT, length)
                          : AAHeaderAppendFieldCString(h.get(), AA_FIELD_LNK, target.c_str());
  require(rc >= 0, "archive-field");
  auto size = AAHeaderGetEncodedSize(h.get());
  auto bytes = AAHeaderGetEncodedData(h.get());
  require(size && bytes, "archive-encoding");
  return {reinterpret_cast<const char *>(bytes), size};
}
}
std::map<std::string, std::string> renderAtlas(const fs::path &model) {
  File f(model);
  require(f.size <= 128U * 1024 * 1024, "atlas-model-size", model);
  auto bytes = f.read(0, f.size);
  f.verify();
  auto doc = parseJson(llvm::StringRef(reinterpret_cast<char *>(bytes.data()), bytes.size()), model);
  const auto &o = object(doc, model);
  auto id = field(o, "uuid", model);
  const auto *tree = o.get("tree");
  require(tree, "atlas-tree");
  return {{"cache.atlas", encodeAtlas(id, *tree)}};
}
std::string encodeAtlas(const std::string &id, const json::Value &tree) {
  uuid_t uuid;
  require(id.size() == 36 && uuid_parse(id.c_str(), uuid) == 0, "atlas-uuid");
  char canonical[37];
  uuid_unparse_upper(uuid, canonical);
  require(id == canonical, "atlas-uuid");
  auto payload = Plist().encode(tree);
  auto file = id + ".plist";
  auto link = header("caches/names/dyld_shared_cache_x86_64.plist", "../uuids/" + file, 0);
  return link + header("caches/uuids/" + file, "", payload.size()) + payload;
}
}
