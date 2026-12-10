#include "graph.h"
#include <algorithm>

namespace prepare {

Graph::Graph(const Family &f, std::vector<std::pair<std::string, const Image *>> list) : family(f), order(std::move(list)) {
  for (auto &[path, image] : order)
    providers.emplace(path, image);
  family.aliases(); // checks the image array against the path trie
}

const Image *Graph::image(const std::string &path, std::string &canonical) {
  auto provider = providers.find(path);
  if (provider != providers.end()) {
    canonical = path;
    return provider->second;
  }
  auto alias = family.aliases().find(path);
  if (alias == family.aliases().end())
    return nullptr;
  canonical = family.images[alias->second].path;
  provider = providers.find(canonical);
  if (provider != providers.end())
    return provider->second;
  auto it = cached.find(canonical);
  if (it == cached.end()) {
    uint32_t index = family.aliases().at(canonical);
    it = cached.emplace(canonical, readCachedImage(family, family.images[index].address)).first;
  }
  return &it->second;
}

static bool is(const json::Value &result, const char *status) { return result.at("status").str() == status; }

static json::Value with(json::Value base, std::initializer_list<std::pair<const char *, json::Value>> more) {
  for (auto &row : more)
    base.dict().set(row.first, row.second);
  return base;
}

json::Value Graph::resolve(const std::string &path, const std::string &symbol, std::vector<Key> ancestors, bool shallow) {
  std::string canonical;
  const Image *found = image(path, canonical);
  if (!found)
    return O({{"status", "missing_input"}, {"path", path}, {"symbol", symbol}});
  Key key{canonical, symbol};
  require(std::find(ancestors.begin(), ancestors.end(), key) == ancestors.end() && ancestors.size() < 512,
          "export-resolution-cycle-or-depth");
  ancestors.push_back(key);
  auto entry = found->exports.find(symbol);
  if (entry != found->exports.end()) {
    const Export &e = entry->second;
    if (e.flags & 8) {
      require(e.ordinal >= 1 && e.ordinal <= found->dependencies.size(), "reexport-ordinal");
      const std::string &imported = e.importedName.empty() ? symbol : e.importedName;
      const Dependency &dependency = found->dependencies[e.ordinal - 1];
      json::Value result = resolve(dependency.path, imported, ancestors, shallow && imported == symbol);
      if (is(result, "missing_input") && dependency.weak())
        result = O({{"status", "missing_symbol"}, {"path", canonical}, {"symbol", symbol},
                    {"missing_weak_reexport", dependency.path}});
      json::Array chain{O({{"path", canonical}, {"symbol", symbol}, {"flags", e.flags}, {"ordinal", e.ordinal}})};
      if (auto *rest = result.find("reexport_chain"))
        for (auto &link : rest->list())
          chain.push_back(link);
      return with(std::move(result), {{"reexport_chain", std::move(chain)}});
    }
    static const char *kinds[] = {"regular", "thread_local", "absolute"};
    return O({{"status", "resolved"}, {"provider", canonical}, {"symbol", symbol}, {"input_offset", hex(e.value)},
              {"flags", e.flags}, {"extra_offset", (e.flags & 0x30) ? json::Value(hex(e.extra)) : json::Value()},
              {"kind", kinds[e.flags & 3]}, {"weak_definition", (e.flags & 4) != 0}, {"resolver", (e.flags & 16) != 0},
              {"function_variant", (e.flags & 32) != 0}});
  }
  for (auto &dep : found->dependencies) {
    if (!dep.reexport() || shallow)
      continue;
    json::Value result = resolve(dep.path, symbol, ancestors, false);
    if (is(result, "missing_input") && dep.weak())
      continue;
    if (!is(result, "missing_symbol"))
      return result;
  }
  return O({{"status", "missing_symbol"}, {"path", canonical}, {"symbol", symbol}});
}

// A flat-namespace lookup has a static answer only when exactly one image defines the symbol itself.
json::Value Graph::resolveFlat(const std::string &symbol) {
  std::vector<std::string> definers;
  for (auto &[path, provider] : order) {
    auto e = provider->exports.find(symbol);
    if (e != provider->exports.end() && !(e->second.flags & 8))
      definers.push_back(path);
  }
  for (uint32_t index = 0; index < family.images.size(); index++) {
    if (providers.count(family.images[index].path))
      continue;
    auto it = tries.find(index);
    if (it == tries.end()) {
      auto [address, size] = cachedTrieRange(family, family.images[index].address);
      it = tries.emplace(index, family.read(address, size)).first;
    }
    auto flags = trieFlags(it->second, symbol);
    if (flags && !(*flags & 8))
      definers.push_back(family.images[index].path);
  }
  require(definers.size() <= 1, "flat-lookup-has-several-definers", [&] { return symbol; });
  if (definers.empty())
    return O({{"status", "missing_symbol"}, {"path", "SPECIAL:flat-lookup"}, {"symbol", symbol}});
  return with(resolve(definers[0], symbol), {{"lookup", "flat-single-definer"}});
}

const std::set<std::string> &Graph::reachable(const std::string &root) {
  auto known = reachableCache.find(root);
  if (known != reachableCache.end())
    return known->second;
  std::vector<std::pair<std::string, bool>> pending{{root, false}};
  std::set<std::string> visited;
  while (!pending.empty()) {
    auto [requested, weak] = pending.back();
    pending.pop_back();
    std::string canonical;
    const Image *found = image(requested, canonical);
    if (!found && weak)
      continue;
    require(found != nullptr, "missing-dependency-in-weak-lookup-scope", [&] { return requested; });
    if (!visited.insert(canonical).second)
      continue;
    for (auto &dep : found->dependencies)
      pending.emplace_back(dep.path, dep.weak());
  }
  return reachableCache.emplace(root, std::move(visited)).first->second;
}

// Weak coalescing as the cache builder does it (Loader.cpp, buildingCache): libc++ first, then the importer,
// then its direct dependents. Never a weak null.
json::Value Graph::resolveWeak(const std::string &importer, const std::string &symbol) {
  std::vector<json::Value> libcxx;
  for (auto &path : reachable(importer)) {
    if (path.rfind("/usr/lib/libc++.", 0) != 0 || providers.count(path))
      continue;
    uint32_t index = family.aliases().at(path);
    uint32_t flags = family.read(family.images[index].address + 24, 4).u32(0);
    if (flags & 0x8000) { // MH_WEAK_DEFINES
      json::Value result = resolve(path, symbol, {}, true);
      if (is(result, "resolved"))
        libcxx.push_back(std::move(result));
    }
  }
  require(libcxx.size() <= 1, "competing-libcxx-weak-candidates");
  if (!libcxx.empty())
    return with(std::move(libcxx[0]), {{"lookup", "cache-builder-libc++-first"}});
  json::Value result = resolve(importer, symbol, {}, true);
  if (is(result, "resolved"))
    return with(std::move(result), {{"lookup", "cache-builder-self"}});
  std::string canonical;
  const Image *found = image(importer, canonical);
  require(found != nullptr, "weak-lookup-importer-missing");
  for (auto &dep : found->dependencies) {
    if (dep.upward())
      continue;
    result = resolve(dep.path, symbol);
    if (is(result, "resolved"))
      return with(std::move(result), {{"lookup", "cache-builder-direct-dependent"}});
  }
  return O({{"status", "missing_weak_definition"}, {"symbol", symbol}});
}

json::Value Graph::resolveImport(const Image &importer, const Import &row) {
  json::Value result;
  if (row.ordinal == -3)
    result = resolveWeak(importer.installName, row.symbol);
  else if (row.ordinal == -2)
    result = resolveFlat(row.symbol);
  else if (row.ordinal == -1)
    return O({{"status", "unsupported_process_lookup"}, {"ordinal", row.ordinal}, {"symbol", row.symbol}});
  else
    result = resolve(row.provider, row.symbol);
  const std::string status = result.at("status").str();
  if (status == "missing_input" || status == "missing_symbol" || status == "missing_weak_definition") {
    bool dependencyIsWeak = row.ordinal > 0 && importer.dependencies[row.ordinal - 1].command == LC_LOAD_WEAK_DYLIB;
    const char *final;
    if (status == "missing_weak_definition")
      final = "missing_strong"; // an absent coalesced definition is not a nullable weak import
    else if (status == "missing_input" && !dependencyIsWeak)
      final = "missing_required_input";
    else
      final = row.weak ? "weak_null" : "missing_strong";
    result = with(std::move(result), {{"status", final}, {"reason", status}});
  }
  return result;
}

} // namespace prepare
