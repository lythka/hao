// Patch-tables and path-trie phase: builds final path-trie.bin, transforms PatchTableV4 for replaced/added providers
// and interpositions, and produces checked pointer edits.
#pragma once
#include "../assemble/assemble.h"
#include "../core/family.h"
#include "../core/json.h"
#include "../core/macho.h"
#include <cstdint>
#include <string>
#include <utility>
#include <vector>

namespace patch {

namespace json = cache::json;

struct PatchResult {
  std::string pathTrie;
  std::string patchTable;
  std::vector<assemble::PointerEdit> pointerEdits;
  size_t missingCount = 0;
  size_t migratedLocations = 0;
  size_t retiredClientLocations = 0;
  size_t newLocations = 0;
  size_t ownCallsThrough = 0;
  size_t classObjects = 0, cfobj2Objects = 0;
};

// Builds path-trie.bin, patch-table.bin, and pointer edits from SOURCE (original cache), CANDIDATE (structural cache),
// PLAN (provider-plan.json), LAYOUT (metadata-layout.json), and PROVIDERS (canonical path -> parsed cache::Image).
PatchResult buildPatchTables(const cache::Family &source, const cache::Family &candidate, const json::Value &plan,
                             const assemble::MetadataLayout &layout,
                             const std::vector<std::pair<std::string, const cache::Image *>> &providers);

} // namespace patch
