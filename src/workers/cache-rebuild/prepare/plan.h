// The provider plan: where each provider goes in the shared region, what its cache file looks like, and where
// every one of its pointers finally points. This decides; it writes no cache byte.
#pragma once
#include "../core/provider.h"
#include "graph.h"
#include <memory>

namespace prepare {

struct ProviderInput {
  std::string key;
  std::unique_ptr<Provider> image;
  json::Value prepared; // {path, size, sha256} of the file the emitter reads
};

struct PlanInputs {
  const Family &family;
  std::vector<ProviderInput> &providers; // in the order of the provider list
  std::string providerManifestPath, providerManifestSha256;
  json::Value normalization; // {key: record} of the providers whose install name was rewritten
  json::Value verified;      // {path: pin} of every source file
};

// {"schema": 1, "imports": [...]}: every import of every provider, resolved; an unresolved one is refused.
json::Value importClosure(const Family &family, const std::vector<ProviderInput> &providers);
// The plan document (provider-plan.json without "source_manifest").
json::Value producerPlan(const PlanInputs &inputs);

// An install name rewritten inside verified header padding (the signature command goes; no payload moves).
// Returns the new file bytes and the record of what changed.
std::pair<std::string, json::Value> normalizeGraphics(Span data, const std::string &sha256, const std::string &expectedName,
                                                      const std::string &canonicalPath);

} // namespace prepare
