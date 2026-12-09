// Swift conformance table regeneration: scans __TEXT,__swift5_proto across a family,
// runs the pinned Apple swift-conformance-writer, verifies each table, and produces
// the exact overlays (file index, file offset, padded bytes) for the cache family.
#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include <array>
#include <cstdint>
#include <map>
#include <string>
#include <vector>

namespace conformance {

struct Overlay {
  size_t file = 0;
  uint64_t offset = 0;
  std::string bytes;
};

struct TableSummary {
  std::string kind, sha256;
  uint64_t address = 0, originalBytes = 0, bytes = 0, keys = 0, values = 0, missesChecked = 0;
  uint64_t added = 0, removed = 0;
};

struct Result {
  std::vector<Overlay> overlays;
  std::array<TableSummary, 3> tables;
  std::map<std::string, uint64_t> scanStats;
};

// Scans FAMILY, writes temporary SWC1 inputs under SCRATCHDIR, invokes WRITERPATH
// (verified against WRITERSHA256 if non-empty), validates every row against the input,
// and returns the replacement overlays (zero-padded to each table's original extent).
Result rebuild(const cache::Family &family, const std::string &writerPath, const std::string &writerSha256,
               const std::string &scratchDir, unsigned threads);

} // namespace conformance
