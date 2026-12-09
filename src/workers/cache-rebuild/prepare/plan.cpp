#include "plan.h"
#include "../worker.h"
#include "../core/files.h"
#include "../core/sign.h"
#include <algorithm>

namespace prepare {

namespace {

const uint64_t PAGE = 4096, DELTA_MASK = 0x00ffff0000000000ull, VALUE_ADD = 0x7ff800000000ull;
const uint64_t MAIN_TEXT_GROWTH = 0x40000; // the main file's TEXT grows by this for the new tables
// A provider whose mappings span more than SPARSE_SPAN (a library cut from a cache keeps the cache's segment
// spread) is placed from SPARSE_FLOOR above the region's start: placed from the bottom, its holes would split
// the gaps near the cache's start that the fresh metadata region needs within reach of the Swift runtime's code.
const uint64_t SPARSE_SPAN = 256ull << 20, SPARSE_FLOOR = 4ull << 30;

uint64_t align(uint64_t value, uint64_t boundary = PAGE) { return add(value, boundary - 1) & ~(boundary - 1); }

json::Value segmentJson(const Segment &s) {
  return O({{"index", s.index}, {"name", s.name}, {"command_offset", s.commandOffset}, {"address", s.address},
            {"size", s.size}, {"file_offset", s.fileOffset}, {"file_size", s.fileSize}, {"maximum", s.maximum},
            {"initial", s.initial}});
}

json::Value sectionJson(const Section &s) {
  return O({{"index", s.index}, {"segment", s.segment}, {"name", s.name}, {"address", s.address}, {"size", s.size},
            {"offset", s.offset}, {"flags", s.flags}, {"alignment", s.alignment}, {"command_offset", s.commandOffset}});
}

json::Value bindingJson(const Binding &b) {
  return O({{"symbol", b.symbol}, {"provider", b.provider}, {"addend", b.addend}, {"weak_import", b.weakImport}});
}

json::Value number(Wide value) {
  require(value >= INT64_MIN && value <= static_cast<Wide>(UINT64_MAX), "plan-number-range");
  return value < 0 ? json::Value(static_cast<long long>(value)) : json::Value(static_cast<unsigned long long>(value));
}

uint64_t unsignedOf(Wide value) {
  require(value >= 0 && value <= static_cast<Wide>(UINT64_MAX), "plan-address-range");
  return static_cast<uint64_t>(value);
}

// The slide block of one mapping: the first chain member of each page, for the pointer fields it holds.
SlidePlan slidePlan(const std::vector<uint64_t> &fields, Wide mappingAddress, uint64_t mappingSize) {
  require(mappingAddress % PAGE == 0 && mappingSize % PAGE == 0 && mappingSize > 0, "slide-mapping-geometry");
  std::map<uint64_t, std::vector<uint64_t>> pages;
  for (uint64_t field : fields) {
    require(mappingAddress <= field && static_cast<Wide>(field) + 8 <= mappingAddress + mappingSize && field % 4 == 0,
            "pointer-outside-mapping-or-unaligned");
    uint64_t offset = static_cast<uint64_t>(field - mappingAddress);
    require(offset % PAGE <= PAGE - 8, "pointer-straddles-page");
    pages[offset / PAGE].push_back(offset % PAGE);
  }
  SlidePlan plan{std::vector<uint16_t>(mappingSize / PAGE, 0x4000), fields.size(), 40 + 2 * (mappingSize / PAGE)};
  for (auto &[page, offsets] : pages) {
    std::sort(offsets.begin(), offsets.end());
    for (size_t i = 0; i + 1 < offsets.size(); i++)
      require(offsets[i] + 8 <= offsets[i + 1], "chain-fields-duplicate-or-overlap");
    plan.starts[page] = static_cast<uint16_t>(offsets[0] / 4);
    for (size_t i = 0; i + 1 < offsets.size(); i++)
      require((((offsets[i + 1] - offsets[i]) << 38) & ~DELTA_MASK) == 0, "chain-delta-exceeds-mask");
  }
  return plan;
}

Geometry fileGeometry(const Provider &image, const std::string &identifier, const std::vector<std::string> &imagePaths,
                      uint64_t headerSize) {
  require(headerSize == 552 || headerSize == 568, "cache-header-size");
  uint64_t count = image.segments.size();
  require(count > 1 && count <= 8, "mapping-count");
  Geometry g{};
  g.identifier = identifier;
  g.headerSize = headerSize;
  g.tableEnd = headerSize + count * (32 + 56);
  require(g.tableEnd <= 4096, "mapping-tables-exceed-first-page");
  require(!imagePaths.empty(), "canonical-image-paths");
  g.imageCount = imagePaths.size();
  g.imagesOffset = g.tableEnd;
  g.imageTextOffset = g.imagesOffset + g.imageCount * 32;
  g.stringPoolOffset = g.imageTextOffset + g.imageCount * 32;
  g.poolEnd = g.stringPoolOffset;
  for (auto &path : imagePaths) {
    g.pathOffsets.push_back(g.poolEnd);
    g.poolEnd += path.size() + 1;
  }
  g.prefix = align(g.poolEnd, 16384);
  require(g.prefix >= 4096 && g.prefix % PAGE == 0, "cache-header-prefix");
  require(g.poolEnd <= g.prefix && g.tableEnd <= g.prefix, "image-arrays-collide-with-text");
  uint64_t offset = 0;
  for (auto &segment : image.segments) {
    uint64_t header = segment.index == 0 ? g.prefix : 0;
    uint64_t mappingSize = add(header, align(segment.size));
    std::vector<uint64_t> fields;
    auto first = std::lower_bound(image.fixupFields.begin(), image.fixupFields.end(), segment.address);
    for (auto it = first; it != image.fixupFields.end() && *it - segment.address < segment.size; ++it)
      fields.push_back(*it);
    MappingPlan m{segment.index, static_cast<Wide>(segment.address) - image.base - header, mappingSize, offset,
                  segment.maximum == 7 ? segment.initial : segment.maximum,
                  segment.name == "__DATA_CONST" ? 1u : segment.initial,
                  segment.name == "__DATA_CONST" ? 4u : segment.maximum == 1 && segment.name != "__LINKEDIT" ? 32u : 0u,
                  std::nullopt};
    if (!fields.empty()) {
      // The geometry is made before a slide is chosen: addresses here are the library's own.
      m.slide = slidePlan(fields, static_cast<Wide>(segment.address) - header, mappingSize);
      g.slideBytes += align(m.slide->size, 8);
    }
    g.mappings.push_back(std::move(m));
    g.newFileOffsets.push_back(offset + header);
    offset = add(offset, mappingSize);
  }
  g.slideOffset = offset;
  uint64_t cursor = offset;
  for (auto &m : g.mappings)
    if (m.slide) {
      m.slide->fileOffset = cursor;
      cursor += align(m.slide->size, 8);
    }
  require(cursor == g.slideOffset + g.slideBytes, "slide-allocation-arithmetic");
  require(!g.mappings.back().slide, "linkedit-pointer-chains");
  require(g.mappings.back().maximum == 1, "slide-metadata-needs-read-only-mapping");
  g.codeLimit = align(offset + g.slideBytes, 16384);
  g.tail = g.codeLimit - offset;
  g.mappings.back().size += g.tail;
  g.signatureSize = signatureGeometry(g.codeLimit, identifier).size;
  return g;
}

json::Value mappingJson(const MappingPlan &m, bool placed) {
  json::Value slide;
  if (m.slide) {
    json::Array starts;
    starts.reserve(m.slide->starts.size());
    for (uint16_t s : m.slide->starts)
      starts.push_back(static_cast<unsigned>(s));
    slide = O({{"version", 2}, {"page_size", PAGE}, {"page_count", m.slide->starts.size()},
               {"page_starts", std::move(starts)}, {"delta_mask", DELTA_MASK}, {"fields", m.slide->fields},
               {"extras_count", 0}, {"size", m.slide->size}, {"file_offset", m.slide->fileOffset},
               {"value_add", VALUE_ADD}});
  }
  json::Value row = O({{"source_segment", m.sourceSegment}, {"relative_address", number(m.relativeAddress)},
                       {"size", m.size}, {"file_offset", m.fileOffset}, {"maximum", m.maximum},
                       {"initial", m.initial}, {"flags", m.flags}, {"slide_info", slide}});
  if (placed)
    row.dict().set("address", m.address);
  return row;
}

json::Value geometryJson(const Geometry &g, const Provider &image) {
  json::Array mappings, segments, offsets;
  for (auto &m : g.mappings)
    mappings.push_back(mappingJson(m, false));
  for (size_t i = 0; i < image.segments.size(); i++)
    segments.push_back(O({{"source", segmentJson(image.segments[i])}, {"new_file_offset", g.newFileOffsets[i]}}));
  for (uint64_t o : g.pathOffsets)
    offsets.push_back(o);
  uint64_t count = image.segments.size();
  return O({{"prefix_size", g.prefix}, {"cache_header_size", g.headerSize}, {"mapping_offset", g.headerSize},
            {"mapping_count", count}, {"slide_mapping_offset", g.headerSize + count * 32}, {"table_end", g.tableEnd},
            {"provider_header_file_offset", g.prefix},
            {"image_tables", O({{"count", g.imageCount}, {"images_offset", g.imagesOffset},
                                {"images_text_offset", g.imageTextOffset},
                                {"subcache_array_offset", g.stringPoolOffset}, {"subcache_array_count", 0},
                                {"tpro_mappings_offset", g.stringPoolOffset}, {"tpro_mappings_count", 0},
                                {"string_pool_offset", g.stringPoolOffset},
                                {"string_pool_size", g.poolEnd - g.stringPoolOffset},
                                {"path_offsets", std::move(offsets)}, {"used_end", g.poolEnd}})},
            {"mappings", std::move(mappings)}, {"segments", std::move(segments)}, {"slide_info_start", g.slideOffset},
            {"slide_info_bytes", g.slideBytes}, {"last_mapping_metadata_and_padding", g.tail},
            {"signature", O({{"offset", g.codeLimit}, {"size", g.signatureSize}, {"identifier", g.identifier},
                             {"file_size", g.codeLimit + g.signatureSize}, {"exec_segment_base", 0},
                             {"exec_segment_limit", g.mappings[0].size}})}});
}

// Every code reference the split information names must survive the move. All segments move by one slide, so
// nothing changes; the checks are those of a move with different slides.
json::Value splitConstraints(const Provider &image, Wide slide) {
  const Split &split = image.split;
  if (split.format == "absent")
    return O({{"format", "absent"}, {"references_checked", 0}, {"changed_code_references", 0}});
  bool v1 = split.format == "v1";
  if (v1)
    require(image.segments.size() >= 2, "split-v1-needs-two-segments");
  Sha256 digest;
  digest.update("[", 1);
  std::map<std::string, uint64_t> kinds;
  std::vector<std::string> order; // first appearance, as collections.Counter keeps it
  bool first = true;
  for (auto &entry : split.entries) {
    uint64_t at = image.fileOffset(entry.field, entry.width);
    bool isSigned = entry.width == 4 && (entry.kind == 1 || entry.kind == 3);
    Wide old = entry.width == 8 ? static_cast<Wide>(image.data.u64(at))
                                : isSigned ? static_cast<Wide>(image.data.i32(at)) : static_cast<Wide>(image.data.u32(at));
    if ((v1 && entry.kind == 1) || (!v1 && entry.kind == 3))
      require(old >= INT32_MIN && old <= INT32_MAX, "split-displacement-overflow");
    if (!v1 && entry.kind == 12) {
      Wide moved = static_cast<Wide>(entry.target) + slide - (static_cast<Wide>(image.base) + slide);
      require(moved >= 0 && moved < (static_cast<Wide>(1) << 32), "image-relative-offset-overflow");
    }
    std::string kind = std::to_string(entry.kind);
    if (!kinds.count(kind))
      order.push_back(kind);
    kinds[kind]++;
    std::string row = first ? "" : ",";
    first = false;
    row += "{\"field\":" + std::to_string(entry.field) + ",\"kind\":" + kind;
    if (!v1)
      row += ",\"source_segment\":" + std::to_string(entry.sourceSegment) + ",\"target\":" + std::to_string(entry.target) +
             ",\"target_segment\":" + std::to_string(entry.targetSegment);
    row += ",\"width\":" + std::to_string(entry.width) + "}";
    digest.update(row.data(), row.size());
  }
  digest.update("]", 1);
  json::Object counts;
  for (auto &kind : order)
    counts.set(kind, kinds[kind]);
  return O({{"format", split.format}, {"references_checked", split.entries.size()}, {"changed_code_references", 0},
            {"kinds", std::move(counts)}, {"decoded_entries_sha256", digest.hex()}});
}

// First fit from LOW upwards for all mappings at once, with one slide for every segment.
Placement placeUniform(const Provider &image, Geometry &g, const std::vector<Occupied> &occupied, uint64_t low,
                       uint64_t high, uint64_t maxSlide) {
  require(low % PAGE == 0 && high % PAGE == 0 && low < high, "placement-interval");
  for (auto &o : occupied)
    require(o.lo < o.hi, "occupied-interval");
  Wide anchor = align(add(low, g.prefix));
  uint64_t attempts = 0;
  while (true) {
    require(++attempts <= 100000, "placement-search-limit");
    for (auto &m : g.mappings) {
      Wide lo = anchor + m.relativeAddress, hi = lo + m.size;
      require(lo >= low && hi + maxSlide <= high, "placement-exceeds-shared-region");
    }
    bool collided = false;
    Wide collision = 0;
    for (auto &m : g.mappings) {
      Wide lo = anchor + m.relativeAddress, hi = lo + m.size;
      const Occupied *hit = nullptr;
      for (auto &o : occupied)
        if (lo < o.hi && o.lo < hi)
          if (!hit || std::tie(o.lo, o.hi, o.name) < std::tie(hit->lo, hit->hi, hit->name))
            hit = &o;
      if (hit) {
        collision = static_cast<Wide>(hit->hi) - m.relativeAddress;
        collided = true;
        break;
      }
    }
    if (!collided)
      break;
    require(collision > anchor, "placement-search-did-not-advance");
    require(collision <= static_cast<Wide>(UINT64_MAX) - PAGE, "placement-exceeds-shared-region");
    anchor = align(static_cast<uint64_t>(collision));
  }
  Wide slide = anchor - image.base;
  require(slide >= INT64_MIN && slide <= INT64_MAX, "uniform-slide-range");
  for (auto &m : g.mappings)
    m.address = unsignedOf(anchor + m.relativeAddress);
  for (size_t i = 0; i + 1 < g.mappings.size(); i++)
    require(g.mappings[i].address + g.mappings[i].size <= g.mappings[i + 1].address, "new-mappings-overlap");
  return {slide, unsignedOf(anchor), unsignedOf(anchor - g.prefix), attempts};
}

json::Value imageFeatures(const Provider &image, Wide slide) {
  uint32_t sourceFlags = image.data.u32(24);
  json::Array initializers, tlvs, nonlazy;
  for (auto &section : image.sections) {
    uint32_t kind = section.flags & 255;
    if (kind >= 17 && kind <= 21)
      tlvs.push_back(sectionJson(section));
    if (section.name == "__objc_nlclslist" || section.name == "__objc_nlcatlist")
      nonlazy.push_back(sectionJson(section));
    if (kind == 22) {
      require(section.size % 4 == 0, "initializer-offsets-unaligned");
      for (uint64_t offset = 0; offset < section.size; offset += 4) {
        uint64_t field = section.address + offset;
        uint32_t value = image.data.u32(image.fileOffset(field, 4));
        uint64_t target = add(image.base, value);
        require(image.segment(target).initial & 4, "initializer-offset-not-code");
        initializers.push_back(O({{"kind", "image_relative_uint32"}, {"source_field", field},
                                  {"new_field", number(field + slide)}, {"offset", value}, {"source_target", target},
                                  {"target", number(target + slide)}}));
      }
    } else if (kind == 9 || kind == 10) {
      require(section.size % 8 == 0, "initializer-pointers-unaligned");
      for (uint64_t field = section.address; field < section.address + section.size; field += 8) {
        require(image.rebases.count(field) || image.reader.binds.count(field), "initializer-pointer-without-fixup");
        initializers.push_back(O({{"kind", kind == 9 ? "pointer_init" : "pointer_term"}, {"source_field", field},
                                  {"new_field", number(field + slide)}}));
      }
    }
  }
  require(((sourceFlags & 0x800000) != 0) == !tlvs.empty(), "tlv-flag-and-sections-differ");
  return O({{"source_macho_flags", sourceFlags}, {"cached_macho_flags", sourceFlags | 0x80000000u},
            {"has_tlv_descriptors", (sourceFlags & 0x800000) != 0}, {"tlv_sections", std::move(tlvs)},
            {"nonlazy_objc_sections", std::move(nonlazy)}, {"initializers", std::move(initializers)},
            {"requirements",
             json::Array{"Preserve all existing Mach-O feature flags and set MH_DYLIB_IN_CACHE.",
                         "Preserve image-relative initializer offsets; include initializer ordering in regenerated loader records.",
                         "If TLV inputs are introduced, perform checked cache TLV key/thunk optimization; current ten inputs have none."}}});
}

// The import rows that a pointer's binding names: one ordinal, or the binding is ambiguous.
struct ImportIndex {
  std::map<std::tuple<std::string_view, std::string_view, bool>, std::pair<const Import *, bool>> rows;
  explicit ImportIndex(const Provider &image) {
    for (auto &row : image.importRows) {
      auto key = std::make_tuple(std::string_view(row.symbol), std::string_view(row.provider), row.weak);
      auto found = rows.find(key);
      if (found == rows.end())
        rows.emplace(key, std::make_pair(&row, true));
      else if (found->second.first->ordinal != row.ordinal)
        found->second.second = false;
    }
  }
  // The first matching row, and whether all matching rows have its ordinal; null when none matches.
  const Import *find(const Binding &b, bool &unique) const {
    auto found = rows.find(std::make_tuple(std::string_view(b.symbol), std::string_view(b.provider), b.weakImport));
    if (found == rows.end())
      return nullptr;
    unique = found->second.second;
    return found->second.first;
  }
};

bool representable(uint64_t target) { return !((target - VALUE_ADD) & DELTA_MASK); }

} // namespace

json::Value importClosure(const Family &family, const std::vector<ProviderInput> &providers) {
  std::vector<std::pair<std::string, const Image *>> images;
  for (auto &p : providers)
    images.emplace_back(p.image->canonical, &p.image->image);
  Graph graph(family, images);
  json::Array rows;
  for (auto &p : providers) {
    const Provider &provider = *p.image;
    // Equal rows resolve equally: the answer depends on the lookup kind, the named library, the symbol and weakness.
    std::map<std::tuple<int64_t, std::string_view, bool>, json::Value> known;
    for (auto &imported : provider.importRows) {
      auto key = std::make_tuple(imported.ordinal, std::string_view(imported.symbol), imported.weak);
      auto found = known.find(key);
      if (found == known.end())
        found = known.emplace(key, graph.resolveImport(provider.image, imported)).first;
      const json::Value &resolution = found->second;
      require(resolution.at("status").str() == "resolved", "provider-import-unresolved",
              [&] { return p.key + " " + imported.symbol; });
      rows.push_back(O({{"key", p.key}, {"image", provider.canonical},
                        {"import", O({{"symbol", imported.symbol}, {"ordinal", imported.ordinal},
                                      {"provider", imported.provider}, {"weak", imported.weak}, {"lazy", imported.lazy},
                                      {"addend", imported.addend}, {"bind_type", imported.bindType},
                                      {"source", imported.source},
                                      {"address", imported.address ? json::Value(*imported.address) : json::Value()},
                                      {"table_index", imported.tableIndex ? json::Value(*imported.tableIndex) : json::Value()}})},
                        {"resolution", resolution}}));
    }
  }
  uint64_t count = rows.size();
  return O({{"schema", 1},
            {"classification", "complete current-run provider import resolution; ABI acceptance not checked here"},
            {"imports", std::move(rows)}, {"import_count", count}, {"provider_count", providers.size()}});
}

// ---- The steps of the plan ------------------------------------------------------------------------------------

namespace {

// What is taken in the shared region before a provider is placed: every mapping of the family, the reservations
// the header names, and the main file's extension.
Region readRegion(const Family &family, size_t providerCount) {
  const CacheFile &main = family.main();
  Span header = main.bytes();
  Region region{header.u64(224), header.u64(232), header.u64(240), 0, 0, {}, {}};
  require(region.start == VALUE_ADD, "shared-region-start");
  require(family.files.size() + providerCount < 128, "cache-file-count");
  region.end = add(region.start, region.size);
  for (auto &file : family.files)
    for (const Mapping &m : file->mappings)
      region.occupied.push_back({m.address, m.address + m.size, file->name()});
  auto reserve = [&](const char *name, uint64_t address, uint64_t size) {
    if (!size)
      return;
    region.reservations.push_back({name, address, size});
    region.occupied.push_back({address, add(address, size), name});
  };
  reserve("Rosetta read-only reservation", header.u64(416), header.u64(424));
  reserve("Rosetta read-write reservation", header.u64(432), header.u64(440));
  reserve("dynamic configuration", add(region.start, header.u64(496)), header.u64(504));
  uint64_t textEnd = main.mappings[0].address + main.mappings[0].size;
  region.scratchEnd = add(textEnd, MAIN_TEXT_GROWTH);
  region.occupied.push_back({textEnd, region.scratchEnd, "existing scratch main TEXT extension"});
  return region;
}

// Which image each provider becomes: it takes the index of the cache image with its path, or a new one at the
// end, in the order of the provider list.
void chooseImages(Plan &plan, std::vector<ProviderInput> &inputs) {
  const Family &family = *plan.family;
  const auto &aliases = family.aliases(); // also checks the image array against the trie
  std::map<std::string_view, uint32_t> indexes;
  for (uint32_t i = 0; i < family.images.size(); i++) {
    indexes.emplace(family.images[i].path, i);
    plan.finalPaths.push_back(family.images[i].path);
  }
  uint32_t added = 0;
  uint64_t fileNumber = family.files.size();
  for (auto &input : inputs) {
    const std::string &path = input.image->canonical;
    PlannedProvider planned;
    planned.input = &input;
    auto existing = indexes.find(path);
    if (existing != indexes.end()) {
      auto alias = aliases.find(path);
      require(alias != aliases.end() && alias->second == existing->second, "replacement-path-trie-identity");
      planned.replaces = true;
      planned.imageIndex = existing->second;
      planned.originalHeader = family.images[existing->second].address;
    } else {
      require(!aliases.count(path), "provider-addition-shadows-alias");
      planned.imageIndex = static_cast<uint32_t>(family.images.size()) + added++;
      plan.finalPaths.push_back(path);
    }
    char suffix[8];
    snprintf(suffix, sizeof suffix, ".%02llu", static_cast<unsigned long long>(fileNumber++));
    planned.suffix = suffix;
    plan.providers.push_back(std::move(planned));
  }
  std::set<std::string_view> unique(plan.finalPaths.begin(), plan.finalPaths.end());
  require(unique.size() == plan.finalPaths.size(), "duplicate-final-image-identity");
  for (auto &path : plan.finalPaths)
    require(!path.empty() && path[0] == '/' && path.find('\0') == std::string::npos, "canonical-image-paths");
}

// Every pointer of the provider at its new place; a rebase gets its target here, a bind in resolveBinds.
std::vector<Fixup> movedFixups(const Provider &image, const Geometry &geometry, Wide slide) {
  std::vector<Fixup> fixups;
  fixups.reserve(image.fixupFields.size());
  for (uint64_t field : image.fixupFields) {
    const Segment &segment = image.segment(field, 8);
    Fixup fix{image.fileOffset(field, 8), geometry.newFileOffsets[segment.index] + (field - segment.address),
              unsignedOf(field + slide), segment.index, false};
    auto rebase = image.rebases.find(field);
    if (rebase != image.rebases.end()) {
      fix.sourceTarget = rebase->second;
      fix.target = rebase->second ? unsignedOf(rebase->second + slide) : 0;
      require(fix.target == 0 || representable(fix.target), "rebase-target-not-representable");
    } else {
      fix.bind = true;
      fix.binding = &image.reader.binds.at(field);
    }
    fixups.push_back(fix);
  }
  return fixups;
}

// The cache file of each provider and its place in the region, one after the other: each takes the first fit
// above what the ones before it took.
void layOut(Plan &plan) {
  const CacheFile &main = plan.family->main();
  {
    worker::Step step("main-signature-pages");
    plan.identifier = inspectSignature(main.bytes(), true).identifier;
  }
  for (auto &planned : plan.providers) {
    const Provider &image = *planned.input->image;
    planned.geometry = fileGeometry(image, plan.identifier, plan.finalPaths, main.headerSize);
    const MappingPlan &first = planned.geometry.mappings.front(), &last = planned.geometry.mappings.back();
    Wide span = last.relativeAddress + last.size - first.relativeAddress;
    uint64_t floor = span > static_cast<Wide>(SPARSE_SPAN) ? std::max(plan.region.scratchEnd, add(plan.region.start, SPARSE_FLOOR))
                                                           : plan.region.scratchEnd;
    planned.placement = placeUniform(image, planned.geometry, plan.region.occupied, floor, plan.region.end, plan.region.maxSlide);
    planned.fixups = movedFixups(image, planned.geometry, planned.placement.slide);
    for (auto &m : planned.geometry.mappings)
      plan.region.occupied.push_back({m.address, m.address + m.size, planned.input->key});
  }
}

// Lookup through the final graph, and where a resolved symbol finally lies.
struct Resolver {
  Plan &plan;
  Graph graph;
  std::map<std::string_view, const PlannedProvider *> moved;
  static std::vector<std::pair<std::string, const Image *>> images(const Plan &plan) {
    std::vector<std::pair<std::string, const Image *>> list;
    for (auto &p : plan.providers)
      list.emplace_back(p.input->image->canonical, &p.input->image->image);
    return list;
  }
  explicit Resolver(Plan &p) : plan(p), graph(*p.family, images(p)) {
    for (auto &planned : plan.providers)
      moved.emplace(planned.input->image->canonical, &planned);
  }
  uint64_t headerOf(const std::string &provider) const {
    auto found = moved.find(provider);
    return found != moved.end() ? found->second->placement.header
                                : plan.family->images[plan.family->aliases().at(provider)].address;
  }
  static uint64_t offsetOf(const json::Value &resolution) {
    return strtoull(resolution.at("input_offset").str().c_str(), nullptr, 16);
  }
};

// dyld ignores __interpose in a cache image: each tuple of a provider becomes cache patches. The original
// resolves as the tuple's own bind does; it may be in an Apple image or in another provider.
void planInterposers(Plan &plan, Resolver &resolver) {
  for (auto &planned : plan.providers) {
    const Provider &image = *planned.input->image;
    ImportIndex index(image);
    Wide slide = planned.placement.slide;
    for (auto &tuple : image.interpose) {
      bool unique = false;
      const Import *imported = index.find(tuple.original, unique);
      require(imported && unique, "interpose-original-without-unique-import");
      json::Value resolution = resolver.graph.resolveImport(image.image, *imported);
      require(resolution.at("status").str() == "resolved" && resolution.at("kind").str() == "regular" &&
                  !resolution.at("resolver").boolean() && !resolution.at("function_variant").boolean(),
              "interpose-original-not-a-plain-export", [&] { return tuple.original.symbol; });
      std::string provider = resolution.at("provider").str(), symbol = resolution.at("symbol").str();
      require(provider != image.canonical, "image-interposes-its-own-export");
      auto owner = resolver.moved.find(provider);
      bool inProvider = owner != resolver.moved.end();
      require(!plan.hookIndex.count({provider, symbol}), "original-interposed-by-two-tuples", [&] { return symbol; });
      plan.hookIndex.emplace(std::make_pair(provider, symbol), plan.hooks.size());
      planned.hooks.push_back(plan.hooks.size());
      plan.hooks.push_back(Hook{image.canonical, planned.input->key, symbol, provider, inProvider,
                                inProvider ? owner->second->imageIndex : plan.family->aliases().at(provider),
                                add(resolver.headerOf(provider), Resolver::offsetOf(resolution)),
                                unsignedOf(tuple.replacement + slide), unsignedOf(tuple.field + slide), imported->ordinal,
                                &tuple});
    }
  }
}

// The final target of one bound pointer of IMAGE: the export's address, or the interposer's replacement when the
// export is interposed and the pointer is not the interposer's own.
BoundTarget boundTarget(Plan &plan, Resolver &resolver, const Provider &image, const Binding &binding,
                        const json::Value &resolution) {
  require(resolution.at("status").str() == "resolved" && resolution.at("kind").str() == "regular" &&
              !resolution.at("function_variant").boolean(),
          "binding-needs-richer-export-semantics", [&] { return binding.symbol; });
  BoundTarget bound{&binding, resolution, resolution.at("provider").str(), 0, resolution.at("resolver").boolean(),
                    BoundTarget::Plain};
  bound.target = unsignedOf(static_cast<Wide>(resolver.headerOf(bound.provider)) + Resolver::offsetOf(resolution) + binding.addend);
  auto hook = plan.hookIndex.find({bound.provider, resolution.at("symbol").str()});
  if (hook != plan.hookIndex.end() && plan.hooks[hook->second].interposer == image.canonical) {
    // The interposer's own call through keeps the original: dyld never interposes an image's own binds.
    bound.interpose = BoundTarget::OwnCallThrough;
  } else if (hook != plan.hookIndex.end()) {
    require(binding.addend == 0, "interposed-bind-with-addend");
    bound.target = plan.hooks[hook->second].replacement;
    bound.interpose = BoundTarget::Retargeted;
  }
  require(representable(bound.target), "bound-target-not-representable");
  return bound;
}

// Every bind of every provider resolved through the final graph. Equal bindings with equal targets share one
// entry of the provider's target list, in order of first use.
void resolveBinds(Plan &plan, Resolver &resolver) {
  for (auto &planned : plan.providers) {
    const Provider &image = *planned.input->image;
    ImportIndex index(image);
    std::map<std::tuple<std::string_view, std::string_view, int64_t, bool, uint64_t, int>, size_t> known;
    std::map<const Import *, json::Value> resolutions;
    for (auto &fix : planned.fixups) {
      if (!fix.bind)
        continue;
      const Binding &binding = *fix.binding;
      bool unique = false;
      const Import *imported = index.find(binding, unique);
      require(imported != nullptr, "pointer-bind-without-import-row");
      require(unique, "pointer-bind-import-ordinal-ambiguous");
      auto resolution = resolutions.find(imported);
      if (resolution == resolutions.end())
        resolution = resolutions.emplace(imported, resolver.graph.resolveImport(image.image, *imported)).first;
      BoundTarget bound = boundTarget(plan, resolver, image, binding, resolution->second);
      if (bound.interpose != BoundTarget::Plain) {
        Hook &hook = plan.hooks[plan.hookIndex.at({bound.provider, resolution->second.at("symbol").str()})];
        (bound.interpose == BoundTarget::OwnCallThrough ? hook.ownCallsThrough : hook.providerUses)++;
      }
      auto key = std::make_tuple(std::string_view(binding.symbol), std::string_view(binding.provider), binding.addend,
                                 binding.weakImport, bound.target, static_cast<int>(bound.interpose));
      auto entry = known.find(key);
      if (entry == known.end()) {
        entry = known.emplace(key, planned.targets.size()).first;
        planned.targets.push_back(bound);
      }
      fix.target = bound.target;
      fix.boundTarget = entry->second;
      plan.bindCounts[bound.provider]++;
      plan.bindUses++;
    }
  }
}

// Room in the main file's extension for the image arrays and the subcache table of the grown family.
void reserveMain(Plan &plan) {
  const Family &family = *plan.family;
  const CacheFile &main = family.main();
  uint64_t oldCount = family.images.size(), additions = plan.finalPaths.size() - oldCount;
  MainLayout &layout = plan.main;
  layout.finalImageCount = plan.finalPaths.size();
  layout.capacity = oldCount + std::max<uint64_t>(16, additions);
  layout.imagesFileOffset = main.mappings[0].size;
  layout.textFileOffset = layout.imagesFileOffset + layout.capacity * 32;
  layout.arraysEnd = layout.textFileOffset + layout.capacity * 32;
  layout.subcacheTableOffset = align(layout.arraysEnd, 8);
  layout.subcacheCount = family.files.size() - 1 + plan.providers.size();
  layout.subcacheTableSize = layout.subcacheCount * 56;
  layout.extensionEnd = main.mappings[0].size + MAIN_TEXT_GROWTH;
  require(layout.subcacheTableOffset + layout.subcacheTableSize <= layout.extensionEnd, "subcache-table-collides-with-extension-end");
}

// ---- The plan as Python's document, for comparing ---------------------------------------------------------------

json::Value recordDocument(const PlannedProvider &planned) {
  json::Value record = O({{"key", planned.input->key}, {"path", planned.input->image->canonical}, {"image_index", planned.imageIndex}});
  if (planned.replaces)
    record.dict().set("original_header", planned.originalHeader);
  return record;
}

json::Value fixupsDocument(const PlannedProvider &planned) {
  json::Array rebaseRows, bindRows, catalog;
  for (auto &fix : planned.fixups) {
    json::Array row{fix.sourceFileOffset, fix.fileOffset, fix.address, fix.mapping};
    if (fix.bind) {
      row.push_back(fix.boundTarget);
      bindRows.push_back(std::move(row));
    } else {
      row.push_back(fix.sourceTarget);
      row.push_back(fix.target);
      rebaseRows.push_back(std::move(row));
    }
  }
  for (auto &bound : planned.targets) {
    json::Value value = O({{"binding", bindingJson(*bound.binding)}, {"resolution", bound.resolution}, {"target", bound.target},
                           {"target_policy",
                            bound.resolver ? "cache-build skipResolver: first export-trie stub value plus addend; resolver offset retained"
                                           : "final provider export address plus pointer addend"}});
    if (bound.interpose != BoundTarget::Plain)
      value.dict().set("interpose", bound.interpose == BoundTarget::OwnCallThrough ? "own-call-through" : "retargeted");
    catalog.push_back(std::move(value));
  }
  return O({{"rebase_columns", json::Array{"source_file_offset", "file_offset", "address", "mapping_index", "source_target", "target"}},
            {"rebase_rows", std::move(rebaseRows)},
            {"bind_columns", json::Array{"source_file_offset", "file_offset", "address", "mapping_index", "binding_index"}},
            {"bind_rows", std::move(bindRows)},
            {"bindings", std::move(catalog)},
            {"source_address_formula", "address - placement.uniform_slide"}});
}

json::Value segmentsDocument(const Provider &image, const Geometry &g, Wide slide) {
  json::Array segments;
  for (size_t i = 0; i < image.segments.size(); i++) {
    const Segment &original = image.segments[i];
    json::Array sections;
    for (auto &section : image.sections)
      if (section.segment == original.index) {
        json::Value row = sectionJson(section);
        row.dict().set("new_address", number(section.address + slide));
        row.dict().set("new_offset", isZerofill(section.flags) ? 0 : g.newFileOffsets[i] + (section.address - original.address));
        sections.push_back(std::move(row));
      }
    segments.push_back(O({{"source", segmentJson(original)}, {"new_file_offset", g.newFileOffsets[i]},
                          {"new_address", number(original.address + slide)}, {"sections", std::move(sections)}}));
  }
  return segments;
}

json::Value providerDocument(const Plan &plan, const PlannedProvider &planned) {
  const Provider &image = *planned.input->image;
  const Geometry &g = planned.geometry;
  Wide slide = planned.placement.slide;
  json::Array placedMappings, linkedit, definitions, interpose;
  for (auto &m : g.mappings)
    placedMappings.push_back(mappingJson(m, true));
  for (auto &l : image.linkedit)
    linkedit.push_back(O({{"kind", l.kind}, {"offset", l.offset}, {"size", l.size}}));
  json::Object splitCounts;
  for (auto &entry : image.split.entries) {
    std::string kind = std::to_string(entry.kind);
    auto *count = splitCounts.find(kind);
    splitCounts.set(kind, count ? count->u64() + 1 : 1);
  }
  for (auto &name : image.importInfo.nonweakDefinitions)
    definitions.push_back(name);
  for (size_t h : planned.hooks) {
    const InterposeTuple &tuple = *plan.hooks[h].tuple;
    interpose.push_back(O({{"field", tuple.field}, {"replacement", tuple.replacement}, {"original", bindingJson(tuple.original)},
                           {"new_field", number(tuple.field + slide)},
                           {"replacement_target", number(tuple.replacement + slide)}}));
  }
  json::Value placement =
      O({{"uniform_slide", number(slide)}, {"provider_header_address", planned.placement.header},
         {"cache_header_address", planned.placement.cacheHeader}, {"attempts", planned.placement.attempts},
         {"mappings", std::move(placedMappings)}, {"split_validation", splitConstraints(image, slide)}});
  const Segment &last = image.segments.back();
  return O({
      {"key", planned.input->key},
      {"path", image.canonical},
      {"new_subcache_suffix", planned.suffix},
      {"input_sha256", Sha256::hexOf(image.data)},
      {"slice_offset", image.containerOffset},
      {"input_size", image.data.size},
      {"original_vm_span", last.address + last.size - image.base},
      {"relocation_policy", "uniform VM slide for every segment; file offsets rewritten independently"},
      {"independent_relayout_metadata", image.split.format},
      {"split_reference_counts", std::move(splitCounts)},
      {"features", imageFeatures(image, slide)},
      {"import_inventory", O({{"format", image.importInfo.format}, {"nonweak_definitions", std::move(definitions)},
                              {"import_records", image.importInfo.importRecords},
                              {"slice_offset", image.importInfo.sliceOffset},
                              {"slice_size", image.importInfo.sliceSize}})},
      {"linkedit_payloads", std::move(linkedit)},
      {"interpose", std::move(interpose)},
      {"geometry", geometryJson(g, image)},
      {"placement", std::move(placement)},
      {"segments", segmentsDocument(image, g, slide)},
      {"pointer_fixups", fixupsDocument(planned)},
      {"slide_value_add", VALUE_ADD},
      {"writer_requirements",
       json::Array{"Rewrite Mach-O segment/section VM addresses, cache-file offsets, defined nlist values and LINKEDIT commands.",
                   "Remove standalone signature/split/chained commands using checked builder rules; do not carry stale standalone signature trust.",
                   "Apply every rebase/bind, then ObjC/Swift metadata transformations and affected lookup tables.",
                   "Build v2 chain words for recorded fields and any fields introduced by metadata transformations; recompute geometry if field set changes.",
                   "Allocate v2 blocks in final LINKEDIT mapping and regenerate whole-file signatures after final cache UUIDs/header bytes.",
                   "Preserve all old VM mappings and bytes, including classes physically co-located with replaced images."}},
      {"image_record", recordDocument(planned)},
      {"input_path", planned.input->prepared.at("path")},
  });
}

json::Value interpositionsDocument(const Plan &plan) {
  json::Array rows;
  for (const Hook &h : plan.hooks) // in the order found; then by (interposer, symbol), stable
    rows.push_back(O({{"interposer", h.interposer}, {"interposer_key", h.interposerKey}, {"symbol", h.symbol},
                      {"original_provider", h.originalProvider}, {"original_in_provider", h.originalInProvider},
                      {"original_image_index", h.originalImageIndex}, {"original", h.original},
                      {"replacement", h.replacement}, {"tuple_field", h.tupleField}, {"import_ordinal", h.importOrdinal},
                      {"own_calls_through", h.ownCallsThrough}, {"provider_uses", h.providerUses}}));
  std::stable_sort(rows.begin(), rows.end(), [](const json::Value &a, const json::Value &b) {
    return std::tie(a.at("interposer").str(), a.at("symbol").str()) < std::tie(b.at("interposer").str(), b.at("symbol").str());
  });
  return rows;
}

json::Value regionDocuments(const Plan &plan, json::Array &reservations) {
  json::Array maps;
  for (auto &file : plan.family->files)
    for (size_t i = 0; i < file->mappings.size(); i++) {
      const Mapping &m = file->mappings[i];
      maps.push_back(O({{"file", file->name()}, {"index", i}, {"address", m.address}, {"size", m.size},
                        {"file_offset", m.offset}, {"maximum", m.maximum}, {"initial", m.initial}}));
    }
  for (auto &r : plan.region.reservations)
    reservations.push_back(O({{"name", r.name}, {"address", r.address}, {"size", r.size}}));
  return maps;
}

} // namespace

Plan producerPlan(const Family &family, std::vector<ProviderInput> &providers) {
  Plan plan;
  plan.family = &family;
  plan.region = readRegion(family, providers.size());
  chooseImages(plan, providers);
  layOut(plan);
  Resolver resolver(plan);
  planInterposers(plan, resolver);
  resolveBinds(plan, resolver);
  reserveMain(plan);
  return plan;
}

json::Value planDocument(const Plan &plan, const PlanInputs &in) {
  const Family &family = *plan.family;
  const CacheFile &main = family.main();
  json::Array providerPlans, additions, replacements, paths, reservations;
  uint64_t newBytes = 0, newMappings = 0;
  for (auto &planned : plan.providers) {
    providerPlans.push_back(providerDocument(plan, planned));
    (planned.replaces ? replacements : additions).push_back(recordDocument(planned));
    newBytes += planned.geometry.codeLimit + planned.geometry.signatureSize;
    newMappings += planned.input->image->segments.size();
  }
  for (auto &path : plan.finalPaths)
    paths.push_back(path);
  json::Object bindingProviders;
  for (auto &[provider, count] : plan.bindCounts)
    bindingProviders.set(provider, count);
  json::Value maps = regionDocuments(plan, reservations);
  const MainLayout &layout = plan.main;
  return O({
      {"schema", 1},
      {"status", "representable provider input/placement plan; cache writer and target acceptance not checked here"},
      {"provider_inputs", O({{"path", in.providerManifestPath}, {"sha256", in.providerManifestSha256}})},
      {"metadata_reserved_for_later", json::Array{}},
      {"inputs", in.verified},
      {"normalization", in.normalization},
      {"original_mapping_records", std::move(maps)},
      {"preserved_nonfile_reservations", std::move(reservations)},
      {"shared_region", O({{"start", plan.region.start}, {"size", plan.region.size}, {"max_slide", plan.region.maxSlide}})},
      {"base_layout", O({{"required_main_text_growth", MAIN_TEXT_GROWTH}, {"images_file_offset", layout.imagesFileOffset},
                         {"image_text_file_offset", layout.textFileOffset}, {"reserved_image_capacity", layout.capacity}})},
      {"path_trie", O({{"source_names", family.aliases().size()}, {"additions", std::move(additions)},
                       {"replacements", std::move(replacements)},
                       {"requirement", "preserve all existing aliases and the independently inventoried provider identities"}})},
      {"main_updates", O({{"final_image_count", layout.finalImageCount}, {"final_subcache_count", layout.subcacheCount},
                          {"final_cache_file_count", layout.subcacheCount + 1},
                          {"subcache_array_offset", layout.subcacheTableOffset}, {"subcache_array_size", layout.subcacheTableSize},
                          {"image_arrays_end", layout.arraysEnd}, {"extension_end", layout.extensionEnd},
                          {"mapping_count", main.mappings.size()}, {"slide_mapping_count", main.mappings.size()}})},
      {"final_image_paths", std::move(paths)},
      {"cache_header_size", main.headerSize},
      {"providers", std::move(providerPlans)},
      {"resolved_pointer_bind_uses", plan.bindUses},
      {"interpositions", interpositionsDocument(plan)},
      {"binding_providers", std::move(bindingProviders)},
      {"new_cache_file_bytes", newBytes},
      {"new_mapping_count", newMappings},
      {"finalization_gates",
       json::Array{"Generate coherent new UUIDs and subcache UUID entries; update atlas/map and every affected file signature.",
                   "Regenerate dylib path/address tries, image-text UUID records, patch tables, ObjC/Swift tables and required prebuilt loaders.",
                   "Recompute slide fields/blocks if metadata transformations add pointers; apply final provider graph bindings before signatures.",
                   "Preserve required caches, original VM maps, Rosetta reservations and dynamic configuration region.",
                   "Target dyld/kernel/cryptex/SSV acceptance under existing security configuration requires separate authorization."}},
  });
}

} // namespace prepare
