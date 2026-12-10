#include "sign.h"
#include <algorithm>

namespace cache {

namespace {
const uint64_t PAGE = 4096, ALIGN = 16384;
const uint8_t REQUIREMENTS[12] = {0xfa, 0xde, 0x0c, 0x01, 0, 0, 0, 12, 0, 0, 0, 0};
const uint8_t EMPTY_CMS[8] = {0xfa, 0xde, 0x0b, 0x01, 0, 0, 0, 8};

void put32(std::string &out, uint64_t at, uint32_t value) {
  out[at] = static_cast<char>(value >> 24), out[at + 1] = static_cast<char>(value >> 16);
  out[at + 2] = static_cast<char>(value >> 8), out[at + 3] = static_cast<char>(value);
}
} // namespace

SignatureGeometry signatureGeometry(uint64_t limit, std::string_view identifier) {
  require(limit > 0 && limit < (1ull << 32) && limit % PAGE == 0, "signature-code-limit");
  for (unsigned char c : identifier)
    require(c != 0 && c < 0x80, "signing-identifier");
  require(identifier.size() + 1 <= 1024, "signing-identifier");
  uint64_t hashes = 88 + identifier.size() + 1 + 64;
  uint64_t directory = hashes + (limit / PAGE) * 32;
  return {hashes, directory, (36 + directory + 20 + ALIGN - 1) / ALIGN * ALIGN};
}

std::string signatureBlob(const std::vector<PageHash> &hashes, uint64_t limit, std::string_view identifier,
                          uint64_t textSize) {
  require(textSize > 0 && textSize <= limit, "signature-exec-span");
  SignatureGeometry g = signatureGeometry(limit, identifier);
  require(hashes.size() == limit / PAGE, "signature-page-count");
  std::string out(g.size, '\0');
  uint64_t end = 36 + g.directorySize;
  const uint32_t super[9] = {0xfade0cc0, static_cast<uint32_t>(end + 20), 3, 0, 36, 2,
                             static_cast<uint32_t>(end), 0x10000, static_cast<uint32_t>(end + 12)};
  for (int i = 0; i < 9; i++)
    put32(out, 4 * i, super[i]);
  const uint32_t directory[9] = {0xfade0c02, static_cast<uint32_t>(g.directorySize), 0x20400, 2,
                                 static_cast<uint32_t>(g.hashesOffset), 88, 2,
                                 static_cast<uint32_t>(limit / PAGE), static_cast<uint32_t>(limit)};
  for (int i = 0; i < 9; i++)
    put32(out, 36 + 4 * i, directory[i]);
  out[36 + 36] = 32, out[36 + 37] = 2, out[36 + 38] = 0, out[36 + 39] = 12;
  // scatter, team, spare, codeLimit64, execSegBase and execSegFlags stay zero.
  put32(out, 36 + 72, static_cast<uint32_t>(textSize >> 32));
  put32(out, 36 + 76, static_cast<uint32_t>(textSize));
  out.replace(36 + 88, identifier.size(), identifier);
  PageHash requirements = Sha256::of(Span(REQUIREMENTS, sizeof REQUIREMENTS));
  out.replace(36 + g.hashesOffset - 64, 32, reinterpret_cast<const char *>(requirements.data()), 32);
  out.replace(end, 12, reinterpret_cast<const char *>(REQUIREMENTS), 12);
  out.replace(end + 12, 8, reinterpret_cast<const char *>(EMPTY_CMS), 8);
  for (size_t i = 0; i < hashes.size(); i++)
    out.replace(36 + g.hashesOffset + 32 * i, 32, reinterpret_cast<const char *>(hashes[i].data()), 32);
  return out;
}

std::array<uint8_t, 16> uuidFromDirectory(std::string_view blob) {
  Span all(blob);
  uint32_t size = all.be32(40);
  PageHash digest = Sha256::of(all.sub(36, size));
  std::array<uint8_t, 16> uuid;
  std::memcpy(uuid.data(), digest.data(), 16);
  uuid[6] = (uuid[6] & 15) | 0x30;
  uuid[8] = (uuid[8] & 63) | 0x80;
  return uuid;
}

SignatureInfo inspectSignature(Span code, bool verifyPages) {
  require(code.size >= 552, "cache-header-short");
  uint64_t offset = code.u64(40), size = code.u64(48);
  require(offset > 0 && add(offset, size) == code.size, "signature-not-at-end");
  Span blob = code.sub(offset, size);
  Span head = blob.sub(0, 12);
  uint32_t length = head.be32(4), count = head.be32(8);
  require(head.be32(0) == 0xfade0cc0 && count == 3 && length >= 36 && length <= size, "signature-superblob");
  require(size % ALIGN == 0 && size - length < ALIGN && blob.from(length).zero(), "signature-padding");
  Span directory, requirements, cms;
  uint32_t directoryMagic = 0;
  bool seen[3] = {false, false, false};
  std::vector<std::pair<uint64_t, uint64_t>> ranges;
  for (uint32_t i = 0; i < 3; i++) {
    uint32_t kind = blob.be32(12 + 8 * i), start = blob.be32(16 + 8 * i);
    int slot = kind == 0 ? 0 : kind == 2 ? 1 : kind == 0x10000 ? 2 : -1;
    require(slot >= 0, "signature-slots");
    require(!seen[slot] && start >= 36, "signature-index");
    seen[slot] = true;
    Span child = blob.sub(start, 8);
    uint32_t childSize = child.be32(4);
    require(childSize >= 8 && static_cast<uint64_t>(start) + childSize <= length, "signature-child-range");
    Span body = blob.sub(start, childSize);
    if (slot == 0)
      directory = body, directoryMagic = child.be32(0);
    else if (slot == 1)
      requirements = body;
    else
      cms = body;
    ranges.emplace_back(start, start + childSize);
  }
  std::sort(ranges.begin(), ranges.end());
  require(ranges[0].first == 36 && ranges[2].second == length && ranges[0].second == ranges[1].first &&
              ranges[1].second == ranges[2].first,
          "signature-children-overlap-or-gap");
  require(requirements.equals(Span(REQUIREMENTS, sizeof REQUIREMENTS)), "signature-requirements");
  require(cms.equals(Span(EMPTY_CMS, sizeof EMPTY_CMS)), "signature-cms-not-empty");
  Span cd = directory;
  require(cd.size >= 88 && directoryMagic == 0xfade0c02, "code-directory");
  uint32_t version = cd.be32(8), flags = cd.be32(12), hashes = cd.be32(16), ident = cd.be32(20),
           special = cd.be32(24), pages = cd.be32(28), limit = cd.be32(32);
  require(version == 0x20400 && flags == 2 && special == 2, "code-directory-version-or-flags");
  require(cd.u8(36) == 32 && cd.u8(37) == 2 && cd.u8(38) == 0 && cd.u8(39) == 12, "code-directory-hash-format");
  require(cd.sub(40, 32).zero() && cd.sub(80, 8).zero(), "code-directory-fields");
  require(offset == limit && limit % PAGE == 0 && pages == limit / PAGE, "signature-coverage");
  require(ident == 88 && hashes >= 64 && ident < hashes - 64 && hashes + static_cast<uint64_t>(pages) * 32 == cd.size,
          "code-directory-hash-table");
  Span identity = cd.sub(ident, hashes - 64 - ident);
  require(identity.u8(identity.size - 1) == 0 && !std::memchr(identity.data, 0, identity.size - 1),
          "code-directory-identifier");
  for (uint64_t i = 0; i + 1 < identity.size; i++)
    require(identity.data[i] < 0x80, "code-directory-identifier");
  PageHash expected = Sha256::of(Span(REQUIREMENTS, sizeof REQUIREMENTS));
  require(cd.sub(hashes - 64, 32).equals(Span(expected.data(), 32)), "requirements-hash");
  require(cd.sub(hashes - 32, 32).zero(), "info-slot-hash");
  uint64_t textSize = cd.be64(72);
  require(textSize == code.u64(code.u32(16) + 8ull), "exec-segment-size");
  if (verifyPages)
    for (uint32_t i = 0; i < pages; i++) {
      PageHash page = Sha256::of(code.sub(i * PAGE, PAGE));
      require(cd.sub(hashes + 32ull * i, 32).equals(Span(page.data(), 32)), "code-page-hash",
              [&] { return hex(i); });
    }
  PageHash whole = Sha256::of(cd);
  return {std::string(identity.text().substr(0, identity.size - 1)), hexBytes(whole.data(), 20), limit, size, textSize,
          pages, cd.sub(hashes, uint64_t(pages) * 32)};
}

} // namespace cache
