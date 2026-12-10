// Input files: opened once, mapped read-only from the file (the kernel can drop and reload every page, so a
// mapping costs address space and no memory of ours), with their identity kept for a later check.
#pragma once
#include "check.h"
#include <CommonCrypto/CommonDigest.h>
#include <array>
#include <functional>
#include <memory>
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

// One optional scope per worker process. Operations join all their threads before the scope ends.
class RunInputs {
public:
  // Successful ordinary whole-file hashes; freshHashes/freshBytes are the independent-readback subset.
  struct Stats {
    uint64_t opens = 0, openHits = 0, wholeHashes = 0, wholeBytes = 0, hashHits = 0, freshHashes = 0, freshBytes = 0;
    uint64_t sourceHashes = 0, sourceBytes = 0, sourceHashHits = 0;
    uint64_t programOpens = 0, programFirstOpens = 0, programOpenHits = 0;
  };
  Stats stats() const;

private:
  struct Store;
  std::shared_ptr<Stats> counts;
  std::unique_ptr<Store> store;
  friend class InputFile;

public:
  explicit RunInputs(size_t retainedFiles = 96, uint64_t retainedBytes = 8ull << 30, size_t retainedPrograms = 4096);
  ~RunInputs();
  RunInputs(const RunInputs &) = delete;
  RunInputs &operator=(const RunInputs &) = delete;
};

enum class InputUse { ordinary, programView, fresh };

// A pinned open file. Each handle checks the path and its open descriptor, including when sharing a mapping or digest.
class InputFile {
  struct State;
  std::shared_ptr<State> state;
  bool reusable = false, noSymlinks, independent;
  std::shared_ptr<RunInputs::Stats> counts;
  void countHash(bool known) const;
  friend class RunInputs;
  friend class MappedFile;
  Span map() const;

public:
  const std::string path;
  // A fresh handle is required for an independent verification of a finished output.
  explicit InputFile(const std::string &path, bool noFollow = false, InputUse use = InputUse::ordinary);
  // Keep an original cache member across transient work. Its accepted identity must then remain unchanged.
  void retainSource() const;
  // Recorded by the source audit after every signature page, the complete pinned digest and the file identity agree.
  void recordPageAudit(const std::string &expected) const;
  bool pagesVerified() const;
  int descriptor() const;
  uint64_t size() const;
  void unchanged() const;
  // The audit still visits every input byte and validates its pages. On a miss it also feeds those bytes, in order,
  // to WHOLE; on a hit WHOLE is null and the file's identity is still checked before and after the audit.
  std::string audit(const std::function<void(Sha256 *whole)> &check) const;
  using Progress = std::function<void(uint64_t)>;
  // One sequential input read computes both digests on a miss. A previously pinned whole file only needs the slice.
  std::pair<std::string, std::string> hashes(uint64_t offset, uint64_t length, const Progress &progress) const;
  std::string sha256(const Progress &progress = {}) const { return hashes(0, 0, progress).first; }
};

class MappedFile {
  InputFile input;
  Span contents;

public:
  const std::string &path;
  // Refuses "source-open", "source-not-a-file", "source-empty" or "source-map"; the detail is the path.
  explicit MappedFile(const std::string &path);
  MappedFile(const MappedFile &) = delete;
  MappedFile &operator=(const MappedFile &) = delete;
  Span bytes() const { return contents; }
  uint64_t size() const { return contents.size; }
  void unchanged() const { input.unchanged(); }
  void retainSource() const { input.retainSource(); }
  bool pagesVerified() const { return input.pagesVerified(); }
  std::string sha256(const std::function<void(uint64_t)> &progress = {}) const { return input.sha256(progress); }
  // Tells the kernel the range will not be needed soon. Never needed for correctness.
  void release(uint64_t offset, uint64_t size) const;
};

// Reads a whole small file (a JSON document); refuses "source-open" or "source-too-large" above LIMIT.
std::string readFile(const std::string &path, uint64_t limit = 1ull << 30);

} // namespace cache
