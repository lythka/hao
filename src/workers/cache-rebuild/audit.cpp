#include "hao_worker.h"
#include "intake.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/Endian.h"
#include "llvm/Support/FormatVariadic.h"
#include <CommonCrypto/CommonDigest.h>
#include <algorithm>
#include <array>
#include <cstring>
#include <limits>
#include <set>

namespace intake {
namespace {
using Ref = llvm::ArrayRef<uint8_t>;
using namespace llvm::support;
constexpr uint64_t pageSize = 4096;

Ref span(Ref b, uint64_t at, uint64_t size) {
  require(at <= b.size() && size <= b.size() - at, "audit-range");
  return b.slice(at, size);
}
uint32_t le(Ref b, size_t at) {
  return endian::read32le(span(b, at, 4).data());
}
uint64_t wide(Ref b, size_t at) {
  return endian::read64le(span(b, at, 8).data());
}
uint32_t be(Ref b, size_t at) {
  return endian::read32be(span(b, at, 4).data());
}
bool zeros(Ref b) {
  return std::all_of(b.begin(), b.end(), [](uint8_t c) { return c == 0; });
}

struct Mapping {
  uint64_t address, size, file, info, infoSize;
};

std::vector<Mapping> mappings(const File &f, Ref h, uint64_t limit) {
  const auto head = le(h, 16), n = le(h, 20);
  require((head == 552 || head == 568) && n >= 1 && n <= 8 && le(h, 316) == n,
          "audit-mapping-count", f.path);
  auto ordinary = f.read(head, n * 32), slides = f.read(le(h, 312), n * 56);
  std::vector<Mapping> out;
  for (size_t i = 0; i < n; ++i) {
    auto m = span(ordinary, i * 32, 32), s = span(slides, i * 56, 56);
    Mapping row{wide(m, 0), wide(m, 8), wide(m, 16), wide(s, 24), wide(s, 32)};
    require(m.take_front(24) == s.take_front(24) &&
                m.take_back(8) == s.take_back(8) && !(le(m, 28) & ~le(m, 24)),
            "audit-mapping", f.path);
    require(row.size && row.size % pageSize == 0 && row.file % pageSize == 0 &&
                row.file <= limit && row.size <= limit - row.file &&
                row.size <= UINT64_MAX - row.address,
            "audit-mapping-range", f.path);
    require(row.infoSize ? (row.info > 0 && row.info <= limit &&
                            row.infoSize <= limit - row.info)
                         : row.info == 0,
            "audit-slide-range", f.path);
    if (i + 1 == n)
      require(le(m, 24) == 1, "audit-last-mapping", f.path);
    if (!out.empty()) {
      auto prev = out.back();
      require(prev.file + prev.size == row.file &&
                  prev.address + prev.size <= row.address,
              "audit-mapping-order", f.path);
    }
    out.push_back(row);
  }
  require(out.front().file == 0 && out.back().file + out.back().size == limit,
          "audit-mapping-extent", f.path);
  return out;
}

json::Object signature(const File &f, Ref blob, uint64_t limit,
                       uint64_t textSize, CC_SHA256_CTX &whole) {
  const auto length = be(blob, 4);
  require(be(blob, 0) == 0xfade0cc0 && be(blob, 8) == 3 && length >= 36 &&
              length <= blob.size() && blob.size() % 16384 == 0 &&
              blob.size() - length < 16384 && zeros(blob.drop_front(length)),
          "audit-superblob", f.path);
  std::map<uint32_t, Ref> slots;
  std::vector<std::pair<uint32_t, uint64_t>> ranges;
  for (size_t i = 0; i < 3; ++i) {
    const auto kind = be(blob, 12 + i * 8), at = be(blob, 16 + i * 8);
    auto header = span(blob, at, 8);
    auto size = be(header, 4);
    require(at >= 36 && size >= 8 && uint64_t(at) + size <= length,
            "audit-signature-child", f.path);
    require(slots.emplace(kind, span(blob, at, size)).second,
            "audit-signature-slot", f.path);
    ranges.emplace_back(at, uint64_t(at) + size);
  }
  std::sort(ranges.begin(), ranges.end());
  require(ranges[0].first == 36 && ranges[0].second == ranges[1].first &&
              ranges[1].second == ranges[2].first &&
              ranges[2].second == length && slots.count(0) && slots.count(2) &&
              slots.count(0x10000),
          "audit-slot-coverage", f.path);
  auto cd = slots.at(0), req = slots.at(2), cms = slots.at(0x10000);
  require(req.size() == 12 && be(req, 0) == 0xfade0c01 && be(req, 8) == 0 &&
              cms.size() == 8 && be(cms, 0) == 0xfade0b01,
          "audit-signature-format", f.path);
  require(cd.size() >= 88 && be(cd, 0) == 0xfade0c02 && be(cd, 8) == 0x20400 &&
              be(cd, 12) == 2 && be(cd, 24) == 2 && be(cd, 36) == 0x2002000c &&
              zeros(span(cd, 40, 32)) && zeros(span(cd, 80, 8)),
          "audit-codedirectory", f.path);
  const uint64_t hashes = be(cd, 16), ident = be(cd, 20), pages = be(cd, 28);
  require(be(cd, 32) == limit && limit % pageSize == 0 &&
              pages == limit / pageSize && hashes > 152 && ident == 88 &&
              hashes + pages * 32 == cd.size() &&
              endian::read64be(cd.data() + 72) == textSize,
          "audit-coverage", f.path);
  auto name = span(cd, ident, hashes - 64 - ident);
  require(name.back() == 0 &&
              std::all_of(name.begin(), name.end() - 1,
                          [](uint8_t c) { return c > 0 && c < 128; }),
          "audit-identifier", f.path);
  uint8_t sha[CC_SHA256_DIGEST_LENGTH];
  CC_SHA256(req.data(), req.size(), sha);
  require(span(cd, hashes - 64, 32) == Ref(sha) &&
              zeros(span(cd, hashes - 32, 32)),
          "audit-special-slots", f.path);
  for (uint64_t at = 0; at < limit;) {
    running();
    auto data = f.read(at, std::min<uint64_t>(1 << 20, limit - at));
    CC_SHA256_Update(&whole, data.data(), data.size());
    for (size_t n = 0; n < data.size(); n += pageSize) {
      CC_SHA256(data.data() + n, pageSize, sha);
      require(span(cd, hashes + ((at + n) / pageSize) * 32, 32) == Ref(sha),
              "audit-page-hash", f.path);
    }
    at += data.size();
  }
  CC_SHA256_Update(&whole, blob.data(), blob.size());
  return json::Object{{"identifier", std::string(name.begin(), name.end() - 1)},
                      {"code_limit", limit},
                      {"signature_size", int64_t(blob.size())},
                      {"text_size", textSize},
                      {"pages", pages},
                      {"cdhash", digest(cd).substr(0, 40)}};
}

uint64_t members(const File &f, const Mapping &m) {
  const uint64_t pages = m.size / pageSize;
  require(m.infoSize == 40 + pages * 2 && m.infoSize < 64 * 1024 * 1024,
          "audit-slide-size", f.path);
  auto b = f.read(m.info, m.infoSize);
  require(le(b, 0) == 2 && le(b, 4) == pageSize && le(b, 8) == 40 &&
              le(b, 12) == pages && !le(b, 16) && !le(b, 20),
          "audit-slide-header", f.path);
  auto mask = wide(b, 24);
  require(mask != 0, "audit-slide-mask", f.path);
  const unsigned lo = __builtin_ctzll(mask);
  auto run = mask >> lo;
  require(lo >= 2 && !(run & (run + 1)), "audit-slide-mask", f.path);
  uint64_t count = 0;
  for (uint64_t first = 0; first < pages;) {
    running();
    auto n = std::min<uint64_t>(256, pages - first);
    auto data = f.read(m.file + first * pageSize, n * pageSize);
    for (size_t i = 0; i < n; ++i) {
      uint64_t word = endian::read16le(b.data() + 40 + (first + i) * 2);
      if (word == 0x4000)
        continue;
      require(word < 1024, "audit-slide-start", f.path);
      uint64_t pos = word * 4;
      for (;;) {
        require(pos <= pageSize - 8, "audit-slide-page", f.path);
        auto delta = (wide(data, i * pageSize + pos) & mask) >> (lo - 2);
        ++count;
        if (!delta)
          break;
        require(delta >= 8 && delta <= pageSize - 8 - pos, "audit-slide-delta",
                f.path);
        pos += delta;
      }
    }
    first += n;
  }
  return count;
}
} // namespace

std::map<std::string, std::string> auditSources(const fs::path &capture,
                                                const std::string &expected,
                                                bool total) {
  File doc(capture);
  require(doc.size <= 8 * 1024 * 1024, "audit-manifest-size", capture);
  auto bytes = doc.read(0, doc.size);
  require(digest(bytes) == expected, "audit-manifest-hash", capture);
  doc.verify();
  auto v = parseJson(
      llvm::StringRef(reinterpret_cast<char *>(bytes.data()), bytes.size()),
      capture);
  auto &root = object(v, capture);
  auto files = root.getArray("files");
  auto count = root.getInteger("cache_files");
  require(count && *count >= 1 && *count <= 128 && files &&
              size_t(*count) <= files->size(),
          "audit-file-count", capture);
  const fs::path main = field(root, "main", capture);
  const std::string stem = "dyld_shared_cache_x86_64";
  require(main.filename() == stem, "audit-family-name", capture);
  if (total) // within another operation the caller's total includes the files
    hao_total(*count);
  std::set<fs::path> seen;
  json::Array signs, slides;
  for (int64_t i = 0; i < *count; ++i) {
    auto &row = object((*files)[i], capture);
    fs::path p = field(row, "path", capture);
    auto name = p.filename().string();
    require(p.parent_path() == main.parent_path() &&
                (i == 0 ? p == main : name.rfind(stem + ".", 0) == 0) &&
                seen.insert(p).second,
            "audit-family-path", p);
    hao_item(name.c_str());
    File f(p);
    auto size = row.getInteger("size");
    require(size && *size >= 0 && uint64_t(*size) == f.size,
            "audit-source-size", p);
    auto h = f.read(0, 552);
    require(!memcmp(h.data(), "dyld_v1  x86_64", 16), "audit-architecture", p);
    uint64_t limit = wide(h, 40), ss = wide(h, 48);
    require(limit > 0 && limit <= f.size && ss == f.size - limit &&
                ss <= 64 * 1024 * 1024,
            "audit-signature-range", p);
    auto maps = mappings(f, h, limit);
    auto sig = f.read(limit, ss);
    CC_SHA256_CTX whole;
    CC_SHA256_Init(&whole);
    signs.push_back(json::Object{
        {"path", p.string()},
        {"signature", signature(f, sig, limit, maps.front().size, whole)}});
    uint8_t hash[32];
    CC_SHA256_Final(hash, &whole);
    require(llvm::toHex(Ref(hash), true) == field(row, "sha256", capture),
            "audit-source-hash", p);
    for (auto &m : maps)
      if (m.infoSize)
        slides.push_back(json::Object{{"file", p.string()},
                                      {"address", m.address},
                                      {"size", m.size},
                                      {"chain_members", members(f, m)}});
    f.verify();
    hao_add(1);
  }
  json::Object out{{"schema", 1},
                   {"signatures", std::move(signs)},
                   {"slides", std::move(slides)},
                   {"classification",
                    "complete source signature pages and supported slide "
                    "chains decoded; final-output gates not checked here"}};
  return {{"source-audit.json",
           llvm::formatv("{0:2}\n", json::Value(std::move(out))).str()}};
}
} // namespace intake
