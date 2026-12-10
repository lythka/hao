// A library from the System that is folded into the cache (a provider), read without mapping or running it:
// its segments, sections, commands, every pointer that needs a fixup, its split-segment information and its
// interpose tuples. Anything outside the shapes named here is refused.
#pragma once
#include "macho.h"
#include <map>
#include <set>

namespace cache {

struct Binding {
  std::string symbol, provider;
  int64_t addend = 0;
  bool weakImport = false;
  bool operator==(const Binding &o) const {
    return symbol == o.symbol && provider == o.provider && addend == o.addend && weakImport == o.weakImport;
  }
};

// The fixups of a thin x86_64 image on disk, by the address of the pointer: binds (classic bind and lazy streams,
// weak coalescing, or chained fixups) and the rebases chained fixups carry.
class DiskReader {
public:
  Span data;
  Image image;
  std::vector<SegmentRange> segments;
  std::vector<SectionRef> sections;
  uint64_t base = 0;
  std::map<uint64_t, Binding> binds;
  std::map<uint64_t, uint64_t> rebases;
  std::set<uint64_t> weakBindFields;

  DiskReader(Span slice, const std::optional<std::string> &bundlePath = {});
  // File bytes of an address range inside one segment's file-backed part.
  Span read(uint64_t address, uint64_t size) const;
  uint64_t number(uint64_t address) const { return read(address, 8).u64(0); }
  // The pointer at ADDRESS as the loader would leave it: a bind to the image's own plain export, a rebase, or
  // the stored word. A bind to another image is refused.
  uint64_t ptr(uint64_t address) const;

private:
  void bindStream(Span stream);
  void chained(Span payload);
  void weakStream(Span stream);
};

struct Segment {
  uint32_t index;
  std::string name;
  uint64_t commandOffset, address, size, fileOffset, fileSize;
  uint32_t maximum, initial;
};

struct Section {
  uint32_t index;   // from 1, over the whole image, as nlist n_sect counts
  uint32_t segment; // index of its segment
  std::string name;
  uint64_t address, size;
  uint32_t offset, flags, alignment;
  uint64_t commandOffset;
};

struct CommandRef {
  uint32_t command;
  uint64_t offset, size;
};

struct LinkeditPayload {
  std::string kind; // "rebase", "bind", "weak_bind", "lazy_bind", "exports", "nlist_64", "strings", ... or hex(cmd)
  uint64_t offset, size;
};

struct SplitEntry {
  uint32_t kind;
  uint64_t field;
  uint32_t width;
  // Version 2 only:
  uint32_t sourceSegment = 0, targetSegment = 0;
  uint64_t target = 0;
};

struct Split {
  std::string format = "absent"; // "absent", "v1" or "v2"
  std::vector<SplitEntry> entries;
};

struct InterposeTuple {
  uint64_t field, replacement; // source addresses
  Binding original;
};

class Provider {
public:
  std::string key, canonical;
  uint64_t containerOffset = 0; // of the x86_64 slice in the file
  Span data;                    // the slice
  DiskReader reader;
  Image image;
  std::vector<Import> importRows;
  ImportInfo importInfo;
  std::vector<Section> sections;
  std::vector<Segment> segments;
  std::vector<CommandRef> commands;
  std::vector<LinkeditPayload> linkedit;
  uint64_t base = 0;
  Split split;
  std::map<uint64_t, uint64_t> rebases; // chained and classic, without those a bind supersedes
  std::vector<InterposeTuple> interpose;
  std::vector<uint64_t> fixupFields; // sorted: every rebase and bind outside the interpose tuples

  // FILE is the whole file and must outlive the provider. CANONICAL is the install path it takes in the cache.
  Provider(std::string key, Span file, std::string canonical);
  // The one segment that holds ADDRESS..ADDRESS+SIZE.
  const Segment &segment(uint64_t address, uint64_t size = 1) const;
  // Its offset in the slice; the range must have file bytes.
  uint64_t fileOffset(uint64_t address, uint64_t size = 1) const;

private:
  Provider(std::string key, Span file, std::string canonical, Slice slice);
};

inline bool isZerofill(uint32_t flags) { return (flags & 255) == 1 || (flags & 255) == 12 || (flags & 255) == 18; }
// S_INTERPOSING, or __interpose in a __DATA* segment.
bool isInterpose(const Section &section, std::string_view segmentName);

} // namespace cache
