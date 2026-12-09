// Checked edits: a phase does not write into a cache. It says which bytes of which file it wants changed and what
// it found there; the set refuses two edits that touch the same byte, and the writer refuses an edit whose
// expected value is not what lies beneath it.
#pragma once
#include "check.h"
#include <vector>

namespace cache {

struct Edit {
  uint32_t file;   // index of the family file
  uint64_t offset; // in that file
  uint8_t width;   // 1, 2, 4 or 8 bytes, little-endian
  uint64_t expected, value;
  bool operator==(const Edit &o) const {
    return file == o.file && offset == o.offset && width == o.width && expected == o.expected && value == o.value;
  }
};

class EditSet {
  std::vector<Edit> rows;
  bool sealed = false;

public:
  // Refuses "edit-width" for a width other than 1, 2, 4, 8 and "edit-value-range" for a value that does not fit it.
  void add(const Edit &edit);
  void add(const EditSet &other);
  // Sorts by file and offset and drops exact repeats. Refuses "edit-conflict" when two different edits overlap;
  // the detail names file and offset. The result does not depend on the order of the adds.
  void seal();
  size_t size() const { return rows.size(); }
  // After seal: the edits of one file, ascending.
  const Edit *begin(uint32_t file) const;
  const Edit *end(uint32_t file) const;
  const std::vector<Edit> &all() const { return rows; }
  // After seal: checks every expected value of FILE's edits against SOURCE; refuses "edit-expected-differs" or
  // "range-outside-input".
  void verify(uint32_t file, Span source) const;
  // After seal: applies FILE's edits that fall inside the window WINDOWOFFSET..+SIZE of BUFFER, which already
  // holds the bytes beneath. An edit across the window's edge is applied in part and checked in the part seen.
  void apply(uint32_t file, uint64_t windowOffset, uint8_t *buffer, uint64_t size) const;
};

} // namespace cache
