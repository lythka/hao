// A provider as a subcache of its own (emit_cache.emit_provider): a cache header with the image lists, the
// library's segments at their new file offsets, its load commands rewritten for the cache, and the slide chains
// of every pointer. The file is small and new, so its bytes are built in memory.
#include "../core/slide.h"
#include "emit.h"
#include <algorithm>
#include <map>
#include <set>

namespace emit {

using cache::refuse;
using cache::require;

namespace {

const uint64_t MASK = 0x00ffff0000000000ull;

// Load commands that carry no file offset; any other unknown command is refused.
bool plainCommand(uint32_t cmd) {
  static const uint32_t known[] = {0xd,  0x1b, 0x32, 0x2a, 0xc,        0x80000018, 0x80000023,
                                   0x12, 0xf,  0x5,  0x24, 0x8000001f, 0x14};
  return std::find(std::begin(known), std::end(known), cmd) != std::end(known);
}

// Signature, split information, encryption info and chained fixups do not go into a cache image.
bool removedCommand(uint32_t cmd) { return cmd == 0x1d || cmd == 0x1e || cmd == 0x2b || cmd == 0x80000034; }

struct Placed {
  const cache::Segment *source;
  const json::Value *plan;
  uint64_t address, fileOffset;
};

// A valid section ordinal is kept; one left stale by the tool that cut the library out is set by the address.
uint64_t symbolSection(const std::vector<cache::Section> &sections, uint64_t section, uint64_t value) {
  require(section >= 1 && section <= sections.size(), "symbol-section-range");
  const cache::Section &owner = sections[section - 1];
  if (owner.address <= value && value - owner.address <= owner.size)
    return section;
  uint64_t found = 0, matches = 0;
  for (size_t i = 0; i < sections.size(); i++)
    if (sections[i].address <= value && value - sections[i].address < sections[i].size)
      found = i + 1, matches++;
  require(matches == 1 && found < 256, "symbol-without-one-section");
  return found;
}

// The provider's Mach-O at its place in the new file: segments copied, load commands rewritten for the new
// addresses and offsets, the commands a cache image does not carry left out. One step per kind of command.
struct Relocation {
  Bytes &data;
  const json::Value &provider;
  const cache::Provider &image;
  int64_t slide;
  std::vector<Placed> segments;
  MachoReport report;
  uint64_t interposedBytes = 0;

  Relocation(Bytes &d, const ProviderInput &input)
      : data(d), provider(*input.plan), image(*input.image), slide(provider.at("placement").at("uniform_slide").i64()) {
    require(image.data.size == provider.at("input_size").u64() &&
                cache::Sha256::hexOf(image.data) == provider.at("input_sha256").str(),
            "provider-input-drift", [&] { return image.key; });
  }

  // The plan's segments must be the library's, moved by the one slide; their bytes go to their new offsets.
  void placeSegments() {
    const json::Array &planned = provider.at("segments").list();
    require(planned.size() == image.segments.size(), "provider-segment-count");
    for (size_t i = 0; i < planned.size(); i++) {
      const cache::Segment &old = image.segments[i];
      const json::Value &source = planned[i].at("source");
      require(source.dict().size() == 9 && source.at("index") == json::Value(old.index) && source.at("name").isString() &&
                  source.at("name").str() == old.name && source.at("command_offset") == json::Value(old.commandOffset) &&
                  source.at("address") == json::Value(old.address) && source.at("size") == json::Value(old.size) &&
                  source.at("file_offset") == json::Value(old.fileOffset) &&
                  source.at("file_size") == json::Value(old.fileSize) &&
                  source.at("maximum") == json::Value(old.maximum) && source.at("initial") == json::Value(old.initial),
              "source-segment-plan-differs", [&] { return image.key; });
      Placed placed{&old, &planned[i], planned[i].at("new_address").u64(), planned[i].at("new_file_offset").u64()};
      require(placed.address == slid(old.address, slide), "nonuniform-image-relocation");
      data.at(placed.fileOffset, old.size);
      data.put(placed.fileOffset, image.data.sub(old.fileOffset, old.fileSize));
      segments.push_back(placed);
    }
  }

  // Where a range of the library's LINKEDIT lies in the new file.
  uint64_t translate(uint64_t offset, uint64_t length) const {
    if (offset == 0 && length == 0)
      return 0;
    std::vector<const Placed *> matches;
    for (auto &s : segments)
      if (s.source->fileOffset <= offset && cache::add(offset, length) <= s.source->fileOffset + s.source->fileSize)
        matches.push_back(&s);
    // An empty range may sit on a boundary: it belongs to the segment that begins there.
    if (!length && matches.size() == 2)
      matches.erase(std::remove_if(matches.begin(), matches.end(),
                                   [&](const Placed *s) { return s->source->fileOffset != offset; }),
                    matches.end());
    require(matches.size() == 1, "linkedit-range-without-one-segment");
    require(matches[0]->source->name == "__LINKEDIT", "command-payload-outside-linkedit");
    return matches[0]->fileOffset + (offset - matches[0]->source->fileOffset);
  }

  // The tuples of an interpose section became cache patches: they are zeroed and carry no fixups, and the
  // section is no longer an interpose section by name or by type.
  void applyInterpose(Bytes &raw, uint64_t rel, const json::Value &section, const std::string &name, uint32_t flags,
                      uint64_t address) {
    uint64_t size = section.at("size").u64();
    data.zero(section.at("new_offset").u64(), size);
    static const char applied[16] = "__ipose_applied";
    raw.put(rel, Span(reinterpret_cast<const uint8_t *>(applied), 16));
    raw.u32(rel + 64, flags & ~255u);
    report.interposed.push_back({name, address, size});
    interposedBytes = cache::add(interposedBytes, size);
  }

  void segmentCommand(Bytes &raw, const cache::CommandRef &command) {
    uint64_t at = command.offset;
    auto segment = std::find_if(segments.begin(), segments.end(), [&](const Placed &s) { return s.source->commandOffset == at; });
    require(segment != segments.end(), "segment-command-not-planned");
    raw.u64(24, segment->address);
    raw.u64(40, segment->fileOffset);
    for (auto &section : segment->plan->at("sections").list()) {
      uint64_t where = section.at("command_offset").u64();
      require(where >= at + 72 && (where - at - 72) % 80 == 0 && where - at + 80 <= command.size, "section-command-not-planned");
      uint64_t rel = where - at, address = section.at("new_address").u64();
      require(address == slid(section.at("address").u64(), slide), "nonuniform-section-relocation");
      raw.u64(rel + 32, address);
      raw.u32(rel + 48, field(section.at("new_offset"), 4));
      cache::Section probe{0, 0, section.at("name").str(), 0, 0, 0, static_cast<uint32_t>(field(section.at("flags"), 4)), 0, 0};
      if (cache::isInterpose(probe, segment->source->name))
        applyInterpose(raw, rel, section, probe.name, probe.flags, address);
    }
  }

  // Symbols defined in a section move with the image; a section ordinal the cutting tool left stale is repaired.
  void symbolTable(Bytes &raw, Span before) {
    uint64_t symbols = before.u32(8), count = before.u32(12), strings = before.u32(16), stringSize = before.u32(20);
    uint64_t moved = translate(symbols, count * 16);
    raw.u32(8, moved);
    raw.u32(16, translate(strings, stringSize));
    for (uint64_t i = 0; i < count; i++) {
      Span symbol = image.data.sub(symbols + 16 * i, 16);
      uint8_t kind = symbol.u8(4), section = symbol.u8(5);
      uint64_t value = symbol.u64(8);
      if ((kind & 0xe0) || (kind & 0x0e) != 0x0e)
        continue;
      uint64_t final = symbolSection(image.sections, section, value);
      if (final != section) {
        data.u8(moved + 16 * i + 5, final);
        report.repaired.push_back({i, section, final, value});
      }
      data.u64(moved + 16 * i + 8, slid(value, slide));
      report.relocatedSymbols++;
    }
  }

  void dynamicSymbols(Bytes &raw, Span before) const {
    static const struct {
      unsigned at, unit;
      bool mustBeEmpty;
    } tables[] = {{32, 8, true}, {40, 56, true}, {48, 4, true}, {56, 4, false}, {64, 8, true}, {72, 8, true}};
    for (auto &table : tables) {
      uint64_t offset = before.u32(table.at), count = before.u32(table.at + 4);
      require(!table.mustBeEmpty || count == 0, "legacy-symbol-or-relocation-payload");
      raw.u32(table.at, translate(offset, count * table.unit));
    }
  }

  // One command as it goes into the cache image.
  void command(Bytes &raw, const cache::CommandRef &command) {
    uint32_t cmd = command.command;
    Span before = image.data.sub(command.offset, command.size);
    if (cmd == cache::LC_SEGMENT_64) {
      segmentCommand(raw, command);
    } else if (cmd == cache::LC_SYMTAB) {
      symbolTable(raw, before);
    } else if (cmd == cache::LC_DYSYMTAB) {
      dynamicSymbols(raw, before);
    } else if (cmd == cache::LC_DYLD_INFO || cmd == cache::LC_DYLD_INFO_ONLY) {
      // Rebasing and binding of a cache image come from the cache's slide information and loader records.
      raw.zero(8, 32);
      raw.u32(40, translate(before.u32(40), before.u32(44)));
    } else if (cmd == cache::LC_FUNCTION_STARTS || cmd == cache::LC_DATA_IN_CODE || cmd == cache::LC_DYLD_EXPORTS_TRIE) {
      raw.u32(8, translate(before.u32(8), before.u32(12)));
    } else {
      require(plainCommand(cmd), "provider-command", [&] { return cache::hex(cmd); });
    }
  }

  // The commands in the room the library's own commands had, and the header that counts them.
  void moveCommands() {
    std::vector<uint8_t> payload;
    for (auto &row : image.commands) {
      if (removedCommand(row.command)) {
        report.removed.push_back(row.command);
        continue;
      }
      Bytes raw(row.size);
      raw.put(0, image.data.sub(row.offset, row.size));
      command(raw, row);
      payload.insert(payload.end(), raw.span().data, raw.span().data + raw.size());
      report.commands++;
    }
    uint64_t base = provider.at("geometry").at("provider_header_file_offset").u64();
    uint64_t oldSize = image.data.u32(20);
    require(payload.size() <= oldSize, "load-commands-grew");
    data.zero(cache::add(base, 32), oldSize);
    data.put(base + 32, Span(payload.data(), payload.size()));
    data.u32(cache::add(base, 16), report.commands);
    data.u32(base + 20, payload.size());
    data.u32(base + 24, image.data.u32(24) | 0x80000000u);
    report.commandBytes = payload.size();
    const json::Value *tuples = provider.find("interpose");
    require(interposedBytes == 16 * (tuples ? tuples->list().size() : 0), "applied-interpose-differs-from-plan");
  }
};

MachoReport relocate(Bytes &data, const ProviderInput &input) {
  Relocation relocation(data, input);
  relocation.placeSegments();
  relocation.moveCommands();
  return std::move(relocation.report);
}

} // namespace

json::Object machoDocument(const MachoReport &report) {
  json::Array removed, interposed, repaired;
  for (uint32_t cmd : report.removed)
    removed.emplace_back(cmd);
  for (auto &row : report.interposed) {
    json::Object o;
    o.set("section", row.section), o.set("address", row.address), o.set("size", row.size);
    interposed.emplace_back(std::move(o));
  }
  for (auto &row : report.repaired) {
    json::Object o;
    o.set("symbol_index", row.symbol), o.set("before", row.before), o.set("after", row.after), o.set("value", row.value);
    repaired.emplace_back(std::move(o));
  }
  json::Object document;
  document.set("removed_commands", std::move(removed));
  document.set("relocated_symbols", report.relocatedSymbols);
  document.set("applied_interpose_sections", std::move(interposed));
  document.set("commands", report.commands);
  document.set("command_bytes", report.commandBytes);
  document.set("repaired_symbol_sections", std::move(repaired));
  return document;
}

namespace {

struct Pointer {
  uint64_t fileOffset, address, mapping, target;
};

std::vector<Pointer> pointerRecords(const json::Value &provider) {
  const json::Value &packed = provider.at("pointer_fixups");
  static const char *rebase[] = {"source_file_offset", "file_offset",   "address",
                                 "mapping_index",      "source_target", "target"};
  static const char *bind[] = {"source_file_offset", "file_offset", "address", "mapping_index", "binding_index"};
  auto columns = [](const json::Value &list, const char *const *names, size_t count) {
    if (list.list().size() != count)
      return false;
    for (size_t i = 0; i < count; i++)
      if (!list.list()[i].isString() || list.list()[i].str() != names[i])
        return false;
    return true;
  };
  require(columns(packed.at("rebase_columns"), rebase, 6) && columns(packed.at("bind_columns"), bind, 5),
          "pointer-schema");
  int64_t slide = provider.at("placement").at("uniform_slide").i64();
  std::vector<Pointer> result;
  result.reserve(packed.at("rebase_rows").list().size() + packed.at("bind_rows").list().size());
  for (auto &row : packed.at("rebase_rows").list()) {
    const json::Array &r = row.list();
    require(r.size() == 6, "pointer-row-truncated");
    uint64_t source = r[4].u64(), target = r[5].u64();
    require(target == (source ? slid(source, slide) : 0), "rebase-target-differs-from-slide");
    result.push_back({r[1].u64(), r[2].u64(), r[3].u64(), target});
  }
  const json::Array &bindings = packed.at("bindings").list();
  for (auto &row : packed.at("bind_rows").list()) {
    const json::Array &r = row.list();
    require(r.size() == 5, "pointer-row-truncated");
    uint64_t index = r[4].u64();
    require(index < bindings.size(), "binding-index-outside-catalog");
    const json::Value &binding = bindings[index];
    const json::Value &status = binding.at("resolution").at("status");
    require(status.isString() && status.str() == "resolved", "unresolved-provider-bind");
    result.push_back({r[1].u64(), r[2].u64(), r[3].u64(), binding.at("target").u64()});
  }
  return result;
}

// Encodes every recorded pointer into version 2 slide chains and reads the chains back with the core's reader.
uint64_t slideChains(Bytes &data, const json::Value &provider) {
  std::vector<Pointer> fields = pointerRecords(provider);
  {
    std::set<uint64_t> seen;
    for (auto &f : fields)
      require(seen.insert(f.address).second, "duplicate-pointer-field");
  }
  const json::Array &mappings = provider.at("placement").at("mappings").list();
  for (auto &f : fields)
    require(f.mapping < mappings.size(), "pointer-mapping-index");
  std::stable_sort(fields.begin(), fields.end(), [](const Pointer &a, const Pointer &b) {
    return a.mapping != b.mapping ? a.mapping < b.mapping : a.address < b.address;
  });
  const json::Value &geometry = provider.at("geometry");
  uint64_t verified = 0;
  size_t next = 0;
  for (size_t index = 0; index < mappings.size(); index++) {
    const json::Value &mapping = mappings[index];
    size_t begin = next;
    while (next < fields.size() && fields[next].mapping == index)
      next++;
    const json::Value &info = mapping.at("slide_info");
    bool present = !(info.isNull() || (info.kind() == json::Value::Dict && info.dict().size() == 0));
    require((next > begin) == present, "pointer-slide-mapping-mismatch");
    if (!present)
      continue;
    uint64_t address = mapping.at("address").u64(), size = mapping.at("size").u64(),
             fileOffset = mapping.at("file_offset").u64();
    uint64_t pageCount = info.at("page_count").u64(), valueAdd = info.at("value_add").u64();
    require(info.at("version") == json::Value(2) && info.at("page_size") == json::Value(4096) &&
                info.at("delta_mask") == json::Value(MASK),
            "slide-encoding");
    require(pageCount < (1ull << 32) && pageCount * 4096 == size && info.at("size") == json::Value(40 + 2 * pageCount),
            "slide-info-geometry");
    std::vector<uint16_t> starts(pageCount, 0x4000);
    for (size_t i = begin; i < next; i++) {
      const Pointer &f = fields[i];
      require(f.address >= address && size >= 8 && f.address - address <= size - 8, "pointer-location");
      uint64_t rel = f.address - address;
      require(rel % 4 == 0 && rel % 4096 <= 4088, "pointer-location");
      require(f.fileOffset == cache::add(fileOffset, rel), "pointer-file-and-address-differ");
      bool first = i == begin || (fields[i - 1].address - address) / 4096 != rel / 4096;
      bool last = i + 1 == next || (fields[i + 1].address - address) / 4096 != rel / 4096;
      if (first)
        starts[rel / 4096] = static_cast<uint16_t>(rel % 4096 / 4);
      uint64_t delta = last ? 0 : fields[i + 1].address - f.address;
      require(delta == 0 || delta >= 8, "pointers-overlap");
      uint64_t value = f.target ? f.target - valueAdd : 0;
      require((f.target == 0 || value != 0) && !(value & MASK), "pointer-target-not-representable");
      uint64_t encoded = delta << 38;
      require(!(encoded & ~MASK), "slide-delta-overflow");
      data.u64(f.fileOffset, value | encoded);
    }
    const json::Array &planned = info.at("page_starts").list();
    require(planned.size() == starts.size(), "slide-starts-differ");
    for (size_t i = 0; i < starts.size(); i++)
      require(planned[i] == json::Value(static_cast<uint64_t>(starts[i])), "slide-starts-differ");
    Bytes block(40 + 2 * pageCount);
    block.u32(0, 2), block.u32(4, 4096), block.u32(8, 40), block.u32(12, pageCount);
    block.u64(24, MASK), block.u64(32, valueAdd);
    for (size_t i = 0; i < starts.size(); i++)
      std::memcpy(block.at(40 + 2 * i, 2), &starts[i], 2);
    uint64_t at = info.at("file_offset").u64();
    require(geometry.at("slide_info_start").u64() <= at &&
                cache::add(at, block.size()) <= geometry.at("signature").at("offset").u64(),
            "slide-block-outside-allocation");
    data.put(at, block.span());
    // Read back as the cache's own reader does: exactly the recorded fields, each with its target.
    cache::SlideInfo reader(data.span().sub(at, block.size()), data.span(), fileOffset, size);
    size_t expected = begin;
    for (uint32_t page = 0; page < reader.pageCount; page++)
      reader.page(page, [&](uint64_t offset, uint64_t raw) {
        require(expected < next && fields[expected].address == address + offset &&
                    reader.decode(raw) == fields[expected].target,
                "pointer-chain-round-trip");
        expected++;
      });
    require(expected == next, "pointer-chain-round-trip");
    verified += next - begin;
  }
  require(verified == fields.size(), "pointer-not-emitted");
  return verified;
}

} // namespace

ProviderFile emitProvider(const ProviderInput &input, Span templateHeader, const std::vector<Record> &records,
                          const std::string &mainName) {
  const json::Value &provider = *input.plan;
  const json::Value &geometry = provider.at("geometry"), &signature = geometry.at("signature");
  const json::Value &placement = provider.at("placement");
  ProviderFile out;
  out.name = mainName + provider.at("new_subcache_suffix").str();
  out.limit = signature.at("offset").u64();
  out.identifier = signature.at("identifier").str();
  out.textSize = signature.at("exec_segment_limit").u64();
  uint64_t fileSize = signature.at("file_size").u64();
  require(fileSize < (1ull << 32), "provider-file-size");
  out.bytes = Bytes(fileSize);
  Bytes &data = out.bytes;
  data.put(0, Span(std::string_view("dyld_v1  x86_64\0", 16)));
  // Only the platform, the OS version and the kind of cache come from the family's header.
  static const uint64_t scalars[][2] = {{104, 8}, {216, 8}, {364, 12}, {456, 4}};
  for (auto &range : scalars)
    data.put(range[0], templateHeader.sub(range[0], range[1]));
  uint64_t header = geometry.at("mapping_offset").u64();
  require(header == templateHeader.size && header == templateHeader.u32(16) && (header == 552 || header == 568),
          "provider-header-size");
  // A 568-byte header ends with the processor type and eight zero bytes, the same in every file of a family.
  data.put(552, templateHeader.sub(552, header - 552));
  uint64_t mappingCount = field(geometry.at("mapping_count"), 4),
           slideTable = field(geometry.at("slide_mapping_offset"), 4);
  data.u32(16, header), data.u32(20, mappingCount);
  data.u64(40, out.limit), data.u64(48, signature.at("size").u64());
  data.u64(224, placement.at("cache_header_address").u64());
  data.u32(312, slideTable), data.u32(316, mappingCount);
  const json::Array &mappings = placement.at("mappings").list();
  out.mappings = mappings.size();
  for (size_t i = 0; i < mappings.size(); i++) {
    const json::Value &mapping = mappings[i], &info = mapping.at("slide_info");
    bool slides = !(info.isNull() || (info.kind() == json::Value::Dict && info.dict().size() == 0));
    uint64_t address = mapping.at("address").u64(), size = mapping.at("size").u64(),
             offset = mapping.at("file_offset").u64();
    uint64_t maximum = field(mapping.at("maximum"), 4), initial = field(mapping.at("initial"), 4);
    uint64_t row = header + 32 * i;
    data.u64(row, address), data.u64(row + 8, size), data.u64(row + 16, offset), data.u32(row + 24, maximum),
        data.u32(row + 28, initial);
    row = slideTable + 56 * i;
    data.u64(row, address), data.u64(row + 8, size), data.u64(row + 16, offset);
    data.u64(row + 24, slides ? info.at("file_offset").u64() : 0),
        data.u64(row + 32, slides ? info.at("size").u64() : 0);
    data.u64(row + 40, mapping.at("flags").u64()), data.u32(row + 48, maximum), data.u32(row + 52, initial);
  }
  const json::Value &tables = geometry.at("image_tables");
  require(tables.at("count") == json::Value(static_cast<uint64_t>(records.size())), "provider-image-count");
  uint64_t images = tables.at("images_offset").u64(), text = tables.at("images_text_offset").u64();
  uint64_t listsEnd = writeImageLists(data, 0, records, images, text, tables.at("string_pool_offset").u64(),
                                      geometry.at("prefix_size").u64(), data.size(), false);
  data.u32(448, images), data.u32(452, records.size());
  data.u64(136, text), data.u64(144, records.size());
  require(tables.at("used_end") == json::Value(listsEnd), "provider-image-pool-size");
  const json::Array &pathOffsets = tables.at("path_offsets").list();
  require(pathOffsets.size() == records.size(), "provider-path-offsets");
  for (size_t i = 0; i < records.size(); i++)
    require(pathOffsets[i] == json::Value(static_cast<uint64_t>(data.span().u32(images + 32 * i + 24))),
            "provider-path-offsets");
  data.u32(392, field(tables.at("subcache_array_offset"), 4)), data.u32(396, 0);
  data.u32(512, field(tables.at("tpro_mappings_offset"), 4)), data.u32(516, 0);
  json::Object macho = machoDocument(relocate(data, input));
  uint64_t pointers = slideChains(data, provider);
  // The signature must fill what the plan left for it, to the end of the file.
  require(out.limit <= fileSize && fileSize - out.limit == signature.at("size").u64() &&
              cache::signatureGeometry(out.limit, out.identifier).size == fileSize - out.limit,
          "signature-extent");
  out.report.set("key", provider.at("key"));
  out.report.set("image_header", placement.at("provider_header_address"));
  out.report.set("pointer_count", pointers);
  out.report.set("image_list_end", listsEnd);
  out.report.set("macho", std::move(macho));
  return out;
}

} // namespace emit
