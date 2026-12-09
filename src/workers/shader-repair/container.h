#pragma once
#include "llvm/ADT/ArrayRef.h"
#include <cstdint>
#include <stdexcept>
#include <string>
#include <vector>

namespace shader {
using Bytes = std::vector<uint8_t>;
using View = llvm::ArrayRef<uint8_t>;

struct InputError : std::runtime_error {
  const char *reason;
  std::string function;
  InputError(const char *id, const std::string &detail,
             const std::string &name = {})
      : std::runtime_error(detail), reason(id), function(name) {}
};

struct Entry {
  std::string name;
  size_t offsetField, sizeField, hashField;
};
struct Chunk {
  size_t offset, size;
  std::vector<Entry> entries;
};
struct Library {
  size_t body, size;
  std::vector<Chunk> chunks;
  std::vector<size_t> trailers;
  size_t functions;
};
Library parse(View);
Bytes assemble(View, const Library &, const std::vector<Bytes> &);
} // namespace shader
