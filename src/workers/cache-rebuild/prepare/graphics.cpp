#include "plan.h"
#include "../core/files.h"
#include <algorithm>

namespace prepare {

namespace {

struct Record {
  uint32_t command;
  uint64_t offset, size;
  std::string name;
  bool hasName = false;
};

struct Layout {
  uint64_t sliceOffset, sliceSize, commandEnd, firstPayload, paddingEnd;
  std::vector<Record> records;
  Record identity;
};

// bytes.rstrip(b"\0") == NAME for a 16-byte name field.
bool named(Span field, std::string_view name) {
  return field.size >= name.size() && field.text().substr(0, name.size()) == name && field.from(name.size()).zero();
}

Layout inspect(Span data) {
  Slice slice = x86Slice(data);
  Span image = data.sub(slice.offset, slice.size);
  Span head = image.sub(0, 32);
  uint32_t count = head.u32(16), size = head.u32(20);
  require(head.u32(0) == 0xfeedfacf && head.u32(4) == 0x1000007 && head.u32(8) == 3 && head.u32(12) == 6,
          "graphics-needs-plain-x86-64-dylib");
  require(head.u32(28) == 0 && count > 0 && count <= 4096, "graphics-macho-header");
  uint64_t end = 32ull + size;
  image.sub(32, size);
  Layout layout{slice.offset, slice.size, end, 0, 0, {}, {}};
  std::vector<uint64_t> payload;
  unsigned identities = 0, signatures = 0;
  uint64_t pos = 32;
  for (uint32_t i = 0; i < count; i++) {
    Span h = image.sub(pos, 8);
    uint32_t cmd = h.u32(0), n = h.u32(4);
    require(n >= 8 && n % 8 == 0 && pos + n <= end, "graphics-command-bounds");
    Span raw = image.sub(pos, n);
    Record r{cmd, pos, n, {}, false};
    if (isDylibCommand(cmd)) {
      require(n >= 24, "dylib-command-short");
      require(raw.u32(8) == 24 && raw.u32(12) != DYLIB_USE_MARKER, "dylib-name-encoding");
      uint64_t finish = 0;
      auto name = raw.cstring(24, &finish);
      require(!name.empty() && raw.from(finish).zero(), "dylib-name-or-padding");
      r.name = std::string(name), r.hasName = true;
      if (cmd == LC_ID_DYLIB)
        layout.identity = r, identities++;
    } else if (cmd == LC_SEGMENT_64) {
      require(n >= 72, "segment-short");
      uint64_t off = raw.u64(40), fs = raw.u64(48);
      uint32_t sections = raw.u32(64);
      require(n == 72 + 80ull * sections, "segment-section-count");
      image.sub(off, fs);
      if (fs && off)
        payload.push_back(off);
      for (uint32_t s = 0; s < sections; s++) {
        uint64_t at = 72 + 80ull * s;
        uint64_t ss = raw.u64(at + 40);
        uint32_t so = raw.u32(at + 48), ro = raw.u32(at + 56), nrel = raw.u32(at + 60), sf = raw.u32(at + 64);
        if (ss && !isZerofill(sf)) {
          image.sub(so, ss);
          payload.push_back(so);
        }
        if (nrel) {
          image.sub(ro, nrel * 8ull);
          payload.push_back(ro);
        }
      }
    } else if (cmd == LC_CODE_SIGNATURE) {
      require(n == 16, "signature-command");
      image.sub(raw.u32(8), raw.u32(12));
      if (raw.u32(12))
        payload.push_back(raw.u32(8));
      signatures++;
    }
    layout.records.push_back(r);
    pos += n;
  }
  require(pos == end && identities == 1 && !payload.empty(), "graphics-identity-or-payload");
  layout.firstPayload = *std::min_element(payload.begin(), payload.end());
  require(layout.firstPayload >= end, "header-padding-not-bounded");
  // Bytes nobody references may remain after the commands; they are kept.
  layout.paddingEnd = layout.firstPayload;
  for (uint64_t i = end; i < layout.firstPayload; i++)
    if (image.data[i]) {
      layout.paddingEnd = i;
      break;
    }
  require(signatures <= 1, "multiple-signatures");
  return layout;
}

} // namespace

std::pair<std::string, json::Value> normalizeGraphics(Span data, const std::string &sha256, const std::string &expectedName,
                                                      const std::string &canonicalPath) {
  require(Sha256::hexOf(data) == sha256, "graphics-source-hash");
  Layout before = inspect(data);
  require(before.identity.name == expectedName, "graphics-install-name");
  require(!canonicalPath.empty() && canonicalPath[0] == '/' && canonicalPath.find('\0') == std::string::npos,
          "canonical-path-not-absolute");
  uint64_t base = before.sliceOffset;
  std::string commands;
  json::Array changed;
  uint32_t kept = 0;
  for (auto &r : before.records) {
    Span raw = data.sub(base + r.offset, r.size);
    if (r.command == LC_CODE_SIGNATURE)
      continue;
    if (r.command == LC_SEGMENT_64 && named(raw.sub(8, 16), "dsce.bs.names")) {
      bool empty = raw.u64(32) == 0 && raw.u64(48) == 0;
      for (uint32_t i = 0; i < raw.u32(64); i++)
        empty = empty && raw.u64(72 + 80ull * i + 40) == 0 && raw.u32(72 + 80ull * i + 60) == 0;
      require(empty, "extractor-marker-segment-not-empty");
      // Only __LINKEDIT may follow the extractor's marker: no loaded data moves.
      std::vector<const Record *> later;
      for (auto &x : before.records)
        if (x.command == LC_SEGMENT_64 && x.offset > r.offset)
          later.push_back(&x);
      require(later.size() == 1 && named(data.sub(base + later[0]->offset + 8, 16), "__LINKEDIT"),
              "extractor-marker-before-loaded-segment");
      for (auto &x : before.records)
        require(x.command != LC_SEGMENT_SPLIT_INFO && x.command != LC_DYLD_CHAINED_FIXUPS,
                "extractor-marker-needs-ordinal-rewrite");
      uint64_t firstSection = 1;
      for (auto &x : before.records)
        if (x.command == LC_SEGMENT_64 && x.offset < r.offset)
          firstSection += data.u32(base + x.offset + 64);
      for (auto &x : before.records)
        if (x.command == LC_SYMTAB) {
          uint32_t symoff = data.u32(base + x.offset + 8), nsyms = data.u32(base + x.offset + 12);
          for (uint32_t i = 0; i < nsyms; i++) {
            Span symbol = data.sub(base + symoff + 16ull * i, 16);
            require(!((symbol.u8(4) & 0xe) == 0xe && symbol.u8(5) >= firstSection), "symbol-in-removed-section");
          }
        }
      changed.push_back(O({{"command", r.command}, {"removed_empty_extractor_segment", "dsce.bs.names"}}));
      continue;
    }
    if (r.command == LC_ID_DYLIB) {
      uint64_t n = (24 + canonicalPath.size() + 1 + 7) & ~7ull;
      std::string renamed(raw.text().substr(0, 24));
      uint32_t size32 = static_cast<uint32_t>(n);
      renamed.replace(4, 4, reinterpret_cast<const char *>(&size32), 4);
      renamed += canonicalPath;
      renamed.append(n - 24 - canonicalPath.size(), '\0');
      commands += renamed;
      if (canonicalPath != r.name)
        changed.push_back(O({{"command", r.command}, {"from", r.name}, {"to", canonicalPath}}));
    } else {
      commands.append(raw.text());
    }
    kept++;
  }
  uint64_t end = 32 + commands.size();
  require(end <= before.paddingEnd, "header-padding-too-small");
  std::string after(data.text());
  uint64_t clearEnd = std::max(end, before.commandEnd);
  after.replace(base + 32, commands.size(), commands);
  std::fill(after.begin() + static_cast<std::ptrdiff_t>(base + end), after.begin() + static_cast<std::ptrdiff_t>(base + clearEnd), '\0');
  uint32_t sizes[2] = {kept, static_cast<uint32_t>(commands.size())};
  after.replace(base + 16, 8, reinterpret_cast<const char *>(sizes), 8);
  Span result(after);
  Layout info = inspect(result);
  bool signature = false;
  for (auto &r : info.records)
    signature = signature || r.command == LC_CODE_SIGNATURE;
  require(info.identity.name == canonicalPath && !signature, "normalized-identity-proof");
  require(result.sub(0, base).equals(data.sub(0, base)) && result.from(base + clearEnd).equals(data.from(base + clearEnd)),
          "payload-changed");
  require(result.sub(base, 16).equals(data.sub(base, 16)) && result.sub(base + 24, 8).equals(data.sub(base + 24, 8)) &&
              result.size == data.size,
          "header-scope-changed");
  json::Value record = O({{"source_sha256", sha256}, {"sha256", Sha256::hexOf(result)}, {"canonical_path", canonicalPath},
                          {"changes", std::move(changed)}, {"header_end_before", before.commandEnd},
                          {"header_end_after", end}, {"first_payload", before.firstPayload},
                          {"signature_command_removed", true}, {"payload_unchanged", true}});
  return {std::move(after), std::move(record)};
}

} // namespace prepare
