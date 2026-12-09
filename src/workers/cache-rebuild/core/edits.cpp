#include "edits.h"
#include <algorithm>

namespace cache {

void EditSet::add(const Edit &e) {
  require(e.width == 1 || e.width == 2 || e.width == 4 || e.width == 8, "edit-width");
  if (e.width < 8) {
    uint64_t limit = 1ull << (8 * e.width);
    require(e.expected < limit && e.value < limit, "edit-value-range");
  }
  cache::add(e.offset, e.width); // the end must not wrap
  rows.push_back(e);
  sealed = false;
}

void EditSet::add(const EditSet &other) {
  rows.insert(rows.end(), other.rows.begin(), other.rows.end());
  sealed = false;
}

void EditSet::seal() {
  std::sort(rows.begin(), rows.end(), [](const Edit &a, const Edit &b) {
    if (a.file != b.file)
      return a.file < b.file;
    if (a.offset != b.offset)
      return a.offset < b.offset;
    if (a.width != b.width)
      return a.width < b.width;
    if (a.expected != b.expected)
      return a.expected < b.expected;
    return a.value < b.value;
  });
  rows.erase(std::unique(rows.begin(), rows.end()), rows.end());
  for (size_t i = 0; i + 1 < rows.size(); i++)
    require(rows[i].file != rows[i + 1].file || rows[i].offset + rows[i].width <= rows[i + 1].offset, "edit-conflict",
            [&] { return std::to_string(rows[i + 1].file) + " " + hex(rows[i + 1].offset); });
  sealed = true;
}

const Edit *EditSet::begin(uint32_t file) const {
  require(sealed, "edits-not-sealed");
  return rows.data() + (std::lower_bound(rows.begin(), rows.end(), file, [](const Edit &e, uint32_t f) { return e.file < f; }) - rows.begin());
}

const Edit *EditSet::end(uint32_t file) const {
  require(sealed, "edits-not-sealed");
  return rows.data() + (std::upper_bound(rows.begin(), rows.end(), file, [](uint32_t f, const Edit &e) { return f < e.file; }) - rows.begin());
}

void EditSet::verify(uint32_t file, Span source) const {
  for (const Edit *e = begin(file); e != end(file); ++e) {
    const uint8_t *p = source.at(e->offset, e->width);
    uint64_t found = 0;
    std::memcpy(&found, p, e->width);
    require(found == e->expected, "edit-expected-differs", [&] { return std::to_string(file) + " " + hex(e->offset); });
  }
}

void EditSet::apply(uint32_t file, uint64_t window, uint8_t *buffer, uint64_t size) const {
  const Edit *first = begin(file), *last = end(file);
  // The first edit that ends after the window's start; edits do not overlap, so their ends ascend too.
  const Edit *e = std::partition_point(first, last, [&](const Edit &x) { return x.offset + x.width <= window; });
  for (; e != last && e->offset < window + size; ++e)
    for (unsigned i = 0; i < e->width; i++) {
      uint64_t at = e->offset + i;
      if (at < window || at >= window + size)
        continue;
      uint8_t expected = static_cast<uint8_t>(e->expected >> (8 * i)), value = static_cast<uint8_t>(e->value >> (8 * i));
      require(buffer[at - window] == expected, "edit-expected-differs",
              [&] { return std::to_string(file) + " " + hex(e->offset); });
      buffer[at - window] = value;
    }
}

} // namespace cache
