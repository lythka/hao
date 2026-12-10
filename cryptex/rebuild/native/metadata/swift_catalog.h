// Binary HAOSWCAT Swift metadata catalog decoder, generic class layout checks, and witness initializer normalization.
#pragma once
#include "../core/family.h"
#include "../core/slide.h"
#include <cstdint>
#include <deque>
#include <functional>
#include <map>
#include <optional>
#include <set>
#include <string>
#include <unordered_map>
#include <vector>

namespace metadata {

// Compact reference inside a Swift catalog key or pointer slot (no per-ref heap strings).
struct CatalogRef {
  enum Kind : uint8_t { Section, Owned, Local, Scalar, Count } kind = Scalar;
  bool executable = false;
  bool hasAddend = false;
  uint32_t s0 = UINT32_MAX; // Section: image, Owned: owned id
  uint32_t s1 = UINT32_MAX; // Section: segment
  uint32_t s2 = UINT32_MAX; // Section: section
  uint32_t s3 = UINT32_MAX; // Section: image_uuid
  int64_t val = 0;          // Section: offset, Owned: addend, Local: local, Scalar: scalar, Count: count

  bool operator==(const CatalogRef &o) const {
    return kind == o.kind && executable == o.executable && hasAddend == o.hasAddend && s0 == o.s0 && s1 == o.s1 &&
           s2 == o.s2 && s3 == o.s3 && val == o.val;
  }
  bool operator!=(const CatalogRef &o) const { return !(*this == o); }
};

struct CatalogPointer {
  uint32_t offset = 0;
  CatalogRef ref;
};

struct CatalogRecord {
  uint32_t id = UINT32_MAX;
  uint32_t name = UINT32_MAX;
  uint32_t owner = UINT32_MAX;
  uint32_t recordKind = UINT32_MAX;
  int32_t typeArguments = -1;
  uint32_t metadataOffset = 0;
  std::string data; // raw bytes (never hex-expanded)
  std::vector<CatalogRef> key;
  std::vector<CatalogPointer> pointers;

  uint32_t effectiveId() const { return id != UINT32_MAX ? id : name; }
};

struct Catalog {
  uint32_t schema = 0;
  std::string kind;
  std::string sourceCacheUuid;
  std::deque<std::string> strings;
  std::unordered_map<std::string_view, uint32_t> stringIndex;
  std::vector<CatalogRecord> records;
  std::vector<CatalogRecord> witnesses;

  uint32_t intern(std::string_view s);
  std::string_view str(uint32_t idx) const { return idx < strings.size() ? std::string_view(strings[idx]) : ""; }
};

// Fast section/UUID reference resolver and slide-aware cache pointer reader (swift_metadata.References).
class SwiftReferences {
public:
  const cache::Family &family;
  uint64_t base = 0;
  struct SectionInfo {
    uint64_t lo, hi;
    std::string image, segment, section, uuid;
    uint32_t protection;
  };
  struct SegInfo {
    uint64_t lo, hi;
    std::string name;
  };

  explicit SwiftReferences(const cache::Family &family);
  uint64_t decode(const Catalog &cat, const CatalogRef &ref) const;
  CatalogRef encode(Catalog &cat, uint64_t address, bool executable = false) const;
  uint64_t ptr(uint64_t address) const;
  std::optional<std::string> segment(uint64_t address) const;
  bool isImageBacked(uint64_t address) const;

private:
  std::vector<SectionInfo> ranges;
  std::map<std::tuple<std::string, std::string, std::string>, size_t> byIdentity;
  std::vector<SegInfo> segments;
  std::vector<cache::FamilySlide> slides;
  struct SlideRange {
    uint64_t lo, hi;
    size_t idx;
  };
  std::vector<SlideRange> slideRanges;
};

struct ClassLayout {
  uint64_t descriptor = 0, pattern = 0;
  uint32_t flags = 0, negative = 0, positive = 0, immediate = 0, fields = 0, fieldOffset = 0;
  uint32_t arguments = 0, typeArguments = 0, keys = 0, initialization = 0;
  uint16_t extra = 0, ro = 0, metaclass = 0, metaRo = 0;
};

bool isConstructorKind(std::string_view kind);

// Decodes a HAOSWCAT v1 binary Swift catalog directly into compact C++ structs.
Catalog decodeSwiftCatalog(cache::Span blob);

// Checks that no record embeds a generic-class record other than via its two allowed superclass edges.
void checkClassEdgeViolations(const Catalog &cat);

// Reads a generic class descriptor and its metadata pattern (swift_class.class_layout).
ClassLayout readClassLayout(const cache::Family &family, uint64_t descriptor);

// Returns [(fieldIdx, globalAddress)] for field offset globals named by the pattern RO ivar list.
std::vector<std::pair<uint32_t, uint64_t>> fieldOffsetGlobals(const cache::Family &family, const SwiftReferences &refs,
                                                              const ClassLayout &layout);

// Returns [(globalAddress, offsetValue)] that class registration must write; refuses non-writable globals.
std::vector<std::pair<uint64_t, uint64_t>> fieldOffsetWrites(const cache::Family &family, const SwiftReferences &refs,
                                                             const ClassLayout &layout,
                                                             const std::vector<uint64_t> &offsets);

// Restores symbolic associated-witness initializers on catalog.witnesses in place (witness_initializers.normalize).
size_t normalizeWitnessInitializers(Catalog &cat, const cache::Family &family, const SwiftReferences &refs);

} // namespace metadata
