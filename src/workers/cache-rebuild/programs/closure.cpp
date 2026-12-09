// Offline program closure. A path is either in the cache, in the caller's
// explicit disk inventory, or a lookup to send back to those same views.
#include "closure.h"
#include "../core/family.h"
#include "../core/json.h"
#include "hao_worker.h"
#include <algorithm>
#include <deque>
#include <optional>
#include <set>
#include <tuple>

namespace intake {
namespace {
using cache::json::Array;
using cache::json::Object;
using cache::json::Value;
using PathStack = std::vector<std::pair<std::string, std::string>>;
using State = std::pair<std::string, PathStack>;

bool starts(const std::string &path, const std::string &prefix) {
  return path.compare(0, prefix.size(), prefix) == 0;
}

std::string directory(const std::string &path) {
  auto end = path.rfind('/');
  if (end == std::string::npos)
    return {};
  auto last = path.find_last_not_of('/', end);
  return last == std::string::npos ? path.substr(0, end + 1)
                                   : path.substr(0, last + 1);
}

// posixpath.normpath preserves exactly two leading slashes.
std::string normalize(const std::string &path) {
  require(starts(path, "/"), "program-closure-relative");
  std::vector<std::string> parts;
  size_t i = 0;
  while ((i = path.find_first_not_of('/', i)) != std::string::npos) {
    auto end = path.find('/', i);
    auto part = path.substr(i, end - i);
    if (part == "..") {
      if (!parts.empty())
        parts.pop_back();
    } else if (part != ".")
      parts.push_back(std::move(part));
    if (end == std::string::npos)
      break;
    i = end;
  }
  std::string result = starts(path, "//") && !starts(path, "///") ? "//" : "/";
  for (const auto &p : parts) {
    if (result.back() != '/')
      result += '/';
    result += p;
  }
  return result;
}

std::string expand(const std::string &literal, const std::string &loader,
                   const std::string &main) {
  for (const auto &entry : {std::pair{"@loader_path", &loader},
                            std::pair{"@executable_path", &main}}) {
    const std::string prefix = entry.first;
    if (literal == prefix || starts(literal, prefix + "/"))
      return normalize(directory(*entry.second) +
                       literal.substr(prefix.size()));
  }
  require(starts(literal, "/"), "program-closure-unresolved-path", literal);
  return normalize(literal);
}

PathStack extend(const Value &rpaths, const std::string &loader,
                 const PathStack &inherited) {
  PathStack stack;
  auto add = [&](const auto &entry) {
    if (std::find(stack.begin(), stack.end(), entry) == stack.end())
      stack.push_back(entry);
  };
  for (const auto &rpath : rpaths.list())
    add(std::make_pair(rpath.str(), loader));
  for (const auto &entry : inherited)
    add(entry);
  return stack;
}

void appendRecord(std::string &records, Object record) {
  if (records.size() > 1)
    records += ',';
  records += cache::json::dump(std::move(record), {false, false});
}

struct Walk {
  const cache::Family &family;
  const Object
      &disk; // null means checked and absent; otherwise [dependencies, rpaths].
  std::set<std::string> pending, encountered;
  Array requests, order;
  std::string edges = "[", unresolved = "[";
  enum class Selection { absent, pending, cached, file };

  Selection lookup(const std::string &path) {
    if (family.aliases().count(path))
      return Selection::cached;
    if (encountered.insert(path).second)
      order.emplace_back(path);
    auto facts = disk.find(path);
    if (!facts) {
      if (pending.insert(path).second)
        requests.emplace_back(path);
      return Selection::pending;
    }
    return facts->isNull() ? Selection::absent : Selection::file;
  }

  void program(const std::string &main) {
    require(!family.aliases().count(main), "program-closure-cached-main", main);
    std::deque<State> queue{{main, {}}};
    std::set<State> seen;
    // Contexts are distinct by stack. An emitted edge must select the same
    // target in every context.
    using Selected = std::tuple<std::string, Selection, bool>;
    std::map<std::pair<std::string, std::string>, Selected> emitted;
    while (!queue.empty()) {
      running();
      auto state = std::move(queue.front());
      queue.pop_front();
      auto &loader = state.first;
      const auto &facts = disk.at(loader).list();
      require(facts.size() == 2, "program-closure-metadata");
      auto stack = extend(facts[1], loader, state.second);
      if (!seen.emplace(loader, stack).second)
        continue;
      require(seen.size() < 10000, "program-closure-runaway", main);
      for (const auto &row : facts[0].list()) {
        const auto &fields = row.list();
        require(fields.size() == 2, "program-closure-dependency");
        const auto &dep = fields[0].str();
        bool weak = fields[1].boolean();
        Array candidates;
        std::string selected;
        Selection source = Selection::absent;
        auto tryPath = [&](std::string path) {
          candidates.emplace_back(path);
          source = lookup(path);
          selected = std::move(path);
          return source != Selection::absent;
        };
        if (starts(dep, "@rpath/")) {
          require(!stack.empty(), "program-closure-empty-rpath", dep);
          for (const auto &[literal, owner] : stack)
            if (tryPath(normalize(expand(literal, owner, main) + "/" +
                                  dep.substr(7))))
              break;
        } else {
          tryPath(expand(dep, loader, main));
        }
        // Never try a later rpath until the explicit view has answered this
        // one.
        if (source == Selection::pending)
          continue;
        if (source == Selection::file)
          queue.emplace_back(selected, stack);
        if (!pending.empty())
          continue; // incomplete pass only returns new lookup requests
        Object record;
        record.set("main", main);
        record.set("loader", loader);
        record.set("dependency", dep);
        record.set("weak", weak);
        if (source == Selection::absent) {
          require(weak, "program-closure-missing-required",
                  main + " " + loader + " " + dep);
          record.set("candidates", std::move(candidates));
          record.set("reason", "unresolved_in_explicit_views");
          appendRecord(unresolved, std::move(record));
        } else {
          Selected result{selected, source, weak};
          auto [edge, fresh] =
              emitted.emplace(std::make_pair(loader, dep), result);
          require(fresh || edge->second == result, "program-closure-ambiguous",
                  dep);
          if (!fresh)
            continue;
          record.set("selected", selected);
          record.set("source", source == Selection::file ? "disk" : "cache");
          appendRecord(edges, std::move(record));
        }
      }
    }
  }
};
} // namespace

std::vector<std::string>
closureFiles(const cache::Family &family, const std::vector<std::string> &programs,
             const std::function<cache::json::Value(const std::string &)> &facts) {
  Object disk;
  for (const auto &program : programs)
    disk.set(program, facts(program));
  for (;;) {
    Walk walk{family, disk};
    for (const auto &program : programs)
      walk.program(program);
    if (walk.pending.empty()) {
      std::vector<std::string> order;
      for (const auto &path : walk.order)
        order.push_back(path.str());
      return order;
    }
    for (const auto &path : walk.requests)
      disk.set(path.str(), facts(path.str()));
  }
}

std::map<std::string, std::string> programClosure(const fs::path &path,
                                                  const std::string &expected) {
  try {
    auto text = cache::readFile(path, 128 << 20);
    require(cache::Sha256::hexOf(cache::Span(text)) == expected,
            "program-closure-input-changed");
    auto spec = cache::json::parse(text);
    auto images = spec.at("images").u64(), files = spec.at("files").u64();
    require(images > 0 && images < 65536 && files > 1 && files <= 65,
            "program-closure-family-count");
    cache::Family family(
        spec.at("main").str(),
        cache::Contract{uint32_t(images), uint32_t(files - 1)});
    require(cache::Sha256::hexOf(family.pathTrie()) ==
                spec.at("trie_sha256").str(),
            "program-closure-trie-differs");
    Walk walk{family, spec.at("disk").dict()};
    const auto &programs = spec.at("programs").list();
    hao_total(programs.size());
    for (const auto &p : programs) {
      walk.program(p.str());
      hao_add(1);
    }
    family.unchanged();
    std::string result;
    if (!walk.pending.empty()) {
      result = "{\"requests\":" +
               cache::json::dump(std::move(walk.requests), {false, false}) +
               "}";
    } else {
      result = "{\"order\":" +
               cache::json::dump(std::move(walk.order), {false, false}) +
               ",\"edges\":" + walk.edges +
               "],\"unresolved\":" + walk.unresolved + "]}";
    }
    return {{"closure.json", std::move(result)}};
  } catch (const cache::Refusal &error) {
    throw Stop("program-closure-invalid", path);
  }
}
} // namespace intake
