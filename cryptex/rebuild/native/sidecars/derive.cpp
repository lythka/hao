#include "core/operation.h"
#include "hao_worker.h"
#include "intake.h"
#include "model.h"
#include "worker.h"
#include <algorithm>
#include <tuple>
#include <uuid/uuid.h>

namespace {
using llvm::json::Array;
using llvm::json::Object;
using llvm::json::Value;

// Plist dictionary order follows the source atlas: normal JSON object order is
// unspecified.
class Dict {
  Array pairs;

public:
  void add(std::string key, Value value) {
    pairs.push_back(Array{std::move(key), std::move(value)});
  }
  Object take() { return Object{{"pairs", std::move(pairs)}}; }
};
Object bytes(const cache::Span &s) {
  return Object{{"bytes", cache::hexBytes(s.data, s.size)}};
}
Object dictOf(const Object &row, std::initializer_list<const char *> keys) {
  Dict out;
  for (const auto key : keys) {
    auto item = row.get(key);
    cache::require(item, "sidecar-missing-field");
    out.add(key, *item);
  }
  return out.take();
}
uint64_t number(const Object &row, const char *key) {
  auto v = row.get(key);
  auto n = v ? v->getAsUINT64() : llvm::Optional<uint64_t>();
  cache::require(n.has_value(), "sidecar-number");
  return *n;
}
Object descriptor(const cache::Family &f, size_t index, Array maps,
                  uint64_t end) {
  const auto &file = *f.files[index];
  uint64_t first = file.mappings.front().address;
  Dict row;
  row.add("name", file.name());
  row.add("uuid", bytes(file.bytes().sub(88, 16)));
  row.add("voff", first - f.base);
  row.add("fsze", file.file.size());
  row.add("padr", first);
  row.add("maps", std::move(maps));
  row.add("size", end - first);
  return row.take();
}
Array descriptors(const cache::Family &f, uint64_t region,
                  Array &physicalMaps) {
  std::vector<std::tuple<uint64_t, size_t, size_t>> order;
  std::vector<uint64_t> ends;
  for (size_t i = 0; i < f.files.size(); ++i) {
    const auto &file = *f.files[i];
    uint64_t end = 0, first = file.mappings.front().address;
    uint64_t previous = 0;
    for (size_t k = 0; k < file.mappings.size(); ++k) {
      const auto &m = file.mappings[k];
      cache::require(m.size && m.address >= first &&
                         (k == 0 || m.address >= previous),
                     "sidecar-map-order");
      previous = cache::add(m.address, m.size);
      end = std::max(end, previous);
      order.emplace_back(m.address, i, k);
      physicalMaps.push_back(
          Object{{"size", m.size}, {"padr", m.address}, {"prot", m.maximum}});
    }
    cache::require(first >= f.base && end <= cache::add(f.base, region),
                   "sidecar-region");
    ends.push_back(end);
  }
  std::sort(order.begin(), order.end());
  Array result, run;
  size_t owner = f.files.size();
  for (const auto &[address, i, k] : order) {
    if (owner != i) {
      if (!run.empty())
        result.push_back(descriptor(f, owner, std::move(run), ends[owner]));
      run = Array();
      owner = i;
    }
    const auto &m = f.files[i]->mappings[k];
    Dict mapping;
    mapping.add("size", m.size);
    mapping.add("padr", address);
    mapping.add("foff", m.offset);
    mapping.add("prot", m.maximum);
    run.push_back(mapping.take());
  }
  if (!run.empty())
    result.push_back(descriptor(f, owner, std::move(run), ends[owner]));
  return result;
}
bool omitted(const Array &rules, const std::string &path,
             const Object &segment) {
  bool match = false;
  for (const auto &v : rules) {
    const auto *r = v.getAsObject();
    cache::require(r && r->getString("image") && r->getString("name") &&
                       r->getString("raw_name"),
                   "sidecar-exclusion");
    for (const char *key :
         {"padr", "size", "fsze", "maximum", "initial", "sections", "flags"})
      (void)number(*r, key);
    if (*r->getString("image") != path ||
        r->getString("name") != segment.getString("name"))
      continue;
    cache::require(!match && path == "/usr/lib/libobjc.A.dylib" &&
                       (*r->getString("name") == "__OBJC_RO" ||
                        *r->getString("name") == "__OBJC_RW"),
                   "sidecar-exclusion");
    for (const auto &entry : *r) {
      if (entry.first == "image")
        continue;
      const auto *field = segment.get(entry.first);
      auto number = entry.second.getAsUINT64();
      bool same = field && (number ? field->getAsUINT64() == number
                                   : *field == entry.second);
      cache::require(same, "sidecar-exclusion-changed",
                     [&] { return entry.first.str(); });
    }
    match = true;
  }
  return match;
}
void checkBacking(const cache::Family &family, const Object &seg) {
  auto vm = number(seg, "padr"), size = number(seg, "size");
  if (!size)
    return;
  auto where = family.locate(vm, size);
  const auto &file = *family.files[where.file];
  if (number(seg, "fsze"))
    cache::require(number(seg, "foff") == where.offset,
                   "sidecar-backing-offset");
  for (const auto &m : file.mappings) {
    if (!cache::within(m.address, m.size, vm, size))
      continue;
    if (m.maximum == 5)
      cache::require(cache::add(file.mappings.front().address, m.offset) ==
                         m.address,
                     "sidecar-executable-map");
    return;
  }
  cache::refuse("sidecar-backing");
}
std::pair<std::string, std::string> buildSidecars(const cache::Family &family, const Array &rules) {
  auto main = family.main().bytes();
  uint64_t region = main.u64(232);
  cache::require(family.base == main.u64(224) && region &&
                     main.sub(400, 16).zero(),
                 "sidecar-cache-header");
  auto uuid = main.sub(88, 16);
  char id[37];
  uuid_unparse_upper(uuid.data, id);
  bool newer = family.main().headerSize == 568;
  Array mapRows, mapImages, plistImages;
  Array files = descriptors(family, region, mapRows);
  unsigned omissions = 0;
  for (const auto &entry : family.images) {
    worker::running();
    Object img = sidecars::imageRecord(family, entry);
    Array segments, mapSegments;
    for (const auto &v : *img.getArray("segs")) {
      const auto &seg = *v.getAsObject();
      bool exclude = omitted(rules, entry.path, seg);
      if (exclude)
        ++omissions;
      if (!exclude || newer) {
        checkBacking(family, seg);
        segments.push_back(
            dictOf(seg, {"name", "padr", "size", "foff", "fsze", "perm"}));
      }
      if (!exclude)
        mapSegments.push_back(Object{{"name", *seg.get("name")},
                                     {"padr", *seg.get("padr")},
                                     {"size", *seg.get("size")}});
    }
    Dict p;
    p.add("segs", std::move(segments));
    p.add("name", entry.path);
    p.add("padr", entry.address);
    p.add("uuid", Object{{"bytes", *img.get("uuid")}});
    if (newer)
      p.add("cput", *img.get("cput"));
    plistImages.push_back(p.take());
    mapImages.push_back(
        Object{{"name", entry.path}, {"segments", std::move(mapSegments)}});
  }
  cache::require(rules.size() == 2 && omissions == rules.size(),
                 "sidecar-exclusion-count");
  Dict cacheRecord, names, uuids, tree;
  cacheRecord.add("uuid", bytes(uuid));
  cacheRecord.add("padr", family.base);
  cacheRecord.add("size", region);
  cacheRecord.add("dscs", std::move(files));
  cacheRecord.add("psze", newer ? 8 : 4);
  cacheRecord.add("imgs", std::move(plistImages));
  if (newer)
    cacheRecord.add("cput", (uint64_t(main.u32(552)) << 32) | main.u32(556));
  names.add("dyld_shared_cache_x86_64", cacheRecord.take());
  // The original plist references the same cache object through both
  // dictionaries.
  uuids.add(id, Object{{"ref", 2}});
  tree.add("names", names.take());
  tree.add("uuids", uuids.take());
  auto atlas = intake::encodeAtlas(id, tree.take());
  auto map = intake::encodeMap(Object{{"mappings", std::move(mapRows)},
                                      {"images", std::move(mapImages)}});
  family.unchanged();
  return {std::move(atlas), std::move(map)};
}
} // namespace

std::pair<std::string, std::string> sidecars::derive(const std::string &main, unsigned count, unsigned subs,
                                                    const std::string &exclusions) {
  cache::Family family(main, cache::Contract{count, subs});
  auto doc = llvm::json::parse(cache::readFile(exclusions, 1 << 16));
  if (!doc) {
    llvm::consumeError(doc.takeError());
    cache::refuse("sidecar-exclusions");
  }
  auto *rules = doc->getAsArray();
  cache::require(rules && rules->size() == 2, "sidecar-exclusions");
  // Convert serializer errors to the same structured refusal as a core read.
  try {
    return buildSidecars(family, *rules);
  } catch (const intake::Stop &e) {
    cache::refuse(e.reason, e.path.string());
  }
}

std::pair<std::string, std::string> sidecars::derive(const cache::Family &family, const llvm::json::Array &rules) {
  cache::require(rules.size() == 2, "sidecar-exclusions");
  try {
    return buildSidecars(family, rules);
  } catch (const intake::Stop &e) {
    cache::refuse(e.reason, e.path.string());
  }
}

namespace {
int run() {
  std::string main = hao_req_string("family"),
              exclusions = hao_req_string("exclusions");
  auto count = hao_req_int("images"), subs = hao_req_int("subcaches");
  auto threads = hao_req_int_or("threads", 1);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (count < 1 || count >= 65536 || subs < 1 || subs > 64 || threads < 1 ||
      threads > 16)
    return hao_stop("bad-request", "field", "geometry", "problem", "range",
                    nullptr);
  const hao_phase_t phase = {"sidecars", "images", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&] {
    const auto derived = sidecars::derive(main, static_cast<unsigned>(count), static_cast<unsigned>(subs), exclusions);
    const auto &[atlas, map] = derived;
    worker::Outputs out;
    out.add("cache.atlas", atlas);
    out.add("cache.map", map);
    out.publish();
    hao_count("images", count);
    return out.accept();
  });
}
cache::Operation operation("derive-sidecars", run);
} // namespace
