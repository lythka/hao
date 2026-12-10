// The provider plan: where each provider goes in the shared region, what its cache file looks like, and where
// every one of its pointers finally points. This decides; it writes no cache byte.
#pragma once
#include "../core/provider.h"
#include "graph.h"
#include <map>
#include <memory>
#include <optional>

namespace prepare {

struct ProviderInput {
  std::string key;
  std::unique_ptr<Provider> image;
  json::Value prepared; // {path, size, sha256} of the file the emitter reads
};

// What only the document needs.
struct PlanInputs {
  std::string providerManifestPath, providerManifestSha256;
  json::Value normalization; // {key: record} of the providers whose install name was rewritten
  json::Value verified;      // {path: pin} of every source file
};

// ---- The plan as data: what the next phase takes from memory ------------------------------------------------

using Wide = __int128; // sums of addresses and slides before they are checked to fit

// The slide block of one mapping.
struct SlidePlan {
  std::vector<uint16_t> starts; // per page: the first chain member's offset / 4, or 0x4000 for none
  uint64_t fields, size, fileOffset = 0;
};

struct MappingPlan {
  uint32_t sourceSegment;
  Wide relativeAddress; // from the provider's Mach-O header
  uint64_t size, fileOffset;
  uint32_t maximum, initial, flags;
  std::optional<SlidePlan> slide;
  uint64_t address = 0; // once placed
};

// The layout of a provider's cache file.
struct Geometry {
  uint64_t prefix, headerSize, tableEnd, slideOffset, slideBytes, tail, codeLimit, signatureSize;
  uint64_t imageCount, imagesOffset, imageTextOffset, stringPoolOffset, poolEnd;
  std::vector<uint64_t> pathOffsets;
  std::vector<MappingPlan> mappings;
  std::vector<uint64_t> newFileOffsets; // per segment
  std::string identifier;
};

struct Occupied {
  uint64_t lo, hi;
  std::string name;
};

struct Placement {
  Wide slide; // one for every segment; fits 64 signed bits
  uint64_t header, cacheHeader, attempts;
};

// Where a bound pointer finally points.
struct BoundTarget {
  const Binding *binding;
  json::Value resolution; // the lookup's record, for the document
  std::string provider;   // the image that defines the symbol
  uint64_t target;
  bool resolver;
  enum Interpose { Plain, OwnCallThrough, Retargeted } interpose;
};

struct Fixup {
  uint64_t sourceFileOffset, fileOffset, address;
  uint32_t mapping;
  bool bind;
  uint64_t sourceTarget = 0, target = 0; // target: final, for rebases and binds alike
  const Binding *binding = nullptr;      // bind
  size_t boundTarget = 0;                // bind: index into PlannedProvider::targets
};

// One interpose tuple as cache patches: uses of ORIGINAL are to hold REPLACEMENT.
struct Hook {
  std::string interposer, interposerKey, symbol, originalProvider;
  bool originalInProvider;
  uint64_t originalImageIndex, original, replacement, tupleField;
  int64_t importOrdinal;
  const InterposeTuple *tuple;
  uint64_t ownCallsThrough = 0, providerUses = 0;
};

struct PlannedProvider {
  const ProviderInput *input = nullptr;
  uint32_t imageIndex = 0;
  bool replaces = false;       // takes the index of a cache image
  uint64_t originalHeader = 0; // of that image
  std::string suffix;          // of its cache file: ".07"
  Geometry geometry;
  Placement placement{};
  std::vector<Fixup> fixups;        // ascending by address
  std::vector<BoundTarget> targets; // distinct bind targets in order of first use
  std::vector<size_t> hooks;        // its interpose tuples, as indexes into Plan::hooks
};

struct Reservation {
  std::string name;
  uint64_t address, size;
};

struct Region {
  uint64_t start, size, maxSlide, end, scratchEnd;
  std::vector<Occupied> occupied; // the family's mappings, the reservations, then each placed provider
  std::vector<Reservation> reservations;
};

struct MainLayout {
  uint64_t finalImageCount, capacity, imagesFileOffset, textFileOffset, arraysEnd;
  uint64_t subcacheCount, subcacheTableOffset, subcacheTableSize, extensionEnd;
};

struct Plan {
  const Family *family = nullptr;
  Region region{};
  std::string identifier; // the signing identifier of the family
  std::vector<std::string> finalPaths; // by final image index
  std::vector<PlannedProvider> providers;
  std::vector<Hook> hooks; // in the order found
  std::map<std::pair<std::string, std::string>, size_t> hookIndex; // (original provider, symbol)
  std::map<std::string, uint64_t> bindCounts; // binds per defining image
  uint64_t bindUses = 0;
  MainLayout main{};
};

// {"schema": 1, "imports": [...]}: every import of every provider, resolved; an unresolved one is refused.
json::Value importClosure(const Family &family, const std::vector<ProviderInput> &providers);
// The plan, in five steps: the region, which image each provider becomes, the layout and place of each, the
// interposers, every bind, and the room in the main file. FAMILY and PROVIDERS must outlive it.
Plan producerPlan(const Family &family, std::vector<ProviderInput> &providers);
// provider-plan.json without "source_manifest": the plan as Python writes it, for comparing.
json::Value planDocument(const Plan &plan, const PlanInputs &inputs);

// An install name rewritten inside verified header padding (the signature command goes; no payload moves).
// Returns the new file bytes and the record of what changed.
std::pair<std::string, json::Value> normalizeGraphics(Span data, const std::string &sha256, const std::string &expectedName,
                                                      const std::string &canonicalPath);

} // namespace prepare
