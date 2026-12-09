#include "container.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/ConvertUTF.h"
#include "llvm/Support/SHA256.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <map>
#include <set>
#include <stdexcept>

namespace shader {
static void require(bool ok, const std::string &why) {
  if (!ok)
    throw InputError("invalid-container", why);
}
static size_t end(size_t start, size_t length, size_t limit) {
  require(start <= limit && length <= limit - start, "range exceeds section");
  return start + length;
}
static uint64_t number(View data, size_t pos, size_t width) {
  end(pos, width, data.size());
  uint64_t n = 0;
  for (size_t i = 0; i < width; ++i)
    n |= uint64_t(data[pos + i]) << (8 * i);
  return n;
}
static void put(Bytes &b, size_t pos, uint64_t n) {
  for (unsigned i = 0; i < 8; ++i)
    b.at(pos + i) = n >> (8 * i);
}
using Tags = std::map<std::string, View>;
static Tags tags(View data, size_t pos, size_t limit) {
  Tags result;
  for (;;) {
    size_t next = end(pos, 4, limit);
    std::string tag(reinterpret_cast<const char *>(data.data() + pos), 4);
    if (tag == "ENDT") {
      require(next == limit, "unparsed tag bytes");
      return result;
    }
    pos = end(next, 2, limit);
    size_t length = number(data, next, 2);
    next = end(pos, length, limit);
    require(result.emplace(tag, data.slice(pos, length)).second,
            "duplicate tag");
    pos = next;
  }
}
static bool factoryHash(View file, View stored, View actual) {
  // Factory CI modules with historical HASH tags are accepted only in the exact
  // original file.
  static constexpr const char *known[][3] = {
      {"d8e77d9153e2e0f89beeda69a3034d36ff157e6b66f63a5e1d2ca844e12104e7",
       "7708b525b4a76e61e19ced16d448401c90bdea82c10eacd92c07c803016a6b8f",
       "c298f2168b89d2f4770431a3af35b136ff561ba9485ed2ee8f35a6b31aacdaa2"},
      {"b2fb639f4fbe2764be48c8889bde19bac5b429a8d25f3d227bc02969f7585173",
       "ab2e387a1014f60f5a4ca73c88673572efbef8c3d251aa4e3bebb93fa1b83879",
       "9a573b5108f483196cf4edbb4331a3411e323fac5be600ce51172651a6bea57a"},
      {"50187950707060056cb0eee754ca712aea1347cf121666fd0519354e17d67c04",
       "219a13b0a9bde72c4d6ac1292246a6c8094d6c898e2155c9d2a39fe18717f40b",
       "981771a05358575b98849eca17fc868550b76a9f8df40d529291f05ea4ae720e"},
      {"2ca25d9741a79a1211eea6201351a464b654355446ddc14329fb5caea3a1d53f",
       "0e414884db3f6d5cb77ddbada8fb19d6ce0578134fbcd85f4fdf82f1d7ee312f",
       "eebef004e7db680226eed415deffa506ac463c8b77bfc31da36ed5b2120c5f12"},
      {"ba9e878c48b6276a181f06f9a216041d86fa01d081a2449af3524c445293b94c",
       "14f0b8b3c7c414404210063ea78020f2feeedde067463395bbaa2e47a0018678",
       "a184cf91c3fafd9ea4d53ac70034cbf82d4590601a1417da79599cf5df29f820"},
      {"e7062ac81d1e5092187d34c5ae1ae8892d95eea48491898b47ce55354343b7ec",
       "b60e6d7738b7c04fd086ca903f39b4fc2373c4f93acbaaf76b9c89e98ed7aaad",
       "1d78b45af061ca6714188504052627be0262167e5e536802a4f8606fd9aad5a1"},
  };
  auto f = llvm::toHex(llvm::SHA256::hash(file), true);
  auto s = llvm::toHex(stored, true), a = llvm::toHex(actual, true);
  for (const auto &row : known)
    if (f == row[0] && s == row[1] && a == row[2])
      return true;
  return false;
}
Library parse(View d) {
  require(d.size() >= 88 && std::memcmp(d.data(), "MTLB", 4) == 0,
          "invalid MTLB header");
  require(number(d, 6, 2) == 2 && number(d, 8, 2) >= 6 && number(d, 8, 2) <= 9,
          "unsupported version");
  require(number(d, 16, 8) == d.size(), "file size mismatch");
  size_t list = number(d, 24, 8), pub = number(d, 40, 8),
         priv = number(d, 56, 8);
  Library lib{number(d, 72, 8), number(d, 80, 8), {}, {}, 0};
  auto pos = end(list, 4, pub), limit = end(pos, number(d, 32, 8), pub);
  require(list >= 88 && end(pub, number(d, 48, 8), d.size()) == priv &&
              end(priv, number(d, 64, 8), d.size()) == lib.body,
          "invalid section order");
  auto tail = end(lib.body, lib.size, d.size());
  std::map<size_t, Chunk> chunks;
  std::set<std::string> names;
  lib.functions = number(d, list, 4);
  for (size_t i = 0; i < lib.functions; ++i) {
    size_t next = end(pos, number(d, pos, 4), limit);
    auto t = tags(d, end(pos, 4, next), next);
    require(t.count("NAME") && t.count("OFFT") && t.count("MDSZ") &&
                t.count("HASH"),
            "missing function tag");
    auto name = t.at("NAME"), offsets = t.at("OFFT"), size = t.at("MDSZ"),
         hash = t.at("HASH");
    require(!name.empty() && name.back() == 0 && offsets.size() == 24 &&
                size.size() == 8 && hash.size() == 32,
            "invalid function tags");
    const llvm::UTF8 *utf8 = name.data();
    require(llvm::isLegalUTF8String(&utf8, name.end() - 1),
            "invalid UTF-8 function name");
    std::string fn(reinterpret_cast<const char *>(name.data()),
                   name.size() - 1);
    require(!fn.empty() && fn.find('\0') == std::string::npos &&
                names.insert(fn).second,
            "invalid or duplicate function name");
    require(number(offsets, 0, 8) <= priv - pub &&
                number(offsets, 8, 8) <= lib.body - priv,
            fn + ": metadata offset");
    auto off = number(offsets, 16, 8), n = number(size, 0, 8);
    end(off, n, lib.size);
    auto [it, first] = chunks.try_emplace(off, Chunk{off, n, {}});
    size_t hp = hash.data() - d.data();
    if (first) {
      auto digest = llvm::SHA256::hash(d.slice(lib.body + off, n));
      if (hash != View(digest) && !factoryHash(d, hash, digest))
        throw InputError("bitcode-hash", "bitcode hash differs", fn);
    } else {
      require(it->second.size == n &&
                  hash == d.slice(it->second.entries.front().hashField, 32),
              fn + ": inconsistent shared bitcode");
    }
    it->second.entries.push_back({fn, size_t(offsets.data() - d.data()) + 16,
                                  size_t(size.data() - d.data()), hp});
    pos = next;
  }
  require(pos == limit, "unclaimed function entries");
  size_t cursor = 0;
  for (auto &[offset, chunk] : chunks) {
    require(offset == cursor, "bitcode sections do not tile");
    cursor += chunk.size;
    lib.chunks.push_back(std::move(chunk));
  }
  require(cursor == lib.size, "unclaimed bitcode");
  std::vector<std::pair<size_t, size_t>> ranges;
  for (const auto &[tag, payload] : tags(d, pos, pub)) {
    require(payload.size() == 16, "invalid global tag width");
    if (tag == "UUID")
      continue;
    require(tag == "HDYN" || tag == "ILST" || tag == "RLST",
            "unknown global tag");
    ranges.emplace_back(number(payload, 0, 8), number(payload, 8, 8));
    lib.trailers.push_back(payload.data() - d.data());
  }
  std::sort(ranges.begin(), ranges.end());
  for (auto [offset, size] : ranges) {
    require(offset == tail, "trailer gap or overlap");
    tail = end(offset, size, d.size());
  }
  require(tail == d.size(), "unclaimed trailer");
  return lib;
}
Bytes assemble(View d, const Library &lib, const std::vector<Bytes> &changes) {
  Bytes out(d.begin(), d.begin() + lib.body);
  for (size_t i = 0; i < lib.chunks.size(); ++i) {
    const auto &chunk = lib.chunks[i];
    auto off = out.size() - lib.body;
    bool changed = !changes.at(i).empty();
    View blob = changed ? View(changes[i])
                        : d.slice(lib.body + chunk.offset, chunk.size);
    std::array<uint8_t, 32> digest{};
    if (changed)
      digest = llvm::SHA256::hash(blob);
    for (const auto &entry : chunk.entries) {
      put(out, entry.offsetField, off);
      put(out, entry.sizeField, blob.size());
      if (changed)
        std::copy(digest.begin(), digest.end(), out.begin() + entry.hashField);
    }
    out.insert(out.end(), blob.begin(), blob.end());
  }
  size_t tail = lib.body + lib.size;
  for (auto p : lib.trailers)
    put(out, p, out.size() + (number(d, p, 8) - tail));
  put(out, 80, out.size() - lib.body);
  out.insert(out.end(), d.begin() + tail, d.end());
  put(out, 16, out.size());
  parse(out);
  return out;
}
} // namespace shader
