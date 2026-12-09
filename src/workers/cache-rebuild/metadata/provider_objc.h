// Metadata preparation phase: provider ObjC inventory, metadata-layout allocation, canonical name pools,
// provider ObjC byte/pointer/blob recipe, and integrated Swift catalog/runtime preparation.
#pragma once
#include "../assemble/assemble.h"
#include "../core/family.h"
#include "../core/json.h"
#include "../core/provider.h"
#include "../tables/global_objc.h"
#include "swift_prepare.h"
#include <cstdint>
#include <map>
#include <string>
#include <vector>

namespace metadata {

namespace json = cache::json;

struct MetadataResult {
  assemble::MetadataLayout layout;
  json::Value layoutDoc; // exact metadata-layout.json document (for seams / reports)
  std::vector<assemble::Blob> namePoolBlobs; // selector_names, class_names, protocol_names
  std::vector<assemble::Blob> providerBlobs;
  std::vector<assemble::ByteEdit> providerByteEdits;
  std::vector<assemble::PointerEdit> providerPointerEdits;
  std::vector<assemble::NewPointer> providerNewPointers;
  std::vector<std::pair<uint64_t, std::string>> smallMethodLists; // (address, beforeBytes)
  tables::TablesInput tablesInput;
  std::optional<SwiftPrepareResult> swift;
};

// Runs the complete metadata phase directly in memory (no 313 MB objc-baseline.json or 348 MB swift/recipe.json).
// If SWIFT_CATALOG_PATH is non-empty, decodes the binary HAOSWCAT catalog and runs Swift + witness runtime prep.
MetadataResult prepareMetadata(const cache::Family &source, const cache::Family &candidate, const json::Value &plan,
                               const json::Value &transfer, const std::vector<const cache::Provider *> &providers,
                               uint64_t atlasSize, const std::string &swiftCatalogPath,
                               const std::string &swiftCatalogSha256, const SwiftHelpers &swiftHelpers,
                               const std::string &scratchDir, bool keepArtifacts = false);

} // namespace metadata
