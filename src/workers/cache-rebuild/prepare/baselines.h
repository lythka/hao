// The source baselines: what Apple's cache holds before anything is changed, decoded in full and written as the
// documents under source-metadata/ that the later phases compare against.
#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include "../worker.h"
#include <optional>

namespace prepare {
using namespace cache;

// Writes selector/class/protocol-canonical.json, protocol-objects.json, objc-baseline.json, swift-baseline.json,
// cached-loader-baseline.json, program-baselines/NNNN.json and program-inventory.json through OUTPUTS, each
// below "source-metadata/". NAMED is the folder the documents say they are in. Independent tables are read on
// up to THREADS threads; the documents do not depend on it.
void sourceMetadata(const Family &family, worker::Outputs &outputs, const std::string &named, unsigned threads);

// ---- The readers, for a phase that takes a table from memory ---------------------------------------------------

// One of the cache's ObjC lookup tables (selectors, classes or protocols), every bucket checked.
struct NameEntry {
  std::string_view name;
  uint64_t address;
  uint32_t firstObject, objectCount; // into ObjcTable::objects
  uint64_t orderMajor, orderMinor;   // duplicate-array position first, then single keys by bucket
};

struct ObjcTable {
  uint64_t address;
  Span data;
  std::vector<NameEntry> entries; // in bucket order
  std::vector<std::pair<uint64_t, uint32_t>> objects; // (object address, header-info index)
  std::vector<uint32_t> order; // entries as the runtime's duplicate array lists them
};
// SELECTORS: the table has names only, no objects.
ObjcTable readObjcTable(const Family &family, uint64_t address, bool selectors);

struct SwiftHead {
  uint32_t capacity, occupied, shift, mask, sentinel, rounded;
  uint64_t byteSize; // of header, check bytes and bucket offsets: the values follow
};

// One Swift hash table of the cache, every bucket and duplicate chain checked. Rows are STRIDE bytes each from
// head.byteSize to END of DATA: (key, key, value) of 8 bytes each, or for a pointer table (key offset, key count,
// value) with the keys at the offset.
struct SwiftTable {
  const char *kind; // "type", "metadata", "foreign" or "pointer"
  uint64_t address;
  bool pointer, foreign;
  uint64_t stride;
  SwiftHead head;
  Span data;           // the table from its start to the end of its values
  uint64_t end;        // of the values
  uint64_t maximumEnd; // of the last pointer key array, at least END
  std::vector<std::pair<uint32_t, uint32_t>> groups; // (offset of the first row, rows) per key, ascending
};
SwiftTable readSwiftTable(const Family &family, uint64_t address, const char *kind);

// A target of a bind in a prebuilt loader.
struct BindTarget {
  enum Kind { ImageOffset, Absolute, FunctionVariant } kind;
  bool app;       // the loader it names is in the program's set, not the cache's
  uint32_t index; // of that loader
  uint64_t value; // the offset in the image, the absolute value, or the variant table's offset
  uint32_t variant;
};

struct LoaderRegion {
  uint64_t vmOffset;
  uint32_t protection;
  bool zeroFill, readOnlyData;
  uint32_t fileOffset, fileSize;
};

struct LoaderValidation {
  uint64_t sliceOffset;
  Span cdhash; // 20 bytes
  bool checkInodeMtime, checkCdhash;
};

struct Loader {
  std::string_view path;
  uint32_t index, offset; // offset in the set
  uint16_t flags, twinIndex, validationOffset;
  uint32_t cpuSubtype, properties, exportsSize, objcInfoOffset;
  uint64_t exportsOffset;
  Span uuid, sectionLocations; // 16 and 344 bytes
  std::vector<uint16_t> dependencies; // loader references; 0x7fff: missing weak
  std::vector<uint8_t> attributes;    // per dependency
  std::vector<LoaderRegion> regions;
  std::vector<BindTarget> binds, overrides;
  std::optional<LoaderValidation> validation;
};

// A prebuilt loader set of 26B131's dyld, every loader checked. Views point into the set's bytes.
struct LoaderSet {
  uint32_t length, version;
  std::vector<Loader> loaders;
  uint32_t objcMaps[3], swiftMaps[3];
  std::vector<std::string_view> missingPaths;
};
// CACHEDCOUNT is the cache's image count; APP says the set is a program's.
LoaderSet readLoaderSet(Span data, uint64_t cachedCount, bool app);

// Runs WORK(i) for i below COUNT on up to THREADS threads; the first failure is thrown after all have ended.
void parallel(size_t count, unsigned threads, const std::function<void(size_t)> &work);

} // namespace prepare
