// A cache family (the main file and its subcaches) opened once and read by address.
#pragma once
#include "files.h"
#include <map>
#include <memory>
#include <optional>
#include <string>
#include <vector>

namespace cache {

struct Mapping {
  uint64_t address, size, offset;
  uint32_t maximum, initial;
};

// One slide-info record of a file: the mapping it describes and where its block lies in the file (size 0: none).
struct SlideRecord {
  uint64_t offset, size, flags;
};

// One file of a family. Opening checks the header, the two mapping tables against each other, that mappings are
// page-aligned, contiguous in the file from offset 0 and end where the signature begins, and that the signature
// ends the file. Header sizes 552 (macOS 26) and 568 (macOS 27) are known; anything else is refused.
class CacheFile {
public:
  MappedFile file;
  uint32_t headerSize = 0; // also the file offset of the mapping table
  std::vector<Mapping> mappings;
  std::vector<SlideRecord> slides; // one per mapping
  uint64_t signatureOffset = 0, signatureSize = 0;
  uint32_t slideTableOffset = 0;

  explicit CacheFile(const std::string &path);
  Span bytes() const { return file.bytes(); }
  std::string name() const; // the last path component
  // The file offset of ADDRESS..ADDRESS+SIZE when one mapping holds all of it.
  std::optional<uint64_t> offsetOf(uint64_t address, uint64_t size = 1) const;
};

struct ImageEntry {
  std::string path;
  uint64_t address; // of its Mach-O header
};

struct Location {
  size_t file;     // index into Family::files
  uint64_t offset; // in that file
};

// What a caller knows about the family before opening it (a capture manifest's counts).
struct Contract {
  uint32_t images, subcaches;
};

class Family {
public:
  std::vector<std::unique_ptr<CacheFile>> files; // main first, then subcaches in table order
  std::vector<ImageEntry> images;                 // in image-array order: the index is the image index
  uint64_t base = 0;                              // the main file's first mapping address

  // Opens PATH and PATH.01 ... as the main header's subcache table names them. Checks each subcache's UUID and
  // address against the table, that no two mappings of the family overlap, and every image path (absolute, unique).
  // With a contract the counts must equal it, suffix padding must be zero and every image header must begin with
  // the 64-bit Mach-O magic (Python's CandidateFamily). Without, the header's counts are taken within the limits
  // of an Apple family: 1..64 subcaches, fewer than 65,536 images (Python's CacheFamily).
  explicit Family(const std::string &path, std::optional<Contract> contract = {});
  // In-memory structural view: explicit member files (main first) and final image list, checking mapping non-overlap
  // and image path uniqueness without rewriting unchanged subcaches to disk.
  Family(std::vector<std::unique_ptr<CacheFile>> members, std::vector<ImageEntry> imageList);

  const CacheFile &main() const { return *files[0]; }
  // Refuses "unmapped-cache-address" unless one mapping of one file holds the whole range.
  Location locate(uint64_t address, uint64_t size = 1) const;
  Span read(uint64_t address, uint64_t size) const;
  // A NUL-ended name of at most LIMIT bytes at ADDRESS, inside one mapping.
  std::string_view cstringAt(uint64_t address, uint64_t limit = 65536) const;
  // The index of the image whose header is at ADDRESS.
  std::optional<uint32_t> imageAt(uint64_t address) const;
  // The path trie of the main header (every path and alias to its image index), decoded and checked against the
  // image array. Built on first use; not safe to call first from two threads.
  const std::map<std::string, uint32_t, std::less<>> &aliases() const;
  Span pathTrie() const;
  // Checks that no file changed since it was opened.
  void unchanged() const;

private:
  std::map<uint64_t, uint32_t> byAddress;
  struct Extent {
    uint64_t address, size, offset;
    size_t file;
  };
  std::vector<Extent> extents; // every mapping, sorted by address
  mutable std::optional<std::map<std::string, uint32_t, std::less<>>> aliasMap;
};

// The cache header's dylib path trie: {path: image index}. Refuses cycles, depth over 512, more than a million
// nodes, names over 4096 bytes, a terminal that is not one index below IMAGECOUNT, and ambiguous edges.
std::map<std::string, uint32_t, std::less<>> readPathTrie(Span data, uint32_t imageCount);

} // namespace cache
