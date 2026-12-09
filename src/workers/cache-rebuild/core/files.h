// Input files: opened once, mapped read-only from the file (the kernel can drop and reload every page, so a
// mapping costs address space and no memory of ours), with their identity kept for a later check.
#pragma once
#include "check.h"
#include <CommonCrypto/CommonDigest.h>
#include <array>
#include <string>
#include <sys/stat.h>
#include <vector>

namespace cache {

class Sha256 {
  CC_SHA256_CTX state;

public:
  Sha256() { CC_SHA256_Init(&state); }
  void update(const void *data, size_t size); // in pieces of at most 1 MiB
  void update(Span s) { update(s.data, s.size); }
  std::array<uint8_t, 32> digest(); // once
  std::string hex() {
    auto d = digest();
    return hexBytes(d.data(), d.size());
  }
  static std::array<uint8_t, 32> of(Span s) {
    Sha256 h;
    h.update(s);
    return h.digest();
  }
  static std::string hexOf(Span s) {
    Sha256 h;
    h.update(s);
    return h.hex();
  }
};

class MappedFile {
  int fd = -1;
  const uint8_t *base = nullptr;
  uint64_t length = 0;
  struct stat initial {};

public:
  std::string path;
  // Refuses "source-open", "source-not-a-file", "source-empty" or "source-map"; the detail is the path.
  explicit MappedFile(const std::string &path);
  ~MappedFile();
  MappedFile(const MappedFile &) = delete;
  MappedFile &operator=(const MappedFile &) = delete;
  Span bytes() const { return {base, length}; }
  uint64_t size() const { return length; }
  // Refuses "source-changed" when the open file or the path no longer names what was opened (device, inode, size,
  // modification and change time), as the Python pin does around every read.
  void unchanged() const;
  // Tells the kernel the range will not be needed soon. Never needed for correctness.
  void release(uint64_t offset, uint64_t size) const;
};

// Reads a whole small file (a JSON document); refuses "source-open" or "source-too-large" above LIMIT.
std::string readFile(const std::string &path, uint64_t limit = 1ull << 30);

} // namespace cache
