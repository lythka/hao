// Global ObjC tables, bootstrap header-info, Swift owner-index remaps, and root edits.
#pragma once
#include "../assemble/assemble.h"
#include "../core/family.h"
#include "../core/json.h"
#include <cstdint>
#include <map>
#include <string>
#include <vector>

namespace tables {

namespace json = cache::json;

struct TableInputSelector {
  std::string name;
  uint64_t address = 0;
};

struct TableInputObject {
  std::string name;
  uint64_t nameAddress = 0, address = 0;
  std::string image;
};

struct TableInputImageInfo {
  std::string image;
  std::string bytes; // 8 bytes
};

struct TablesInput {
  std::vector<std::string> replacedImages;
  std::vector<TableInputSelector> selectors;
  std::vector<TableInputObject> classes;
  std::vector<TableInputObject> protocols;
  std::vector<TableInputImageInfo> imageInfo;
};

struct GlobalObjCResult {
  std::vector<std::string> finalOrder;
  std::vector<assemble::Blob> blobs;         // selector, class, protocol, ro, rw, imageinfo
  std::vector<assemble::ByteEdit> byteEdits; // swift remaps (4), root edits (2), relative-list index edits
  size_t templateClassCount = 0;
  size_t relativeListsCount = 0;
  size_t relativeEntriesCount = 0;
  size_t relativeEditsCount = 0;
  uint64_t descriptorCount = 0, descriptorOccupied = 0;
};

// Parses provider-objc/tables-input.json into compact C++ structs.
TablesInput parseTablesInput(const json::Value &doc);

// Builds all global ObjC tables, bootstrap header-info blobs, Swift owner-index remaps, relative-list edits, and
// optimization-root edits. Uses SCRATCH_DIR for objc-writer inputs/outputs (keeping them if KEEP_ARTIFACTS is true).
GlobalObjCResult buildGlobalObjC(const cache::Family &source, const cache::Family &candidate,
                                 const TablesInput &input, const assemble::MetadataLayout &layout,
                                 const std::string &objcWriterPath, const std::string &objcWriterSha256,
                                 const std::string &scratchDir, bool keepArtifacts = false);

// Verifies global ObjC blobs and edits are mutually disjoint and disjoint from provider edits/blobs.
void checkDisjointFromProvider(const GlobalObjCResult &globalRes, const std::vector<assemble::Blob> &providerBlobs,
                               const std::vector<assemble::ByteEdit> &providerByteEdits,
                               const std::vector<assemble::PointerEdit> &providerPointerEdits);

} // namespace tables
