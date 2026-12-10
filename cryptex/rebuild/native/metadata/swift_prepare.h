// Swift dependency materialization, table generation (swift-table-writer), and witness runtime relocation.
#pragma once
#include "../assemble/assemble.h"
#include "../core/family.h"
#include "swift_catalog.h"
#include <cstdint>
#include <map>
#include <string>
#include <vector>

namespace metadata {

struct SwiftHelpers {
  std::string tableWriterPath, tableWriterSha256;
  std::string relocatePath, relocateSha256;
  std::string runtimeObjPath, runtimeObjSha256;
  std::string witnessTemplatePath, witnessTemplateSha256;
  std::string disasmLibPath, disasmLibSha256;
};

struct SwiftSizing {
  std::map<std::string, uint64_t> sizes; // reservation name -> raw size before align
  std::optional<uint64_t> codeAnchor;
};

struct SwiftPrepareResult {
  std::vector<assemble::Blob> blobs;
  std::vector<assemble::NewPointer> newPointerFields;
  std::vector<assemble::ByteEdit> byteEdits;
  std::vector<assemble::PointerEdit> pointerEdits;
  size_t originalKeys = 0, totalKeys = 0, recordsCount = 0, witnessesCount = 0;
  size_t classRecords = 0, classGlobals = 0, changedInitializers = 0;
  uint64_t guestProviderOffset = 0, guestRegionOffset = 0, guestRegionSize = 0;
};

// Computes Swift slot reservations and runtime code anchor before metadata-layout allocation.
SwiftSizing computeSwiftSizing(const Catalog &cat, const cache::Family &candidate, const SwiftReferences &refs,
                               const SwiftHelpers &helpers, const std::string &scratchDir);

// Normalizes witness initializers, materializes Swift metadata/witness/metatype/pack records, builds pointer tables
// via swift-table-writer, and links/relocates the witness runtime.
SwiftPrepareResult prepareSwift(Catalog &cat, const cache::Family &candidate, const SwiftReferences &refs,
                                const assemble::MetadataLayout &layout, const SwiftHelpers &helpers,
                                const std::string &scratchDir, bool keepArtifacts = false);

} // namespace metadata
