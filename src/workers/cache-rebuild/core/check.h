// Refusals and bounded reads. Every offset, length and count that comes from a file goes through here before use.
#pragma once
#include <cstdint>
#include <cstring>
#include <stdexcept>
#include <string>
#include <string_view>

namespace cache {

// An input does not fit. REASON is a stable id (lower-case letters, digits and -); DETAIL names the thing (a path, a
// symbol, an address) and never carries prose for a person.
struct Refusal : std::runtime_error {
  std::string reason, detail;
  explicit Refusal(const char *id, std::string what = {})
      : std::runtime_error(what.empty() ? std::string(id) : std::string(id) + ": " + what), reason(id),
        detail(std::move(what)) {}
};

[[noreturn]] inline void refuse(const char *reason, std::string detail = {}) { throw Refusal(reason, std::move(detail)); }
inline void require(bool ok, const char *reason) {
  if (!ok)
    throw Refusal(reason);
}
template <class Detail> inline void require(bool ok, const char *reason, Detail &&detail) {
  if (!ok)
    throw Refusal(reason, std::string(detail()));
}

// Arithmetic on values read from files: a wrap is a refusal, never a small number.
inline uint64_t add(uint64_t a, uint64_t b) {
  uint64_t r;
  require(!__builtin_add_overflow(a, b, &r), "integer-overflow");
  return r;
}
inline uint64_t mul(uint64_t a, uint64_t b) {
  uint64_t r;
  require(!__builtin_mul_overflow(a, b, &r), "integer-overflow");
  return r;
}
inline bool within(uint64_t lo, uint64_t size, uint64_t address, uint64_t length) {
  // address..address+length inside lo..lo+size, without wrapping.
  return address >= lo && length <= size && address - lo <= size - length;
}

std::string hex(uint64_t value); // "0x1f", as Python's hex()
std::string hexBytes(const uint8_t *data, size_t size);
bool validUtf8(std::string_view text); // as Python's strict decoder: no overlong forms, no surrogates

// A view of bytes that never reads outside itself.
struct Span {
  const uint8_t *data = nullptr;
  uint64_t size = 0;
  Span() = default;
  Span(const uint8_t *p, uint64_t n) : data(p), size(n) {}
  Span(std::string_view s) : data(reinterpret_cast<const uint8_t *>(s.data())), size(s.size()) {}

  Span sub(uint64_t offset, uint64_t length) const {
    require(offset <= size && length <= size - offset, "range-outside-input");
    return {data + offset, length};
  }
  Span from(uint64_t offset) const { return sub(offset, offset <= size ? size - offset : 0); }
  const uint8_t *at(uint64_t offset, uint64_t length) const { return sub(offset, length).data; }
  template <class T> T raw(uint64_t offset) const {
    T value;
    std::memcpy(&value, at(offset, sizeof(T)), sizeof(T));
    return value;
  }
  // Mach-O and cache files of x86_64 are little-endian, and so are both hosts.
  uint8_t u8(uint64_t o) const { return *at(o, 1); }
  uint16_t u16(uint64_t o) const { return raw<uint16_t>(o); }
  uint32_t u32(uint64_t o) const { return raw<uint32_t>(o); }
  uint64_t u64(uint64_t o) const { return raw<uint64_t>(o); }
  int32_t i32(uint64_t o) const { return raw<int32_t>(o); }
  int64_t i64(uint64_t o) const { return raw<int64_t>(o); }
  uint32_t be32(uint64_t o) const { return __builtin_bswap32(raw<uint32_t>(o)); }
  uint64_t be64(uint64_t o) const { return __builtin_bswap64(raw<uint64_t>(o)); }
  std::string_view text() const { return {reinterpret_cast<const char *>(data), size}; }
  bool zero() const; // every byte is 0
  bool equals(Span other) const { return size == other.size && (size == 0 || !std::memcmp(data, other.data, size)); }

  // A NUL-ended UTF-8 name starting at OFFSET; END, when given, is the offset after the NUL.
  std::string_view cstring(uint64_t offset, uint64_t *end = nullptr) const;
  // The same without the UTF-8 rule (fixed 16-byte names end at the first NUL or at the end).
  std::string_view fixedName(uint64_t offset, uint64_t width) const;
};

// LEB128 as dyld writes it: at most ten bytes, no bits above 64.
uint64_t uleb(Span data, uint64_t &offset);
int64_t sleb(Span data, uint64_t &offset);

} // namespace cache
