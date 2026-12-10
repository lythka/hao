// Assemble phase: validates metadata reservations, plans v2 slide-chain updates, verifies byte edits, writes the
// fresh metadata subcache (.33) and updated family members, and verifies readback including small method types.
#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include "../core/slide.h"
#include "../core/writer.h"
#include "../emit/emit.h"
#include <cstdint>
#include <map>
#include <string>
#include <vector>

namespace assemble {

namespace json = cache::json;

struct Blob {
  std::string reservation;
  uint64_t address = 0;
  std::string data;
};

struct ByteEdit {
  uint64_t address = 0;
  std::string before, after;
  std::string reason;
};

struct PointerEdit {
  uint64_t address = 0, expected = 0, target = 0;
  bool memberBefore = false, memberAfter = false;
};

struct NewPointer {
  uint64_t address = 0, target = 0;
};

struct LayoutMapping {
  uint64_t address = 0, size = 0, fileOffset = 0;
  uint32_t maximum = 0, initial = 0, flags = 0;
};

struct Slot {
  uint64_t address = 0, reserve = 0;
};

struct MetadataLayout {
  std::string subcacheSuffix;
  uint32_t finalImages = 0, finalSubcaches = 0;
  uint64_t prefixSize = 0, legacyObjcRoot = 0, selectorBase = 0;
  std::vector<LayoutMapping> mappings;
  std::map<std::string, Slot> slots;
  uint64_t headerUsedEnd = 0;
};

struct PagePlan {
  size_t file = 0, mapping = 0;
  uint32_t page = 0;
  uint16_t oldStart = 0, newStart = 0;
  std::vector<ByteEdit> writes;
};

struct AssembleInput {
  std::vector<Blob> blobs;
  std::vector<ByteEdit> byteEdits;
  std::vector<PointerEdit> pointerEdits;
  std::vector<NewPointer> newPointerFields;
  std::string patchTable;
  std::string pathTrie;
  std::vector<std::pair<uint64_t, std::string>> smallMethodLists; // (address, beforeBytes)
};

struct AssembleResult {
  std::string metadataName;
  cache::Written metadataWritten;
  std::map<std::string, cache::Written> signatures;
  std::vector<std::string> changedFiles;
  size_t byteEdits = 0, pointerPages = 0, pointerRequests = 0, newMetadataPointers = 0, blobCount = 0;
  size_t smallMethodListsChecked = 0;
};

// Parses and validates metadata-layout.json against FAMILY and provider-plan.json (metadata.py:validate).
MetadataLayout parseAndValidateLayout(const json::Value &doc, const cache::Family &family, const json::Value &plan);

// File offset of SLOT in the metadata subcache, checking alignment and mapping bounds.
uint64_t slotFileOffset(const MetadataLayout &layout, const std::string &name, uint64_t size, uint64_t alignment = 8);

// Plans combined v2 slide-chain updates across FAMILY's existing slid mappings (assemble.py:pointer_pages).
std::vector<PagePlan> planPointerPages(const cache::Family &family, const std::vector<cache::FamilySlide> &slides,
                                       const std::vector<PointerEdit> &edits);

// Coalesces identical byte edits, refuses conflicts/overlaps, and checks every BEFORE byte against FAMILY.
std::vector<ByteEdit> checkByteEdits(const cache::Family &family, std::vector<ByteEdit> edits);

// Verifies every rewritten provider small method list's types string matches BEFORE under 27's libobjc decoding.
void checkSmallMethodTypes(const cache::Family &candidate, uint64_t selectorBase, uint64_t address,
                           cache::Span before);

// Builds and signs the fresh metadata subcache (.33) directly to META_PATH without materializing zero reservations.
cache::Written writeMetadataSubcache(const std::string &metaPath, const cache::Family &family,
                                     const MetadataLayout &layout, const std::vector<Blob> &blobs,
                                     const std::vector<NewPointer> &fields, unsigned threads,
                                     const std::vector<emit::Record> *overrideRecords = nullptr);

// Assembles structural FAMILY + IN into fresh OUT_DIR and runs all readback checks.
AssembleResult assembleFamily(const cache::Family &family, const json::Value &plan, const MetadataLayout &layout,
                              const AssembleInput &in, const std::string &outDir, unsigned threads);

} // namespace assemble
