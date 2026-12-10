// The ad-hoc code signature of a cache file as dyld-1378's cache builder writes it (SubCache.cpp codeSign):
// SHA-256, 4 KiB pages, CodeDirectory version 0x20400, empty requirements and an empty CMS blob. This is a
// layout, not a trust decision; any other shape is refused when read.
#pragma once
#include "files.h"
#include <array>
#include <string>
#include <vector>

namespace cache {

using PageHash = std::array<uint8_t, 32>;

struct SignatureGeometry {
  uint64_t hashesOffset; // of the first code hash, in the CodeDirectory
  uint64_t directorySize;
  uint64_t size; // of the whole blob, a multiple of 16 KiB
};
// LIMIT is the signed length: more than 0, below 4 GiB, whole 4 KiB pages. IDENTIFIER is ASCII without NUL, at
// most 1023 bytes.
SignatureGeometry signatureGeometry(uint64_t limit, std::string_view identifier);

// The signature blob for code of LIMIT bytes whose page hashes are HASHES (LIMIT / 4096 of them). TEXTSIZE is
// the executable segment's size.
std::string signatureBlob(const std::vector<PageHash> &hashes, uint64_t limit, std::string_view identifier,
                          uint64_t textSize);

// The cache UUID dyld's builder derives: from the SHA-256 of the CodeDirectory made while the header's UUID is
// zero, with the version and variant bits of a version-3 UUID.
std::array<uint8_t, 16> uuidFromDirectory(std::string_view blobWithZeroUuid);

struct SignatureInfo {
  std::string identifier, cdhash; // cdhash: the first 40 hex digits of the CodeDirectory's SHA-256
  uint64_t codeLimit, signatureSize, textSize, pages;
  Span pageDigests; // borrows the checked SHA-256 table from the input span
};
// Reads the signature of a whole cache file back, independently of the writer above; with VERIFYPAGES every
// page is hashed and compared.
SignatureInfo inspectSignature(Span file, bool verifyPages = true);

} // namespace cache
