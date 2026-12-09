#include "macho.h"
#include <algorithm>
#include <set>

namespace cache {


static size_t characters(std::string_view s) {
  size_t n = 0;
  for (unsigned char c : s)
    n += (c & 0xc0) != 0x80;
  return n;
}

Slice x86Slice(Span data) {
  uint32_t magic = data.be32(0);
  if (magic == 0xcffaedfe)
    return {0, data.size, {}};
  require(magic == 0xcafebabe || magic == 0xcafebabf, "macho-container");
  uint32_t count = data.be32(4);
  require(count > 0 && count <= 64, "universal-slice-count");
  uint64_t width = magic == 0xcafebabe ? 20 : 32;
  uint64_t tableEnd = 8 + count * width;
  data.sub(0, tableEnd);
  Slice result{0, 0, {}};
  unsigned selected = 0;
  for (uint32_t i = 0; i < count; i++) {
    uint64_t at = 8 + i * width;
    uint32_t cpu = data.be32(at), sub = data.be32(at + 4);
    uint64_t offset, size;
    uint32_t align;
    if (width == 20) {
      offset = data.be32(at + 8), size = data.be32(at + 12), align = data.be32(at + 16);
    } else {
      offset = data.be64(at + 8), size = data.be64(at + 16), align = data.be32(at + 24);
      require(data.be32(at + 28) == 0, "universal-reserved");
    }
    require(align <= 30 && offset % (1ull << align) == 0, "universal-slice-alignment");
    require(offset >= tableEnd && size >= 32, "universal-slice-short-or-in-table");
    data.sub(offset, size);
    for (auto &[p, n] : result.all)
      require(!(offset < p + n && p < offset + size), "universal-slices-overlap");
    result.all.emplace_back(offset, size);
    if (cpu == 0x1000007 && sub == 3) {
      selected++;
      result.offset = offset, result.size = size;
    }
  }
  require(selected == 1, "need-one-x86-64-slice");
  return result;
}

std::vector<LoadCommand> cachedCommands(const Family &family, uint64_t address) {
  Span header = family.read(address, 32);
  uint32_t kind = header.u32(12), count = header.u32(16), size = header.u32(20);
  require(header.u32(0) == 0xfeedfacf && header.u32(4) == 0x1000007 && header.u32(8) == 3 &&
              (kind == 6 || kind == 7 || kind == 8),
          "cached-macho");
  Span body = family.read(add(address, 32), size);
  std::vector<LoadCommand> result;
  uint64_t pos = 0;
  for (uint32_t i = 0; i < count; i++) {
    Span head = body.sub(pos, 8);
    uint32_t cmd = head.u32(0), length = head.u32(4);
    require(length >= 8 && length % 8 == 0, "load-command-size");
    result.push_back({address + 32 + pos, cmd, body.sub(pos, length)});
    pos += length;
  }
  require(pos == body.size, "load-command-count");
  return result;
}

std::vector<LoadCommand> sliceCommands(Span slice) {
  uint32_t count = slice.u32(16), size = slice.u32(20);
  Span body = slice.sub(32, size);
  std::vector<LoadCommand> result;
  uint64_t pos = 0;
  for (uint32_t i = 0; i < count; i++) {
    Span head = body.sub(pos, 8);
    uint32_t cmd = head.u32(0), length = head.u32(4);
    require(length >= 8 && length % 8 == 0, "load-command-size");
    result.push_back({32 + pos, cmd, body.sub(pos, length)});
    pos += length;
  }
  require(pos == body.size, "load-command-count");
  return result;
}

std::vector<SectionRef> sectionsOf(const std::vector<LoadCommand> &commands) {
  std::vector<SectionRef> result;
  for (auto &c : commands) {
    if (c.cmd != LC_SEGMENT_64)
      continue;
    uint32_t count = c.raw.u32(64);
    require(c.raw.size == 72 + static_cast<uint64_t>(count) * 80, "section-command-size");
    for (uint32_t i = 0; i < count; i++) {
      Span row = c.raw.sub(72 + static_cast<uint64_t>(i) * 80, 80);
      result.push_back({std::string(row.fixedName(16, 16)), std::string(row.fixedName(0, 16)), row.u64(32),
                        row.u64(40)});
    }
  }
  return result;
}

namespace {

struct TrieWalk {
  Span data;
  TrieRules rules;
  Exports result;
  std::vector<uint64_t> ancestors;
  uint64_t visits = 0;

  void node(uint64_t offset, const std::string &name) {
    require(std::find(ancestors.begin(), ancestors.end(), offset) == ancestors.end(), "export-trie-cycle");
    require(ancestors.size() < 512 && characters(name) <= (rules == TrieRules::Disk ? 4096u : 65535u),
            "export-trie-depth-or-name");
    require(++visits <= 1000000, "export-trie-limit");
    ancestors.push_back(offset);
    uint64_t at = offset;
    uint64_t size = uleb(data, at);
    Span terminal = data.sub(at, size);
    if (size) {
      require(!name.empty() && !result.count(name), "export-name-empty-or-duplicate");
      uint64_t pos = 0;
      Export e;
      e.flags = uleb(terminal, pos);
      require(!(e.flags & ~0x3full) && (e.flags & 3) != 3, "export-flags");
      if (e.flags & 8) {
        require(rules == TrieRules::Disk ? e.flags == 8 : !(e.flags & ~12ull), "reexport-flags");
        e.ordinal = uleb(terminal, pos);
        uint64_t end = 0;
        e.importedName = std::string(terminal.cstring(pos, &end));
        pos = end;
      } else {
        e.value = uleb(terminal, pos);
        require((e.flags & 0x30) != 0x30, "resolver-and-variant");
        if (e.flags & 0x30)
          e.extra = uleb(terminal, pos);
      }
      require(pos == terminal.size, "export-terminal-leftover");
      result.emplace(name, std::move(e));
    }
    at += size;
    unsigned count = data.u8(at++);
    std::vector<std::pair<std::string_view, uint64_t>> children;
    for (unsigned i = 0; i < count; i++) {
      uint64_t next = 0;
      auto label = data.cstring(at, &next);
      at = next;
      uint64_t child = uleb(data, at);
      for (auto &[old, _] : children)
        require(label.substr(0, old.size()) != old, "export-trie-edge-shadowed");
      require(child < data.size, "export-trie-child-outside");
      children.emplace_back(label, child);
    }
    for (auto &[label, child] : children)
      node(child, name + std::string(label));
    ancestors.pop_back();
  }
};

void dylibUseRefused(Span command) { require(command.u32(12) != DYLIB_USE_MARKER, "dylib-use-command"); }

} // namespace

Exports readExportTrie(Span data, TrieRules rules) {
  if (data.size == 0)
    return {};
  TrieWalk walk{data, rules, {}, {}, 0};
  walk.node(0, "");
  return std::move(walk.result);
}

std::optional<uint64_t> trieFlags(Span data, std::string_view symbol) {
  uint64_t offset = 0;
  std::string_view rest = symbol;
  for (size_t step = 0; step <= symbol.size(); step++) {
    if (data.size == 0)
      return std::nullopt;
    uint64_t at = offset;
    uint64_t size = uleb(data, at);
    if (rest.empty()) {
      if (!size)
        return std::nullopt;
      uint64_t pos = 0;
      return uleb(data.sub(at, size), pos);
    }
    at = add(at, size);
    unsigned count = data.u8(at++);
    bool found = false;
    for (unsigned i = 0; i < count; i++) {
      uint64_t next = 0;
      auto label = data.cstring(at, &next);
      at = next;
      uint64_t child = uleb(data, at);
      if (!label.empty() && rest.substr(0, label.size()) == label) {
        rest.remove_prefix(label.size());
        offset = child;
        require(child < data.size, "export-trie-child-outside");
        found = true;
        break;
      }
    }
    if (!found)
      return std::nullopt;
  }
  refuse("export-trie-walk-did-not-end");
}

Image readDiskImage(Span data, const std::optional<std::string> &bundlePath) {
  require(data.size >= 32, "macho-short");
  uint32_t magic = data.be32(0);
  if (magic == 0xcafebabe || magic == 0xcafebabf) {
    uint32_t count = data.be32(4);
    uint64_t width = magic == 0xcafebabe ? 20 : 32;
    data.sub(8, mul(count, width));
    std::vector<std::pair<uint64_t, uint64_t>> choices;
    for (uint32_t i = 0; i < count; i++) {
      uint64_t at = 8 + i * width;
      uint64_t start = width == 20 ? data.be32(at + 8) : data.be64(at + 8);
      uint64_t length = width == 20 ? data.be32(at + 12) : data.be64(at + 16);
      data.sub(start, length);
      if (data.be32(at) == 0x1000007 && data.be32(at + 4) == 3)
        choices.emplace_back(start, length);
    }
    require(choices.size() == 1, "need-one-x86-64-slice");
    data = data.sub(choices[0].first, choices[0].second);
  }
  data.sub(0, 32);
  uint32_t kind = data.u32(12), count = data.u32(16), size = data.u32(20);
  bool bundle = kind == 8 && bundlePath && !bundlePath->empty() && (*bundlePath)[0] == '/';
  require(data.u32(0) == 0xfeedfacf && data.u32(4) == 0x1000007 && data.u32(8) == 3 && (kind == 6 || bundle),
          "expected-x86-64-dylib-or-named-bundle");
  Span commands = data.sub(32, size);
  Image image;
  std::vector<std::string> names;
  std::set<std::pair<uint32_t, uint32_t>> tries;
  std::vector<SegmentRange> segments;
  uint64_t offset = 0;
  for (uint32_t i = 0; i < count; i++) {
    Span head = commands.sub(offset, 8);
    uint32_t cmd = head.u32(0), length = head.u32(4);
    require(length >= 8 && length % 8 == 0, "load-command-size");
    Span command = commands.sub(offset, length);
    if (isDylibCommand(cmd)) {
      command.sub(0, 24);
      dylibUseRefused(command);
      uint32_t nameOffset = command.u32(8);
      require(nameOffset >= 24, "dylib-name-in-header");
      auto name = command.cstring(nameOffset);
      require(!name.empty(), "dylib-name-empty");
      if (cmd == LC_ID_DYLIB)
        names.emplace_back(name);
      else
        image.dependencies.push_back({std::string(name), cmd, std::nullopt});
    } else if (cmd == LC_DYLD_EXPORTS_TRIE) {
      require(length == 16, "exports-command-size");
      tries.emplace(command.u32(8), command.u32(12));
    } else if (cmd == LC_DYLD_INFO || cmd == LC_DYLD_INFO_ONLY) {
      require(length == 48, "dyld-info-command-size");
      if (command.u32(44))
        tries.emplace(command.u32(40), command.u32(44));
    } else if (cmd == LC_SEGMENT_64) {
      command.sub(0, 72);
      SegmentRange s{command.u64(24), command.u64(32), command.u64(40), command.u64(48)};
      data.sub(s.fileOffset, s.fileSize);
      segments.push_back(s);
    } else if (cmd == LC_SUB_FRAMEWORK) {
      // The umbrella name: link-time only, copied unchanged.
      require(length >= 12 && command.u32(8) >= 12, "sub-framework-command");
    } else if (cmd == 0x10 || cmd == 0x13 || cmd == 0x14 || cmd == 0x15 || cmd == 0x3a) {
      refuse("legacy-or-lazy-dylib-command");
    }
    offset += length;
  }
  require(offset == commands.size, "load-command-count");
  require(names.size() == (kind == 8 ? 0u : 1u), "install-name-count");
  require(tries.size() == 1, "export-trie-missing-or-conflicting");
  uint64_t base = 0;
  unsigned bases = 0;
  for (auto &s : segments)
    if (s.fileOffset == 0 && s.fileSize >= 32)
      base = s.address, bases++;
  require(bases == 1, "image-load-address-ambiguous");
  image.exports = readExportTrie(data.sub(tries.begin()->first, tries.begin()->second), TrieRules::Disk);
  for (auto &entry : image.exports) {
    const std::string &name = entry.first;
    const Export &e = entry.second;
    if (e.flags & 8) {
      require(e.ordinal >= 1 && e.ordinal <= image.dependencies.size(), "reexport-ordinal", [&] { return name; });
    } else if ((e.flags & 3) != 2) {
      bool mapped = false;
      // Python adds without a limit: a wrapped sum is outside every segment.
      uint64_t address;
      if (!__builtin_add_overflow(base, e.value, &address))
        for (auto &s : segments)
          mapped = mapped || (s.address <= address && address - s.address < s.size);
      require(mapped, "export-unmapped", [&] { return name; });
    }
  }
  image.installName = kind == 8 ? *bundlePath : names[0];
  return image;
}

namespace {

struct CachedLinkedit {
  std::vector<std::string> names;
  std::vector<Dependency> dependencies;
  std::set<std::pair<uint32_t, uint32_t>> tries;
  std::vector<SegmentRange> linkedit;
};

// The trie inside __LINKEDIT, by address. STRICT adds cached_image's command-size rules.
std::pair<uint64_t, uint64_t> trieRange(const CachedLinkedit &c) {
  require(c.linkedit.size() == 1 && c.tries.size() == 1, "cached-export-trie-ambiguous");
  uint64_t off = c.tries.begin()->first, length = c.tries.begin()->second;
  const SegmentRange &l = c.linkedit[0];
  require(l.fileOffset <= off && off + length <= add(l.fileOffset, l.fileSize), "cached-export-trie-outside-linkedit");
  return {l.address + off - l.fileOffset, length};
}

} // namespace

std::pair<uint64_t, uint64_t> cachedTrieRange(const Family &family, uint64_t address) {
  CachedLinkedit c;
  for (auto &command : cachedCommands(family, address)) {
    Span raw = command.raw;
    if (command.cmd == LC_SEGMENT_64 && raw.fixedName(8, 16) == "__LINKEDIT")
      c.linkedit.push_back({raw.u64(24), raw.u64(32), raw.u64(40), raw.u64(48)});
    else if (command.cmd == LC_DYLD_EXPORTS_TRIE)
      c.tries.emplace(raw.u32(8), raw.u32(12));
    else if (command.cmd == LC_DYLD_INFO || command.cmd == LC_DYLD_INFO_ONLY) {
      if (raw.u32(44))
        c.tries.emplace(raw.u32(40), raw.u32(44));
    }
  }
  return trieRange(c);
}

Image readCachedImage(const Family &family, uint64_t address) {
  CachedLinkedit c;
  for (auto &command : cachedCommands(family, address)) {
    Span raw = command.raw;
    uint32_t cmd = command.cmd;
    if (isDylibCommand(cmd)) {
      raw.sub(0, 24);
      uint32_t nameOffset = raw.u32(8), timestamp = raw.u32(12);
      std::optional<uint32_t> useFlags;
      if (timestamp == DYLIB_USE_MARKER) {
        require((cmd == LC_LOAD_DYLIB || cmd == LC_LOAD_WEAK_DYLIB) && nameOffset == 28, "cached-dylib-use-header");
        useFlags = raw.sub(24, 4).u32(0);
        require(!(*useFlags & ~15u), "cached-dylib-use-flags");
      } else {
        require(nameOffset >= 24, "dylib-name-in-header");
      }
      auto name = raw.cstring(nameOffset);
      if (cmd == LC_ID_DYLIB)
        c.names.emplace_back(name);
      else
        c.dependencies.push_back({std::string(name), cmd, useFlags});
    } else if (cmd == LC_SEGMENT_64 && raw.fixedName(8, 16) == "__LINKEDIT") {
      c.linkedit.push_back({raw.u64(24), raw.u64(32), raw.u64(40), raw.u64(48)});
    } else if (cmd == LC_DYLD_EXPORTS_TRIE) {
      require(raw.size == 16, "exports-command-size");
      c.tries.emplace(raw.u32(8), raw.u32(12));
    } else if (cmd == LC_DYLD_INFO || cmd == LC_DYLD_INFO_ONLY) {
      require(raw.size == 48, "dyld-info-command-size");
      if (raw.u32(44))
        c.tries.emplace(raw.u32(40), raw.u32(44));
    }
  }
  require(c.names.size() == 1 && c.linkedit.size() == 1, "cached-identity-or-linkedit-ambiguous");
  require(c.tries.size() == 1, "export-trie-missing-or-conflicting");
  auto [trieAddress, trieSize] = trieRange(c);
  Image image;
  image.installName = c.names[0];
  image.dependencies = std::move(c.dependencies);
  image.exports = readExportTrie(family.read(trieAddress, trieSize), TrieRules::Cached);
  for (auto &entry : image.exports)
    if (entry.second.flags & 8)
      require(entry.second.ordinal >= 1 && entry.second.ordinal <= image.dependencies.size(), "reexport-ordinal",
              [&] { return entry.first; });
  return image;
}

std::string importProvider(const Image &image, int64_t ordinal) {
  switch (ordinal) {
  case 0: return image.installName;
  case -1: return "SPECIAL:main-executable";
  case -2: return "SPECIAL:flat-lookup";
  case -3: return "SPECIAL:weak-lookup";
  }
  require(ordinal >= 1 && static_cast<uint64_t>(ordinal) <= image.dependencies.size(), "import-library-ordinal",
          [&] { return std::to_string(ordinal); });
  return image.dependencies[ordinal - 1].path;
}

std::vector<Import> chainedImports(Span payload, const Image &image) {
  Span head = payload.sub(0, 28);
  uint32_t version = head.u32(0), imports = head.u32(8), symbols = head.u32(12), count = head.u32(16),
           format = head.u32(20), symbolFormat = head.u32(24);
  require(version == 0 && format >= 1 && format <= 3 && symbolFormat == 0, "chained-import-schema");
  require(count <= 1000000, "chained-import-count");
  uint64_t width = format == 1 ? 4 : format == 2 ? 8 : 16;
  require(imports >= 28 && imports + count * width <= symbols && symbols <= payload.size, "chained-import-extents");
  payload.sub(imports, count * width);
  std::vector<Import> result;
  result.reserve(count);
  for (uint32_t index = 0; index < count; index++) {
    uint64_t offset = imports + index * width;
    int64_t ordinal, addend = 0;
    bool weak;
    uint64_t nameOffset;
    if (format != 3) {
      uint32_t word = payload.u32(offset);
      ordinal = word & 255, weak = word & 256, nameOffset = word >> 9;
      if (ordinal > 240)
        ordinal -= 256;
      if (format == 2)
        addend = payload.i32(offset + 4);
    } else {
      uint64_t word = payload.u64(offset);
      addend = payload.i64(offset + 8);
      ordinal = word & 65535, weak = word & 65536, nameOffset = word >> 32;
      require(((word >> 17) & 0x7fff) == 0, "chained-import-reserved-bits");
      if (ordinal > 65520)
        ordinal -= 65536;
    }
    auto name = payload.cstring(symbols + nameOffset);
    require(!name.empty(), "import-name-empty");
    result.push_back({std::string(name), ordinal, importProvider(image, ordinal), weak, false, addend, 1, "chained",
                      std::nullopt, index});
  }
  return result;
}

std::vector<Import> classicImports(Span data, const Image &image, const std::vector<SegmentRange> &segments,
                                   BindStream stream, std::vector<std::string> *definitions) {
  const char *source = stream == BindStream::Bind ? "bind" : stream == BindStream::Lazy ? "lazy" : "weak";
  std::vector<Import> rows;
  std::optional<int64_t> ordinal;
  std::optional<std::string> symbol;
  std::optional<uint64_t> segment, delta;
  int64_t addend = 0;
  uint32_t kind = 1;
  bool weak = false;
  if (stream == BindStream::Weak)
    ordinal = -3;
  auto bind = [&] {
    require(ordinal && symbol && !symbol->empty() && segment && delta, "classic-bind-state");
    require(kind >= 1 && kind <= 3, "classic-bind-type");
    const SegmentRange &s = segments[*segment];
    require(within(0, std::min(s.size, s.fileSize), *delta, kind == 1 ? 8 : 4), "classic-bind-outside-segment");
    rows.push_back({*symbol, *ordinal, importProvider(image, *ordinal), weak, stream == BindStream::Lazy, addend,
                    kind, source, s.address + *delta, std::nullopt});
    require(rows.size() <= 2000000, "classic-bind-limit");
    delta = *delta + 8;
  };
  uint64_t pos = 0;
  while (pos < data.size) {
    uint8_t byte = data.data[pos++];
    unsigned op = byte & 240, imm = byte & 15;
    switch (op) {
    case 0x00:
      require(imm == 0, "bind-done-opcode");
      if (stream != BindStream::Lazy) {
        require(data.from(pos).zero(), "data-after-bind-done");
        return rows;
      }
      ordinal.reset(), symbol.reset(), segment.reset(), delta.reset();
      addend = 0, kind = 1, weak = false;
      break;
    case 0x10: ordinal = imm; break;
    case 0x20: {
      uint64_t value = uleb(data, pos);
      ordinal = value > static_cast<uint64_t>(INT64_MAX) ? INT64_MAX : static_cast<int64_t>(value);
      break;
    }
    case 0x30: ordinal = imm ? static_cast<int64_t>(imm) - 16 : 0; break;
    case 0x40: {
      require(!(imm & ~9u), "bind-symbol-flags");
      uint64_t end = 0;
      symbol = std::string(data.cstring(pos, &end));
      pos = end;
      require(!symbol->empty(), "bind-symbol-empty");
      weak = imm & 1;
      if (imm & 8) {
        require(stream == BindStream::Weak, "nonweak-definition-outside-weak-stream");
        if (definitions)
          definitions->push_back(*symbol);
      }
      break;
    }
    case 0x50: kind = imm; break;
    case 0x60: addend = sleb(data, pos); break;
    case 0x70:
      require(imm < segments.size(), "bind-segment-ordinal");
      segment = imm;
      delta = uleb(data, pos);
      break;
    case 0x80: {
      uint64_t skip = uleb(data, pos);
      require(delta.has_value(), "bind-advance-without-segment");
      delta = *delta + skip;
      break;
    }
    case 0x90:
      require(imm == 0, "do-bind-immediate");
      bind();
      break;
    case 0xa0: {
      require(imm == 0, "do-bind-immediate");
      bind();
      delta = *delta + uleb(data, pos);
      break;
    }
    case 0xb0:
      bind();
      delta = *delta + imm * 8;
      break;
    case 0xc0: {
      require(imm == 0, "do-bind-immediate");
      uint64_t count = uleb(data, pos), skip = uleb(data, pos);
      require(count <= 2000000, "classic-bind-limit");
      for (uint64_t i = 0; i < count; i++) {
        bind();
        delta = *delta + skip;
      }
      break;
    }
    default:
      refuse("classic-bind-opcode", hex(op));
    }
  }
  // A complete opcode at the end of the declared bytes also ends the stream.
  return rows;
}

ImportTable readImports(Span file, const std::optional<std::string> &canonicalInstallName,
                        const std::optional<std::string> &bundlePath) {
  Slice slice = x86Slice(file);
  Span data = file.sub(slice.offset, slice.size);
  ImportTable table;
  table.image = readDiskImage(data, bundlePath);
  if (canonicalInstallName)
    table.image.installName = *canonicalInstallName;
  Span head = data.sub(16, 8);
  uint32_t count = head.u32(0), commandSize = head.u32(4);
  Span body = data.sub(32, commandSize);
  std::vector<SegmentRange> segments;
  std::vector<std::pair<BindStream, Span>> streams;
  std::vector<Span> chained;
  unsigned classic = 0;
  uint64_t pos = 0;
  for (uint32_t i = 0; i < count; i++) {
    Span h = body.sub(pos, 8);
    uint32_t cmd = h.u32(0), length = h.u32(4);
    require(length >= 8 && length % 8 == 0, "load-command-size");
    Span row = body.sub(pos, length);
    if (cmd == LC_SEGMENT_64) {
      Span s = row.sub(24, 32);
      segments.push_back({s.u64(0), s.u64(8), s.u64(16), s.u64(24)});
    } else if (cmd == LC_DYLD_INFO || cmd == LC_DYLD_INFO_ONLY) {
      classic++;
      require(length == 48, "dyld-info-command-size");
      const std::pair<unsigned, BindStream> kinds[] = {
          {16, BindStream::Bind}, {24, BindStream::Weak}, {32, BindStream::Lazy}};
      for (auto &[at, kind] : kinds)
        if (row.u32(at + 4))
          streams.emplace_back(kind, data.sub(row.u32(at), row.u32(at + 4)));
    } else if (cmd == LC_DYLD_CHAINED_FIXUPS) {
      require(length == 16, "chained-fixups-command-size");
      chained.push_back(data.sub(row.u32(8), row.u32(12)));
    }
    pos += length;
  }
  require(pos == body.size, "load-command-count");
  require(chained.size() + classic == 1, "import-format-missing-or-conflicting");
  for (auto &[kind, stream] : streams) {
    auto rows = classicImports(stream, table.image, segments, kind, &table.info.nonweakDefinitions);
    std::move(rows.begin(), rows.end(), std::back_inserter(table.rows));
  }
  for (Span payload : chained) {
    auto rows = chainedImports(payload, table.image);
    std::move(rows.begin(), rows.end(), std::back_inserter(table.rows));
  }
  table.info.format = chained.empty() ? "classic" : "chained";
  table.info.importRecords = table.rows.size();
  table.info.sliceOffset = slice.offset;
  table.info.sliceSize = data.size;
  return table;
}

} // namespace cache
