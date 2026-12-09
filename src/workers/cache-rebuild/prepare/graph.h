// The final image graph: the cache's images with the providers in place of the ones they replace, and symbol
// lookup through it as dyld's cache builder does it (static: nothing is loaded or run).
#pragma once
#include "../core/family.h"
#include "../core/json.h"
#include "../core/macho.h"
#include <map>
#include <set>

namespace prepare {
using namespace cache;

// Builds a JSON object from pairs: a Python dict literal.
inline json::Value O(std::initializer_list<std::pair<const char *, json::Value>> rows) {
  json::Object o;
  for (auto &row : rows)
    o.set(row.first, row.second);
  return o;
}

class Graph {
public:
  // PROVIDERS in the order of the provider list: {canonical path, image}. The images must outlive the graph.
  Graph(const Family &family, std::vector<std::pair<std::string, const Image *>> providers);
  // A lookup that starts in the image PATH: the result document Python's FinalGraph.resolve gives.
  json::Value resolve(const std::string &path, const std::string &symbol) { return resolve(path, symbol, {}, false); }
  // An import row of IMAGE, classified: resolved, weak_null, missing_strong, missing_required_input, or
  // unsupported_process_lookup.
  json::Value resolveImport(const Image &image, const Import &row);

private:
  using Key = std::pair<std::string, std::string>;
  const Family &family;
  std::vector<std::pair<std::string, const Image *>> order;
  std::map<std::string, const Image *, std::less<>> providers;
  std::map<std::string, Image> cached;
  std::map<uint32_t, Span> tries;
  std::map<std::string, std::set<std::string>> reachableCache;

  const Image *image(const std::string &path, std::string &canonical);
  json::Value resolve(const std::string &path, const std::string &symbol, std::vector<Key> ancestors, bool shallow);
  json::Value resolveFlat(const std::string &symbol);
  json::Value resolveWeak(const std::string &importer, const std::string &symbol);
  const std::set<std::string> &reachable(const std::string &root);
};

} // namespace prepare
