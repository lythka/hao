#include "swift_rows.h"
#include "hao_worker.h"
#include <algorithm>
#include <cstring>
#include <tuple>

namespace intake {
namespace {
constexpr uint64_t offsetMask = (1ULL << 48) - 1;
struct Row {
  uint64_t key, protocol, value;
};
class Reader {
  const Bytes &data;
  size_t pos = 0;

public:
  explicit Reader(const Bytes &bytes) : data(bytes) {}
  size_t left() const { return data.size() - pos; }
  template <class T> T word() {
    require(left() >= sizeof(T), "swift-input-truncated");
    T x;
    // Both worker architectures and SWC1 are little endian.
    std::memcpy(&x, data.data() + pos, sizeof(x));
    pos += sizeof(x);
    return x;
  }
  std::string_view name(size_t length) {
    require(left() >= length, "swift-name-truncated");
    std::string_view s(reinterpret_cast<const char *>(data.data() + pos),
                       length);
    pos += length;
    return s;
  }
};
template <class T> void append(std::string &out, T x) {
  out.append(reinterpret_cast<const char *>(&x), sizeof(x));
}
} // namespace

std::map<std::string, std::string> swiftRows(const fs::path &source,
                                             const std::string &expected) {
  File file(source);
  require(file.size >= 12 && file.size <= 128ULL << 20, "swift-input-size",
          source);
  auto bytes = file.read(0, file.size);
  file.verify();
  require(digest(bytes) == expected, "swift-input-changed", source);
  return {{"rows.input", canonicalSwiftRows(bytes, true)}};
}

std::string canonicalSwiftRows(const Bytes &bytes, bool reportProgress) {
  Reader in(bytes);
  constexpr uint32_t magic = 0x31435753;
  require(in.word<uint32_t>() == magic, "swift-input-magic");
  auto kind = in.word<uint32_t>(), count = in.word<uint32_t>();
  require(kind < 3 && count <= 1000000 && in.left() >= uint64_t(count) * 24,
          "swift-input-header");
  if (reportProgress)
    hao_total(count);
  std::vector<Row> rows;
  rows.reserve(count);
  std::map<std::string_view, uint64_t> canonical;
  std::map<uint64_t, std::string_view> names;
  for (uint32_t i = 0; i < count; ++i) {
    if ((i & 4095) == 0)
      running();
    Row row{in.word<uint64_t>(), in.word<uint64_t>(), in.word<uint64_t>()};
    require(row.protocol < (1ULL << 47) && !(row.value & 1),
            "swift-row-protocol");
    if (kind == 2) {
      auto offset = row.key & offsetMask, length = row.key >> 48;
      require(offset + std::max<uint64_t>(length, 1) <= (1ULL << 36),
              "swift-name-extent");
      auto name = in.name(length);
      auto [n, added] = names.emplace(row.key, name);
      require(added || n->second == name, "swift-name-conflict");
      auto [c, fresh] = canonical.emplace(name, row.key);
      if (!fresh)
        c->second = std::min(c->second, row.key);
    } else {
      require(row.key < (1ULL << 47), "swift-row-offset");
    }
    rows.push_back(row);
    if (reportProgress && (i & 4095) == 4095)
      hao_add(4096);
  }
  if (reportProgress)
    hao_add(count % 4096);
  require(in.left() == 0, "swift-input-trailing");
  if (kind == 2)
    for (auto &r : rows)
      r.key = canonical.at(names.at(r.key));
  std::sort(rows.begin(), rows.end(), [kind](const Row &a, const Row &b) {
    if (kind == 2)
      return std::make_tuple(a.key & offsetMask, a.key >> 48, a.protocol,
                             a.value) < std::make_tuple(b.key & offsetMask,
                                                        b.key >> 48, b.protocol,
                                                        b.value);
    return std::tie(a.key, a.protocol, a.value) <
           std::tie(b.key, b.protocol, b.value);
  });
  std::string out;
  out.reserve(bytes.size());
  append(out, magic);
  append(out, kind);
  append(out, count);
  for (size_t i = 0; i < rows.size(); ++i) {
    if ((i & 4095) == 0)
      running();
    const auto &r = rows[i];
    append(out, r.key);
    append(out, r.protocol);
    append(out, r.value);
    if (kind == 2)
      out.append(names.at(r.key));
  }
  return out;
}
} // namespace intake
