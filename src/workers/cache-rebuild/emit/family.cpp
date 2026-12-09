// The family's own files: an original subcache gets the final image lists in the padding before its first
// image (emit_cache.update_original_subcache); the main file's TEXT grows by an extension behind which every
// later mapping moves (relayout.make_plan, write_main) and which takes the lists, the subcache table and the new
// paths (emit_cache.update_main). Then the checks on the written family (build-cache.py verify_family).
#include "../core/macho.h"
#include "emit.h"
#include "../worker.h"
#include <algorithm>
#include <map>

namespace emit {

using cache::refuse;
using cache::require;

SubcachePlan planSubcache(const cache::CacheFile &source, uint32_t file, const std::vector<Record> &records,
                          size_t originalCount, cache::EditSet &edits) {
  Span data = source.bytes();
  uint64_t images = data.u32(448), count = data.u32(452), text = data.u64(136), textCount = data.u64(144);
  require(count == textCount && count == originalCount, "subcache-image-count");
  require(data.u32(516) == 0, "subcache-tpro-records");
  uint64_t table = data.u32(16), base = data.u64(table), textSize = data.u64(table + 8);
  uint64_t limit = UINT64_MAX, oldEnd = 0;
  for (uint64_t i = 0; i < count; i++) {
    Span row = data.sub(images + 32 * i, 32);
    uint64_t address = row.u64(0), path = row.u32(24);
    if (address >= base && address - base < textSize)
      limit = std::min(limit, address - base);
    if (path < data.size)
      if (auto *end = static_cast<const uint8_t *>(std::memchr(data.data + path, 0, data.size - path)))
        oldEnd = std::max<uint64_t>(oldEnd, static_cast<uint64_t>(end - data.data) + 1);
  }
  require(limit != UINT64_MAX, "subcache-without-image-headers");
  // The old lists' paths are the only bytes after the old arrays in this prefix.
  require(oldEnd > 0 && oldEnd <= limit && data.sub(oldEnd, limit - oldEnd).zero(), "prefix-padding-not-empty");
  SubcachePlan plan;
  uint64_t n = records.size(), newText = images + n * 32, strings = newText + n * 32;
  require(images > 0 && images < limit && limit <= data.size, "image-list-geometry");
  plan.listsOffset = images;
  plan.lists = Bytes(limit - images);
  plan.listEnd = writeImageLists(plan.lists, images, records, images, newText, strings, limit, data.size, true);
  plan.preservedFrom = limit;
  plan.textSize = textSize;
  // Every changed byte lies before the first image: what is mapped as code and data is the source's.
  require(limit >= 520 && plan.listEnd <= limit, "mapped-payload-changed");
  edits.add({file, 452, 4, count, n});
  edits.add({file, 136, 8, text, newText});
  edits.add({file, 144, 8, textCount, n});
  edits.add({file, 392, 4, data.u32(392), strings});
  edits.add({file, 396, 4, data.u32(396), 0});
  edits.add({file, 512, 4, data.u32(512), strings});
  edits.add({file, 516, 4, 0, 0});
  plan.identifier = cache::inspectSignature(data, false).identifier;
  return plan;
}

namespace {

struct Patch {
  unsigned width;
  uint64_t before, after;
};

} // namespace

MainPlan planMain(const Inputs &in, const std::vector<Record> &records, const std::vector<SubcacheRow> &subcaches,
                  cache::EditSet &edits, unsigned threads, const std::function<void(uint64_t)> &step) {
  const cache::Family &family = *in.family;
  const cache::CacheFile &main = family.main();
  Span data = main.bytes();
  const json::Value &layout = in.plan.at("base_layout"), &updates = in.plan.at("main_updates");
  MainPlan plan;
  uint64_t growth = layout.at("required_main_text_growth").u64(), capacity = layout.at("reserved_image_capacity").u64();
  uint64_t cutoff = main.mappings[0].size, signatureOffset = main.signatureOffset;
  require(growth > 0 && growth % 16384 == 0 && growth < (1ull << 32), "growth-alignment");
  require(main.mappings.size() >= 2 &&
              cache::add(cache::add(cutoff, growth), main.mappings[0].address) <= main.mappings[1].address,
          "text-extension-exceeds-gap");
  // Header fields that would need a rule of their own if they were ever used.
  static const uint64_t unused[][2] = {{24, 8}, {56, 32}, {112, 8}, {480, 16}, {536, 16}};
  for (auto &range : unused)
    require(data.sub(range[0], range[1]).zero(), "unsupported-header-field", [&] { return cache::hex(range[0]); });
  uint64_t count = family.images.size();
  require(capacity >= count && capacity - count <= 1024, "reserved-image-capacity");
  uint64_t imageTable = data.u32(448), textTable = data.u64(136);
  require(data.u32(452) == count && data.u64(144) == count, "image-table-counts");
  require(imageTable + count * 32 <= cutoff && textTable <= cutoff && count * 32 <= cutoff - textTable,
          "image-arrays-not-in-text");
  uint64_t newImages = cutoff, newText = cutoff + capacity * 32;
  require(newText + capacity * 32 <= cutoff + growth, "extension-too-small");

  // Our signer must make the source's own signature from the source's bytes, or it does not know this format.
  cache::SignatureInfo signature = cache::inspectSignature(data, false);
  {
    worker::Step timed("main-signature-pages");
    std::vector<cache::PageHash> hashes = pageHashes(data.sub(0, signature.codeLimit), threads, step);
    std::string rebuilt = cache::signatureBlob(hashes, signature.codeLimit, signature.identifier, cutoff);
    Span found = data.from(signatureOffset);
    uint64_t table = 36 + cache::signatureGeometry(signature.codeLimit, signature.identifier).hashesOffset;
    require(found.size == rebuilt.size(), "signature-writer-oracle");
    require(found.sub(table, 32 * hashes.size()).equals(Span(rebuilt).sub(table, 32 * hashes.size())),
            "code-page-hash");
    require(found.equals(Span(rebuilt)), "signature-writer-oracle");
  }
  plan.identifier = signature.identifier;
  plan.cutoff = cutoff, plan.growth = growth;
  plan.limit = signatureOffset + growth;
  plan.signatureSize = cache::signatureGeometry(plan.limit, signature.identifier).size;
  plan.textSize = cutoff + growth;

  std::map<uint64_t, Patch> patches; // by offset in the source file
  auto write = [&](uint64_t offset, unsigned width, uint64_t after) {
    uint64_t before = width == 4 ? data.u32(offset) : data.u64(offset);
    require(width == 8 || after < (1ull << 32), "relocated-value-overflow");
    if (before == after)
      return;
    auto found = patches.find(offset);
    if (found != patches.end())
      require(found->second.after == after && found->second.width == width, "conflicting-patch");
    else
      patches.emplace(offset, Patch{width, before, after});
  };
  auto shifted = [&](uint64_t value) {
    require(value <= signatureOffset, "file-offset-outside-main");
    return value >= cutoff ? value + growth : value;
  };
  // A file offset stored at the address WHERE that names LENGTH bytes at VALUE of the file OWNER.
  auto fileField = [&](uint64_t where, unsigned width, uint64_t value, uint64_t length, size_t owner) {
    const cache::CacheFile &file = *family.files[owner];
    require(cache::add(value, length) <= file.signatureOffset, "load-command-range-exceeds-signed-file");
    if (length) {
      bool inside = false;
      for (auto &m : file.mappings)
        inside = inside || (m.offset <= value && value + length <= m.offset + m.size);
      require(inside, "load-command-content-crosses-mappings");
    }
    if (owner == 0 && value) {
      cache::Location at = family.locate(where, width);
      require(at.file == 0, "cross-subcache-file-offset");
      write(at.offset, width, shifted(value));
    }
  };

  write(40, 8, plan.limit);
  write(48, 8, plan.signatureSize);
  write(448, 4, newImages);
  write(136, 8, newText);
  for (size_t i = 0; i < main.mappings.size(); i++) {
    uint64_t row = main.headerSize + i * 32, slide = main.slideTableOffset + i * 56;
    if (i == 0) {
      write(row + 8, 8, cutoff + growth);
      write(slide + 8, 8, cutoff + growth);
    } else {
      write(row + 16, 8, shifted(main.mappings[i].offset));
      write(slide + 16, 8, shifted(main.mappings[i].offset));
    }
    if (uint64_t info = data.u64(slide + 24))
      write(slide + 24, 8, shifted(info));
  }
  for (auto &image : family.images) {
    std::vector<cache::LoadCommand> commands = cache::cachedCommands(family, image.address);
    size_t headerFile = family.locate(image.address).file;
    bool hasLinkedit = false;
    size_t linkedit = 0;
    for (auto &command : commands) {
      if (command.cmd != cache::LC_SEGMENT_64)
        continue;
      Span raw = command.raw;
      require(raw.size >= 72, "segment-command-short");
      uint64_t va = raw.u64(24), vs = raw.u64(32), fo = raw.u64(40), fs = raw.u64(48), sections = raw.u32(64);
      require(raw.size == 72 + sections * 80, "segment-section-count");
      std::string_view name = raw.fixedName(8, 16);
      size_t owner = headerFile;
      if (fs) {
        cache::Location at = family.locate(va, fs);
        owner = at.file;
        require(at.offset == fo, "segment-file-offset-disagrees", [&] { return image.path; });
        fileField(command.where + 40, 8, fo, fs, owner);
      } else {
        require(fo == 0 || (vs == 0 && family.files[owner]->offsetOf(va, 0) == std::optional<uint64_t>(fo)),
                "empty-segment-offset");
        fileField(command.where + 40, 8, fo, 0, owner);
      }
      if (name == "__LINKEDIT") {
        require(!hasLinkedit && fs > 0, "linkedit-segment");
        hasLinkedit = true, linkedit = owner;
      }
      for (uint64_t i = 0; i < sections; i++) {
        Span section = raw.sub(72 + i * 80, 80);
        uint64_t address = section.u64(32), size = section.u64(40), offset = section.u32(48);
        uint32_t reloff = section.u32(56), nreloc = section.u32(60), flags = section.u32(64);
        require(va <= address && address - va <= vs && size <= vs - (address - va), "section-outside-segment");
        bool zerofill = cache::isZerofill(flags);
        if (!zerofill && size) {
          cache::Location at = family.locate(address, size);
          if (at.file == owner && at.offset != offset)
            // One library keeps section offsets relative to its TEXT, which does not move here. Any other
            // disagreement is refused: such a field is neither rewritten nor guessed.
            require(image.path == "/usr/lib/system/libcorecrypto.dylib" && name == "__TEXT" && owner == 0 &&
                        offset == address - va && cache::add(fo, fs) <= cutoff,
                    "section-offset-disagrees", [&] { return image.path; });
          else
            require(at.file == owner && at.offset == offset, "section-owner-disagrees", [&] { return image.path; });
        }
        if (zerofill)
          require(offset == 0, "zerofill-section-with-file-bytes");
        else
          fileField(command.where + 72 + i * 80 + 48, 4, offset, size, owner);
        require(reloff == 0 && nreloc == 0, "section-relocations");
      }
    }
    require(hasLinkedit, "linkedit-missing", [&] { return image.path; });
    for (auto &command : commands) {
      uint32_t cmd = command.cmd;
      Span raw = command.raw;
      static const uint32_t plain[] = {0x19,       0xd,  0x1b, 0x32, 0x2a, 0xc,        0x80000018,
                                       0x80000023, 0x12, 0xf,  0x5,  0x24, 0x8000001f, 0x14};
      if (std::find(std::begin(plain), std::end(plain), cmd) != std::end(plain))
        continue;
      std::vector<std::pair<unsigned, unsigned>> fields; // position in the command, bytes per unit
      if (cmd == cache::LC_SYMTAB) {
        require(raw.size == 24, "symtab-command");
        fields = {{8, 16}, {16, 1}};
      } else if (cmd == cache::LC_DYSYMTAB) {
        require(raw.size == 80, "dysymtab-command");
        fields = {{32, 8}, {40, 56}, {48, 4}, {56, 4}, {64, 8}, {72, 8}};
      } else if (cmd == 0x26 || cmd == 0x29 || cmd == 0x80000033 || cmd == 0x80000034 || cmd == 0x1d || cmd == 0x1e ||
                 cmd == 0x3a) {
        // 0x3a is new with 568-byte headers: an (offset, size) pair inside LINKEDIT like the others.
        require(raw.size == 16, "linkedit-data-command");
        fields = {{8, 1}};
      } else if (cmd == cache::LC_DYLD_INFO || cmd == cache::LC_DYLD_INFO_ONLY) {
        require(raw.size == 48, "dyld-info-command");
        for (unsigned at = 8; at < 48; at += 8)
          fields.emplace_back(at, 1);
      } else {
        refuse("unsupported-load-command", cache::hex(cmd) + " " + image.path);
      }
      for (auto &[at, unit] : fields) {
        uint64_t offset = raw.u32(at), length = raw.u32(at + 4);
        require(offset != 0 || length == 0, "linkedit-content-at-offset-zero");
        fileField(command.where + at, 4, offset, length * unit, linkedit);
      }
    }
  }
  {
    uint64_t end = 0;
    for (auto &[offset, patch] : patches) {
      require(end <= offset, "patches-overlap");
      end = offset + patch.width;
      edits.add({0, offset >= cutoff ? offset + growth : offset, static_cast<uint8_t>(patch.width), patch.before,
                 patch.after});
    }
  }

  // The extension: both image arrays with room to grow, then the subcache table, the protected-region rows and
  // the paths of added images. A write outside it is refused.
  plan.extension = Bytes(growth);
  Bytes &extension = plan.extension;
  extension.put(0, data.sub(imageTable, count * 32));
  extension.put(newText - cutoff, data.sub(textTable, count * 32));
  require(layout.at("images_file_offset") == json::Value(newImages), "main-relayout-image-table");
  require(layout.at("image_text_file_offset") == json::Value(newText), "main-relayout-text-table");
  uint64_t table = updates.at("subcache_array_offset").u64(), tableSize = updates.at("subcache_array_size").u64();
  uint64_t extensionEnd = updates.at("extension_end").u64();
  require(updates.at("final_subcache_count") == json::Value(static_cast<uint64_t>(subcaches.size())) &&
              updates.at("final_image_count") == json::Value(static_cast<uint64_t>(records.size())),
          "final-graph-count");
  require(tableSize == subcaches.size() * 56 && cache::add(table, tableSize) <= extensionEnd,
          "main-subcache-table-overflow");
  uint64_t cursor = table + tableSize;
  uint32_t protectedRows = data.u32(516);
  if (protectedRows) {
    // The rows name regions by address, and no address changes.
    Span rows = data.sub(data.u32(512), 16ull * protectedRows);
    require(cursor % 8 == 0 && cursor + rows.size <= extensionEnd, "tpro-exceeds-extension");
    extension.put(cursor - cutoff, rows);
    edits.add({0, 512, 4, data.u32(512), cursor});
    cursor += rows.size;
  }
  for (size_t i = 0; i < records.size(); i++) {
    const Record &record = records[i];
    uint64_t path;
    if (i < count) {
      require(record.path == family.images[i].path, "canonical-image-path-changed", [&] { return record.path; });
      path = data.u32(imageTable + 32 * i + 24);
    } else {
      require(cursor + record.path.size() + 1 <= extensionEnd, "new-paths-exceed-extension");
      path = cursor;
      extension.put(cursor - cutoff, Span(record.path));
      extension.u8(cursor - cutoff + record.path.size(), 0);
      cursor += record.path.size() + 1;
    }
    uint64_t row = newImages + 32 * i - cutoff;
    extension.u64(row, record.address), extension.u64(row + 8, record.mtime), extension.u64(row + 16, record.inode);
    extension.u32(row + 24, path), extension.u32(row + 28, record.word);
    row = newText + 32 * i - cutoff;
    extension.put(row, Span(record.uuid.data(), 16));
    extension.u64(row + 16, record.address), extension.u32(row + 24, record.textSize), extension.u32(row + 28, path);
  }
  uint64_t base = main.mappings[0].address;
  for (size_t i = 0; i < subcaches.size(); i++) {
    char expected[32];
    snprintf(expected, sizeof expected, ".%02zu", i + 1);
    require(subcaches[i].suffix == expected && subcaches[i].suffix.size() + 1 <= 32, "subcache-order");
    require(subcaches[i].address >= base, "subcache-address");
    uint64_t row = table + i * 56 - cutoff;
    extension.zero(row, 56);
    extension.u64(row + 16, subcaches[i].address - base);
    extension.put(row + 24, Span(subcaches[i].suffix));
  }
  plan.subcacheTable = table;
  plan.extensionUsedEnd = cursor;
  edits.add({0, 392, 4, data.u32(392), table});
  edits.add({0, 396, 4, data.u32(396), subcaches.size()});
  edits.add({0, 452, 4, count, records.size()});
  edits.add({0, 144, 8, count, records.size()});
  return plan;
}

json::Value verifyFamily(const std::vector<std::unique_ptr<cache::CacheFile>> &files,
                         const std::vector<Record> &records, const json::Value &plan) {
  require(plan.at("main_updates").at("final_cache_file_count") == json::Value(static_cast<uint64_t>(files.size())),
          "emitted-file-count");
  std::vector<std::pair<uint64_t, uint64_t>> ranges;
  for (auto &file : files) {
    for (auto &m : file->mappings)
      ranges.emplace_back(m.address, m.address + m.size);
    Span data = file->bytes();
    uint64_t images = data.u32(448), text = data.u64(136);
    require(data.u32(452) == records.size() && data.u64(144) == records.size(), "emitted-image-count");
    for (size_t j = 0; j < records.size(); j++) {
      const Record &expected = records[j];
      Span image = data.sub(images + 32 * j, 32), row = data.sub(cache::add(text, 32 * j), 32);
      uint64_t path = image.u32(24);
      require(path < data.size, "emitted-image-path");
      auto *end = static_cast<const uint8_t *>(std::memchr(data.data + path, 0, data.size - path));
      require(end &&
                  std::string_view(reinterpret_cast<const char *>(data.data + path),
                                   static_cast<size_t>(end - (data.data + path))) == expected.path &&
                  cache::validUtf8(expected.path),
              "emitted-image-path", [&] { return expected.path; });
      require(image.u64(0) == expected.address && row.u64(16) == expected.address && image.u32(28) == expected.word &&
                  row.u32(28) == path && !std::memcmp(row.data, expected.uuid.data(), 16) &&
                  row.u32(24) == expected.textSize && image.u64(8) == expected.mtime && image.u64(16) == expected.inode,
              "emitted-image-record", [&] { return expected.path; });
    }
  }
  Span main = files.at(0)->bytes();
  uint64_t table = main.u32(392), base = files[0]->mappings[0].address;
  require(main.u32(396) == files.size() - 1, "emitted-subcache-count");
  for (size_t i = 1; i < files.size(); i++) {
    Span entry = main.sub(table + (i - 1) * 56, 56);
    char suffix[32];
    snprintf(suffix, sizeof suffix, ".%02zu", i);
    require(entry.sub(0, 16).equals(files[i]->bytes().sub(88, 16)) && files[i]->mappings[0].address >= base &&
                entry.u64(16) == files[i]->mappings[0].address - base && entry.fixedName(24, 32) == suffix,
            "emitted-subcache-identity", [&] { return std::string(suffix); });
  }
  for (auto &reservation : plan.at("preserved_nonfile_reservations").list()) {
    uint64_t address = reservation.at("address").u64();
    ranges.emplace_back(address, cache::add(address, reservation.at("size").u64()));
  }
  std::sort(ranges.begin(), ranges.end());
  for (size_t i = 0; i + 1 < ranges.size(); i++)
    require(ranges[i].second <= ranges[i + 1].first, "emitted-mappings-or-reservations-overlap");
  json::Object checks;
  checks.set("files", static_cast<uint64_t>(files.size()));
  checks.set("image_records_checked", static_cast<uint64_t>(files.size() * records.size()));
  checks.set("image_text_records_checked", static_cast<uint64_t>(files.size() * records.size()));
  checks.set("mapping_and_reservation_overlap", false);
  return json::Value(std::move(checks));
}

} // namespace emit
