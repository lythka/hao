// The final image list and how it is written into a cache file (emit_cache.image_records, write_image_lists).
#include "emit.h"
#include <algorithm>
#include <map>
#include <set>

namespace emit {

using cache::require;

std::vector<Record> imageRecords(const Inputs &in) {
  const cache::Family &family = *in.family;
  Span data = family.main().bytes();
  uint64_t images = data.u32(448), count = data.u32(452), text = data.u64(136), textCount = data.u64(144);
  require(count == textCount && count == family.images.size(), "image-counts-differ");
  bool wide = family.main().headerSize == 568;
  std::vector<Record> records;
  records.reserve(count + in.providers.size());
  for (uint64_t i = 0; i < count; i++) {
    Span image = data.sub(images + 32 * i, 32), row = data.sub(cache::add(text, 32 * i), 32);
    Record record{family.images[i].path, image.u64(0), image.u64(8), image.u64(16), {}, row.u32(24), image.u32(28)};
    std::memcpy(record.uuid.data(), row.data, 16);
    // The last word is 0 in 552-byte headers; 568-byte ones use it, and it is kept as read.
    require(record.address == row.u64(16) && record.address == family.images[i].address && (record.word == 0 || wide),
            "image-text-identity", [&] { return record.path; });
    records.push_back(std::move(record));
  }
  for (auto &input : in.providers) {
    const json::Value &provider = *input.plan;
    const cache::Provider &image = *input.image;
    uint64_t index = provider.at("image_record").at("image_index").u64();
    std::vector<Span> uuids;
    for (auto &command : image.commands)
      if (command.command == cache::LC_UUID)
        uuids.push_back(image.data.sub(command.offset + 8, 16));
    require(uuids.size() == 1, "provider-uuid-count", [&] { return image.key; });
    // A replacement keeps its row's word; an addition takes 1 with a 568-byte header and 0 otherwise.
    Record record{provider.at("path").str(),
                  provider.at("placement").at("provider_header_address").u64(),
                  0,
                  0,
                  {},
                  image.segments.at(0).size,
                  wide ? 1u : 0u};
    std::memcpy(record.uuid.data(), uuids[0].data, 16);
    if (index < count) {
      require(records[index].path == record.path, "replacement-identity", [&] { return record.path; });
      record.word = records[index].word;
      records[index] = std::move(record);
    } else {
      require(index == records.size(), "addition-index", [&] { return record.path; });
      records.push_back(std::move(record));
    }
  }
  std::set<std::string_view> seen;
  for (auto &record : records)
    require(seen.insert(record.path).second, "duplicate-image-identity", [&] { return record.path; });
  return records;
}

json::Value recordsDocument(const std::vector<Record> &records) {
  json::Array rows;
  rows.reserve(records.size());
  for (auto &record : records) {
    json::Object row;
    row.set("path", record.path);
    row.set("address", record.address);
    row.set("mtime", record.mtime);
    row.set("inode", record.inode);
    row.set("uuid", cache::hexBytes(record.uuid.data(), 16));
    row.set("text_size", record.textSize);
    row.set("image_word", record.word);
    rows.emplace_back(std::move(row));
  }
  return json::Value(std::move(rows));
}

uint64_t writeImageLists(Bytes &out, uint64_t base, const std::vector<Record> &records, uint64_t images, uint64_t text,
                         uint64_t strings, uint64_t limit, uint64_t fileSize, bool compact) {
  require(0 < images && images < text && text < strings && strings <= limit && limit <= fileSize,
          "image-list-geometry");
  uint64_t count = records.size();
  require(count * 32 <= text - images && count * 32 <= strings - text, "image-arrays-overlap");
  auto valid = [](const std::string &path) {
    return !path.empty() && path[0] == '/' && path.find('\0') == std::string::npos;
  };
  auto name = [&](uint64_t at, std::string_view path) {
    out.put(at - base, Span(path));
    out.u8(at - base + path.size(), 0);
  };
  uint64_t cursor = strings;
  std::map<std::string_view, uint64_t> offsets;
  if (compact) {
    std::set<std::string_view> names;
    for (auto &record : records) {
      require(valid(record.path), "image-path", [&] { return record.path; });
      names.insert(record.path);
    }
    // The longest first: a path that ends a longer one needs no bytes of its own.
    std::vector<std::string_view> order(names.begin(), names.end());
    std::stable_sort(order.begin(), order.end(),
                     [](std::string_view a, std::string_view b) { return a.size() > b.size(); });
    for (auto path : order) {
      if (offsets.count(path))
        continue;
      require(path.size() + 1 <= limit && cursor <= limit - path.size() - 1, "image-paths-exceed-prefix");
      name(cursor, path);
      for (size_t at = 0; at < path.size(); at++)
        if (path[at] == '/' && names.count(path.substr(at)))
          offsets.emplace(path.substr(at), cursor + at);
      cursor += path.size() + 1;
    }
  }
  for (uint64_t i = 0; i < count; i++) {
    const Record &record = records[i];
    require(valid(record.path), "image-path", [&] { return record.path; });
    uint64_t at = compact ? offsets.at(record.path) : cursor;
    require(record.path.size() + 1 <= limit && at <= limit - record.path.size() - 1, "image-lists-exceed-prefix");
    uint64_t row = images + 32 * i - base;
    out.u64(row, record.address), out.u64(row + 8, record.mtime), out.u64(row + 16, record.inode);
    out.u32(row + 24, at), out.u32(row + 28, record.word);
    row = text + 32 * i - base;
    out.put(row, Span(record.uuid.data(), 16));
    out.u64(row + 16, record.address), out.u32(row + 24, record.textSize), out.u32(row + 28, at);
    if (!compact) {
      name(cursor, record.path);
      cursor += record.path.size() + 1;
    }
  }
  return cursor;
}

} // namespace emit
