#include "provider.h"
#include <algorithm>

namespace cache {

using Wide = unsigned __int128; // sums of file values that Python keeps without a limit

static const uint64_t PAGE = 4096;

DiskReader::DiskReader(Span slice, const std::optional<std::string> &bundlePath) : data(slice) {
  image = readDiskImage(data, bundlePath);
  require(data.u32(0) == 0xfeedfacf, "expected-thin-x86-64");
  auto commands = sliceCommands(data);
  std::vector<Span> streams, chainedPayloads, weakStreams;
  for (auto &c : commands) {
    if (c.cmd == LC_SEGMENT_64)
      segments.push_back({c.raw.u64(24), c.raw.u64(32), c.raw.u64(40), c.raw.u64(48)});
    if (c.cmd == LC_DYLD_INFO || c.cmd == LC_DYLD_INFO_ONLY) {
      if (c.raw.u32(28))
        weakStreams.push_back(data.sub(c.raw.u32(24), c.raw.u32(28)));
      for (unsigned at : {16u, 32u})
        if (c.raw.u32(at + 4))
          streams.push_back(data.sub(c.raw.u32(at), c.raw.u32(at + 4)));
    }
    if (c.cmd == LC_DYLD_CHAINED_FIXUPS)
      chainedPayloads.push_back(data.sub(c.raw.u32(8), c.raw.u32(12)));
  }
  sections = sectionsOf(commands);
  unsigned bases = 0;
  for (auto &s : segments)
    if (s.fileOffset == 0 && s.fileSize >= 32)
      base = s.address, bases++;
  require(bases == 1, "image-load-address-ambiguous");
  require(chainedPayloads.size() <= 1 && !(chainedPayloads.size() && (streams.size() || weakStreams.size())),
          "fixup-formats-conflict");
  for (Span s : streams)
    bindStream(s);
  for (Span p : chainedPayloads)
    chained(p);
  for (Span s : weakStreams)
    weakStream(s);
}

Span DiskReader::read(uint64_t address, uint64_t size) const {
  for (auto &s : segments)
    if (within(s.address, s.fileSize, address, size))
      return data.sub(s.fileOffset + (address - s.address), size);
  refuse("unmapped-image-address", hex(address) + "+" + hex(size));
}

uint64_t DiskReader::ptr(uint64_t address) const {
  auto bound = binds.find(address);
  if (bound != binds.end()) {
    const Binding &b = bound->second;
    auto e = image.exports.find(b.symbol);
    require(b.provider == image.installName && e != image.exports.end() && e->second.flags == 0,
            "bound-pointer-needs-symbolic-handling", [&] { return hex(address) + " " + b.symbol; });
    return base + e->second.value + static_cast<uint64_t>(b.addend);
  }
  auto r = rebases.find(address);
  return r != rebases.end() ? r->second : number(address);
}

void DiskReader::weakStream(Span stream) {
  auto rows = classicImports(stream, image, segments, BindStream::Weak);
  for (auto &row : rows) {
    require(row.bindType == 1 && row.ordinal == -3, "weak-coalescing-bind");
    auto previous = binds.find(*row.address);
    if (previous != binds.end())
      require(previous->second.symbol == row.symbol && previous->second.addend == row.addend,
              "weak-coalescing-disagrees");
    Binding binding{row.symbol, row.provider, row.addend, row.weak};
    require(!weakBindFields.count(*row.address) || (previous != binds.end() && previous->second == binding),
            "weak-coalescing-duplicate");
    binds[*row.address] = binding;
    weakBindFields.insert(*row.address);
  }
}

void DiskReader::chained(Span payload) {
  Span head = payload.sub(0, 28);
  uint32_t starts = head.u32(4);
  auto rows = chainedImports(payload, image);
  uint32_t segmentCount = payload.sub(starts, 4).u32(0);
  require(segmentCount == segments.size(), "chained-segment-count");
  Span offsets = payload.sub(static_cast<uint64_t>(starts) + 4, 4ull * segmentCount);
  for (uint32_t index = 0; index < segmentCount; index++) {
    uint32_t offset = offsets.u32(4ull * index);
    if (!offset)
      continue;
    uint64_t row = static_cast<uint64_t>(starts) + offset;
    Span info = payload.sub(row, 22);
    uint32_t size = info.u32(0);
    uint16_t pageSize = info.u16(4), format = info.u16(6);
    uint64_t segmentOffset = info.u64(8);
    uint32_t maxValid = info.u32(16);
    uint16_t pages = info.u16(20);
    require((format == 2 || format == 6) && (pageSize == 4096 || pageSize == 16384) && maxValid == 0,
            "chained-pointer-schema");
    payload.sub(row, size);
    require(size >= 22u + 2u * pages, "chained-page-starts-truncated");
    const SegmentRange &segment = segments[index];
    require(static_cast<Wide>(base) + segmentOffset == segment.address &&
                static_cast<uint64_t>(pages) * pageSize <= segment.size,
            "chained-segment-extent");
    for (uint32_t page = 0; page < pages; page++) {
      uint16_t start = payload.sub(row + 22 + page * 2ull, 2).u16(0);
      if (start == 65535)
        continue;
      require(start < pageSize && !(start & 0x8000), "chained-multi-start");
      Wide field = static_cast<Wide>(segment.address) + static_cast<uint64_t>(page) * pageSize + start;
      Wide limit = static_cast<Wide>(segment.address) + (static_cast<uint64_t>(page) + 1) * pageSize;
      while (true) {
        require(field + 8 <= limit && field <= UINT64_MAX - 8, "chained-pointer-outside-page");
        uint64_t at = static_cast<uint64_t>(field);
        require(!binds.count(at) && !rebases.count(at), "chained-pointer-duplicate");
        uint64_t word = number(at);
        if (word >> 63) {
          require(!((word >> 32) & 0x7ffff), "chained-bind-reserved-bits");
          uint64_t ordinal = word & 0xffffff;
          require(ordinal < rows.size(), "chained-bind-ordinal");
          const Import &i = rows[ordinal];
          binds[at] = Binding{i.symbol, i.provider, i.addend + static_cast<int64_t>((word >> 24) & 255), i.weak};
        } else {
          require(!((word >> 44) & 127), "chained-rebase-reserved-bits");
          uint64_t target = word & ((1ull << 36) - 1), high = (word >> 36) & 255;
          // DYLD_CHAINED_PTR_64 holds an unslid address, _OFFSET an offset from the image's base.
          Wide full = (static_cast<Wide>(target) + (format == 6 ? base : 0)) | (static_cast<Wide>(high) << 56);
          require(full <= UINT64_MAX, "chained-rebase-target-range");
          rebases[at] = static_cast<uint64_t>(full);
        }
        uint64_t delta = ((word >> 51) & 4095) * 4;
        if (!delta)
          break;
        require(delta >= 8, "chained-pointer-overlap");
        field += delta;
      }
    }
  }
}

void DiskReader::bindStream(Span stream) {
  std::optional<int64_t> ordinal;
  std::optional<std::string> symbol;
  std::optional<Wide> location;
  int64_t addend = 0;
  uint32_t type = 1;
  bool weak = false;
  auto provider = [&](int64_t o) -> std::string {
    switch (o) {
    case 0: return image.installName;
    case -1: return "SPECIAL:main-executable";
    case -2: return "SPECIAL:flat-lookup";
    case -3: return "SPECIAL:weak-lookup";
    }
    require(o >= 1 && static_cast<uint64_t>(o) <= image.dependencies.size(), "bind-ordinal");
    return image.dependencies[o - 1].path;
  };
  auto bind = [&] {
    require(type == 1 && location && symbol && !symbol->empty() && ordinal, "bind-state");
    require(*location <= UINT64_MAX, "unmapped-image-address");
    uint64_t at = static_cast<uint64_t>(*location);
    read(at, 8);
    Binding binding{*symbol, provider(*ordinal), addend, weak};
    auto old = binds.find(at);
    require(old == binds.end() || old->second == binding, "bind-location-conflict");
    binds[at] = binding;
    location = (*location + 8) & UINT64_MAX;
  };
  uint64_t pos = 0;
  while (pos < stream.size) {
    uint8_t byte = stream.data[pos++];
    unsigned op = byte & 240, imm = byte & 15;
    switch (op) {
    case 0x00:
      ordinal.reset(), symbol.reset(), location.reset();
      addend = 0, type = 1, weak = false;
      break;
    case 0x10: ordinal = imm; break;
    case 0x20: {
      uint64_t value = uleb(stream, pos);
      ordinal = value > static_cast<uint64_t>(INT64_MAX) ? INT64_MAX : static_cast<int64_t>(value);
      break;
    }
    case 0x30: ordinal = imm ? static_cast<int64_t>(imm) - 16 : 0; break;
    case 0x40: {
      require(!(imm & ~1u), "bind-symbol-flags");
      uint64_t end = 0;
      symbol = std::string(stream.cstring(pos, &end));
      pos = end;
      weak = imm & 1;
      break;
    }
    case 0x50: type = imm; break;
    case 0x60: addend = sleb(stream, pos); break;
    case 0x70: {
      require(imm < segments.size(), "bind-segment-ordinal");
      uint64_t delta = uleb(stream, pos);
      location = static_cast<Wide>(segments[imm].address) + delta;
      break;
    }
    case 0x80: {
      uint64_t delta = uleb(stream, pos);
      require(location.has_value(), "bind-advance-without-segment");
      location = (*location + delta) & UINT64_MAX;
      break;
    }
    case 0x90: bind(); break;
    case 0xa0: {
      bind();
      uint64_t delta = uleb(stream, pos);
      location = (*location + delta) & UINT64_MAX;
      break;
    }
    case 0xb0:
      bind();
      location = (*location + imm * 8) & UINT64_MAX;
      break;
    case 0xc0: {
      uint64_t count = uleb(stream, pos), skip = uleb(stream, pos);
      require(count <= 1000000, "bind-repeat-limit");
      for (uint64_t i = 0; i < count; i++) {
        bind();
        location = (*location + skip) & UINT64_MAX;
      }
      break;
    }
    default:
      refuse("bind-opcode", hex(op));
    }
  }
}

bool isInterpose(const Section &section, std::string_view segmentName) {
  return (section.flags & 255) == 0x0d || (section.name == "__interpose" && segmentName.substr(0, 6) == "__DATA");
}

namespace {

std::string trimmedName(Span raw16) { // bytes.rstrip(b'\0')
  std::string_view text = raw16.text();
  while (!text.empty() && text.back() == '\0')
    text.remove_suffix(1);
  return std::string(text);
}

std::map<uint64_t, uint64_t> classicRebases(Span data, const Provider &image) {
  std::map<uint64_t, uint64_t> result;
  std::optional<uint32_t> segment, kind;
  std::optional<Wide> offset;
  auto rebase = [&] {
    require(kind && *kind == 1 && segment && offset, "classic-rebase-state");
    const Segment &s = image.segments[*segment];
    require(*offset + 8 <= s.fileSize, "classic-rebase-outside-segment");
    uint64_t field = s.address + static_cast<uint64_t>(*offset);
    require(!result.count(field), "classic-rebase-duplicate");
    result[field] = image.data.u64(s.fileOffset + static_cast<uint64_t>(*offset));
    offset = *offset + 8;
  };
  uint64_t pos = 0;
  while (pos < data.size) {
    uint8_t byte = data.data[pos++];
    unsigned op = byte & 240, imm = byte & 15;
    if (op == 0) {
      require(imm == 0 && data.from(pos).zero(), "rebase-done-malformed");
      return result;
    }
    if (op == 0x10) {
      kind = imm;
    } else if (op == 0x20) {
      require(imm < image.segments.size(), "rebase-segment");
      segment = imm;
      offset = uleb(data, pos);
    } else if (op == 0x30 || op == 0x40) {
      require(offset.has_value(), "rebase-advance-without-segment");
      uint64_t delta = op == 0x30 ? uleb(data, pos) : imm * 8;
      offset = *offset + delta;
    } else if (op == 0x50 || op == 0x60) {
      uint64_t count = op == 0x50 ? imm : uleb(data, pos);
      require(count <= 2000000, "rebase-limit");
      for (uint64_t i = 0; i < count; i++)
        rebase();
    } else if (op == 0x70) {
      rebase();
      offset = *offset + uleb(data, pos);
    } else if (op == 0x80) {
      uint64_t count = uleb(data, pos), skip = uleb(data, pos);
      require(count <= 2000000, "rebase-limit");
      for (uint64_t i = 0; i < count; i++) {
        rebase();
        offset = *offset + skip;
      }
    } else {
      refuse("rebase-opcode", hex(op));
    }
  }
  refuse("rebase-stream-without-done");
}

uint64_t narrow(Wide value, const char *reason) {
  require(value <= UINT64_MAX, reason);
  return static_cast<uint64_t>(value);
}

Split decodeSplit(Span data, const Provider &image) {
  require(data.size > 0, "split-info-empty");
  Split split;
  if (data.data[0] != 127) {
    uint64_t pos = 0;
    while (pos < data.size && data.data[pos]) {
      uint32_t kind = data.data[pos++];
      require(kind == 1 || kind == 2, "split-v1-kind");
      Wide offset = 0;
      while (true) {
        uint64_t delta = uleb(data, pos);
        if (!delta)
          break;
        offset += delta;
        uint32_t width = kind == 1 ? 4 : 8;
        uint64_t field = narrow(static_cast<Wide>(image.base) + offset, "split-v1-reference-outside-text");
        require(image.segment(field, width).index == 0, "split-v1-reference-outside-text");
        image.fileOffset(field, width);
        split.entries.push_back({kind, field, width});
      }
    }
    require(pos < data.size && data.data[pos] == 0 && data.from(pos).zero(), "split-v1-unterminated");
    split.format = "v1";
    return split;
  }
  uint64_t pos = 1;
  uint64_t groups = uleb(data, pos);
  require(groups <= 100000, "split-v2-group-limit");
  struct Row {
    uint64_t address, size;
    uint32_t segment;
  };
  std::vector<Row> rows{{image.base, image.segments[0].size, 0}};
  for (auto &s : image.sections)
    rows.push_back({s.address, s.size, s.segment});
  for (uint64_t g = 0; g < groups; g++) {
    uint64_t source = uleb(data, pos), target = uleb(data, pos), count = uleb(data, pos);
    require(source < rows.size() && target < rows.size() && count <= 1000000, "split-v2-section-or-count");
    Wide targetOffset = 0;
    for (uint64_t i = 0; i < count; i++) {
      targetOffset += uleb(data, pos);
      uint64_t kinds = uleb(data, pos);
      require(kinds <= 100000, "split-v2-kind-limit");
      for (uint64_t k = 0; k < kinds; k++) {
        uint64_t kind = uleb(data, pos), references = uleb(data, pos);
        require((kind == 1 || kind == 2 || kind == 3 || kind == 4 || kind == 12) && references <= 1000000,
                "split-v2-kind-or-count");
        Wide sourceOffset = 0;
        for (uint64_t r = 0; r < references; r++) {
          sourceOffset += uleb(data, pos);
          uint32_t width = (kind == 2 || kind == 4) ? 8 : 4;
          require(sourceOffset + width <= rows[source].size, "split-v2-source-outside-section");
          Wide targetAddress = static_cast<Wide>(rows[target].address) + targetOffset;
          const Segment &segment = image.segments[rows[target].segment];
          // An unwind sentinel may be one past the end of __text, inside the segment's padding.
          require(segment.address <= targetAddress && targetAddress <= static_cast<Wide>(segment.address) + segment.size,
                  "split-v2-target-outside-segment");
          uint64_t field = narrow(static_cast<Wide>(rows[source].address) + sourceOffset, "split-v2-source-outside-section");
          image.fileOffset(field, width);
          split.entries.push_back({static_cast<uint32_t>(kind), field, width, rows[source].segment,
                                   rows[target].segment, narrow(targetAddress, "split-v2-target-outside-segment")});
        }
      }
    }
  }
  require(data.from(pos).zero(), "split-v2-trailing-bytes");
  split.format = "v2";
  return split;
}

std::vector<InterposeTuple> interposeTuples(const Provider &image) {
  std::vector<InterposeTuple> rows;
  for (auto &section : image.sections) {
    if (!isInterpose(section, image.segments[section.segment].name))
      continue;
    require(section.size % 16 == 0 && section.size, "interpose-section-not-whole-tuples");
    for (uint64_t field = section.address; field < section.address + section.size; field += 16) {
      auto replacement = image.rebases.find(field);
      auto binding = image.reader.binds.find(field + 8);
      require(replacement != image.rebases.end() && replacement->second && !image.reader.binds.count(field) &&
                  binding != image.reader.binds.end() && !image.rebases.count(field + 8),
              "interpose-tuple-not-rebase-and-bind", [&] { return image.key + " " + hex(field); });
      require(image.segment(replacement->second).initial & 4, "interpose-replacement-not-code");
      require(binding->second.addend == 0, "interpose-original-with-addend");
      rows.push_back({field, replacement->second, binding->second});
    }
  }
  std::set<std::string_view> originals;
  for (auto &row : rows)
    require(originals.insert(row.original.symbol).second, "original-interposed-twice-in-one-image");
  return rows;
}

} // namespace

Provider::Provider(std::string k, Span file, std::string c) : Provider(std::move(k), file, std::move(c), x86Slice(file)) {}

Provider::Provider(std::string k, Span file, std::string c, Slice slice)
    : key(std::move(k)), canonical(std::move(c)), containerOffset(slice.offset), data(file.sub(slice.offset, slice.size)),
      reader(data, data.u32(12) == 8 ? std::optional<std::string>(canonical) : std::nullopt) {
  std::optional<std::string> bundlePath;
  if (data.u32(12) == 8)
    bundlePath = canonical;
  require(reader.image.installName == canonical, "provider-identity-not-canonical", [&] { return key; });
  {
    ImportTable table = readImports(data, std::nullopt, bundlePath);
    image = std::move(table.image);
    importRows = std::move(table.rows);
    importInfo = std::move(table.info);
  }
  uint32_t count = data.u32(16), size = data.u32(20);
  uint64_t pos = 32;
  std::vector<Span> splits, rebaseStreams;
  for (uint32_t n = 0; n < count; n++) {
    uint32_t cmd = data.u32(pos), length = data.u32(pos + 4);
    Span raw = data.sub(pos, length);
    commands.push_back({cmd, pos, length});
    if (cmd == LC_SEGMENT_64) {
      uint32_t index = static_cast<uint32_t>(segments.size());
      uint64_t vm = raw.u64(24), vs = raw.u64(32), off = raw.u64(40), fs = raw.u64(48);
      uint32_t maximum = raw.u32(56), initial = raw.u32(60), sectionCount = raw.u32(64);
      std::string name = trimmedName(raw.sub(8, 16));
      for (unsigned char ch : name)
        require(ch < 0x80, "segment-name-not-ascii");
      require(vm % PAGE == 0 && off % PAGE == 0 && vs > 0 && fs <= vs, "provider-segment-alignment-or-extent");
      require((initial & ~maximum) == 0 && (initial == 1 || initial == 3 || initial == 5) &&
                  (maximum == 1 || maximum == 3 || maximum == 5 || maximum == 7),
              "provider-segment-protection");
      add(vm, vs);
      segments.push_back({index, name, pos, vm, vs, off, fs, maximum, initial});
      require(length == 72 + 80ull * sectionCount, "section-count-and-command-size");
      for (uint32_t i = 0; i < sectionCount; i++) {
        uint64_t at = pos + 72 + 80ull * i;
        Span row = data.sub(at, 80);
        uint64_t sva = row.u64(32), ssize = row.u64(40);
        uint32_t soff = row.u32(48), alignment = row.u32(52), reloff = row.u32(56), nreloc = row.u32(60),
                 flags = row.u32(64);
        require(vm <= sva && sva <= vm + vs && ssize <= vm + vs - sva, "section-outside-segment");
        require(alignment <= 31 && sva % (1ull << alignment) == 0, "section-alignment");
        require(reloff == 0 && nreloc == 0, "section-relocations");
        if (!isZerofill(flags) && ssize)
          require(off <= soff && soff + ssize <= off + fs, "section-file-range-outside-segment");
        std::string sectionName(row.fixedName(0, 16));
        for (unsigned char ch : sectionName)
          require(ch < 0x80, "section-name-not-ascii");
        sections.push_back({static_cast<uint32_t>(sections.size()) + 1, index, sectionName, sva, ssize, soff, flags,
                            alignment, at});
      }
    } else if (cmd == LC_DYLD_INFO || cmd == LC_DYLD_INFO_ONLY) {
      if (raw.u32(12))
        rebaseStreams.push_back(data.sub(raw.u32(8), raw.u32(12)));
      static const char *kinds[] = {"rebase", "bind", "weak_bind", "lazy_bind", "exports"};
      for (unsigned i = 0; i < 5; i++)
        if (raw.u32(12 + 8 * i))
          linkedit.push_back({kinds[i], raw.u32(8 + 8 * i), raw.u32(12 + 8 * i)});
    } else if (cmd == LC_CODE_SIGNATURE || cmd == LC_SEGMENT_SPLIT_INFO || cmd == LC_FUNCTION_STARTS ||
               cmd == LC_DATA_IN_CODE || cmd == LC_DYLD_EXPORTS_TRIE || cmd == LC_DYLD_CHAINED_FIXUPS) {
      uint32_t off = raw.u32(8), n2 = raw.u32(12);
      Span payload = data.sub(off, n2);
      linkedit.push_back({hex(cmd), off, n2});
      if (cmd == LC_SEGMENT_SPLIT_INFO)
        splits.push_back(payload);
    } else if (cmd == LC_SYMTAB) {
      uint32_t off = raw.u32(8), symbols = raw.u32(12), strings = raw.u32(16), n2 = raw.u32(20);
      data.sub(off, symbols * 16ull);
      data.sub(strings, n2);
      linkedit.push_back({"nlist_64", off, symbols * 16ull});
      linkedit.push_back({"strings", strings, n2});
    } else if (cmd == LC_DYSYMTAB) {
      Span fields = raw.sub(8, 72);
      static const struct {
        unsigned at, width;
        const char *kind;
      } tables[] = {{6, 8, "toc"},           {8, 56, "modules"},
                    {10, 4, "external_refs"}, {12, 4, "indirect_symbols"},
                    {14, 8, "external_relocations"}, {16, 8, "local_relocations"}};
      for (auto &t : tables) {
        uint32_t off = fields.u32(4 * t.at), n2 = fields.u32(4 * t.at + 4);
        if (n2) {
          data.sub(off, static_cast<uint64_t>(n2) * t.width);
          linkedit.push_back({t.kind, off, static_cast<uint64_t>(n2) * t.width});
          require(t.at != 14 && t.at != 16, "classic-relocation-table");
        }
      }
    }
    pos += length;
  }
  require(pos == 32ull + size && splits.size() <= 1, "provider-command-or-split-count");
  unsigned texts = 0;
  for (auto &s : segments)
    texts += s.name == "__TEXT";
  require(texts == 1 && !segments.empty() && segments[0].name == "__TEXT" && segments[0].fileOffset == 0,
          "first-segment-not-text");
  require(segments.back().name == "__LINKEDIT" && segments.back().initial == 1, "last-segment-not-read-only-linkedit");
  for (size_t i = 0; i + 1 < segments.size(); i++)
    require(segments[i].address + segments[i].size <= segments[i + 1].address, "provider-segments-overlap-or-unordered");
  base = segments[0].address;
  if (!splits.empty())
    split = decodeSplit(splits[0], *this);
  rebases = reader.rebases;
  for (Span stream : rebaseStreams)
    for (auto &[field, target] : classicRebases(stream, *this)) {
      require(!rebases.count(field), "rebase-field-duplicate");
      rebases[field] = target;
    }
  // Classic weak coalescing may supersede a local weak-definition rebase.
  for (uint64_t field : reader.weakBindFields) {
    auto r = rebases.find(field);
    if (r == rebases.end())
      continue;
    const Binding &binding = reader.binds.at(field);
    auto e = image.exports.find(binding.symbol);
    require(e != image.exports.end() && (e->second.flags == 0 || e->second.flags == 4) &&
                r->second == base + e->second.value + static_cast<uint64_t>(binding.addend),
            "weak-coalescing-rebase-without-local-definition");
    rebases.erase(r);
  }
  for (auto &row : importRows) {
    if (!row.lazy || !row.address)
      continue;
    auto r = rebases.find(*row.address);
    if (r == rebases.end() || !reader.binds.count(*row.address))
      continue;
    bool stub = false;
    for (auto &s : segments)
      stub = stub || ((s.initial & 4) && s.address <= r->second && r->second - s.address < s.size);
    require(stub, "lazy-bind-rebase-not-a-stub");
    rebases.erase(r);
  }
  for (auto &entry : rebases) {
    uint64_t field = entry.first, target = entry.second;
    require(!reader.binds.count(field), "field-is-bind-and-rebase");
    segment(field, 8);
    bool inside = target == 0;
    for (auto &s : segments)
      inside = inside || (s.address <= (target & ~7ull) && (target & ~7ull) - s.address < s.size);
    require(inside, "rebase-target-outside-provider", [&] { return key + " " + hex(field) + "->" + hex(target); });
  }
  interpose = interposeTuples(*this);
  // dyld ignores __interpose in a cache image: the tuples become cache patches and their own fields get no fixup.
  std::set<uint64_t> tupleFields;
  for (auto &t : interpose)
    tupleFields.insert(t.field), tupleFields.insert(t.field + 8);
  std::set<uint64_t> fields;
  for (auto &[field, _] : rebases)
    fields.insert(field);
  for (auto &[field, _] : reader.binds)
    fields.insert(field);
  for (uint64_t field : fields)
    if (!tupleFields.count(field))
      fixupFields.push_back(field);
  for (uint64_t field : fixupFields)
    require(field % 4 == 0, "chain-field-unaligned");
  for (size_t i = 0; i + 1 < fixupFields.size(); i++)
    require(fixupFields[i] + 8 <= fixupFields[i + 1], "pointer-fixups-overlap");
}

const Segment &Provider::segment(uint64_t address, uint64_t size) const {
  const Segment *found = nullptr;
  unsigned matches = 0;
  for (auto &s : segments)
    if (within(s.address, s.size, address, size))
      found = &s, matches++;
  require(matches == 1, "provider-address-without-unique-segment", [&] { return hex(address) + "+" + hex(size); });
  return *found;
}

uint64_t Provider::fileOffset(uint64_t address, uint64_t size) const {
  const Segment &s = segment(address, size);
  require(address - s.address + size <= s.fileSize, "provider-address-without-file-bytes");
  return s.fileOffset + (address - s.address);
}

} // namespace cache
