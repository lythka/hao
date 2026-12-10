#include "check.h"

namespace cache {

std::string hex(uint64_t value) {
  char text[24];
  snprintf(text, sizeof text, "0x%llx", static_cast<unsigned long long>(value));
  return text;
}

std::string hexBytes(const uint8_t *data, size_t size) {
  static const char digits[] = "0123456789abcdef";
  std::string out(size * 2, '0');
  for (size_t i = 0; i < size; i++) {
    out[2 * i] = digits[data[i] >> 4];
    out[2 * i + 1] = digits[data[i] & 15];
  }
  return out;
}

bool validUtf8(std::string_view text) {
  auto *p = reinterpret_cast<const uint8_t *>(text.data());
  size_t n = text.size(), i = 0;
  while (i < n) {
    uint8_t c = p[i];
    if (c < 0x80) {
      i++;
      continue;
    }
    size_t need;
    uint32_t value, least;
    if ((c & 0xe0) == 0xc0)
      need = 1, value = c & 0x1f, least = 0x80;
    else if ((c & 0xf0) == 0xe0)
      need = 2, value = c & 0x0f, least = 0x800;
    else if ((c & 0xf8) == 0xf0)
      need = 3, value = c & 0x07, least = 0x10000;
    else
      return false;
    if (n - i <= need)
      return false;
    for (size_t k = 1; k <= need; k++) {
      if ((p[i + k] & 0xc0) != 0x80)
        return false;
      value = value << 6 | (p[i + k] & 0x3f);
    }
    if (value < least || value > 0x10ffff || (value >= 0xd800 && value <= 0xdfff))
      return false;
    i += need + 1;
  }
  return true;
}

bool Span::zero() const {
  for (uint64_t i = 0; i < size; i++)
    if (data[i])
      return false;
  return true;
}

std::string_view Span::cstring(uint64_t offset, uint64_t *end) const {
  require(offset < size, "string-outside-input");
  auto *nul = static_cast<const uint8_t *>(std::memchr(data + offset, 0, size - offset));
  require(nul != nullptr, "unterminated-string");
  std::string_view name(reinterpret_cast<const char *>(data + offset), nul - (data + offset));
  require(validUtf8(name), "name-not-utf8");
  if (end)
    *end = offset + name.size() + 1;
  return name;
}

std::string_view Span::fixedName(uint64_t offset, uint64_t width) const {
  auto *p = reinterpret_cast<const char *>(at(offset, width));
  return {p, strnlen(p, width)};
}

uint64_t uleb(Span data, uint64_t &offset) {
  uint64_t value = 0;
  for (unsigned shift = 0; shift < 70; shift += 7) {
    require(offset < data.size, "uleb-truncated");
    uint8_t byte = data.data[offset++];
    require(shift != 63 || byte <= 1, "uleb-overflow");
    value |= static_cast<uint64_t>(byte & 127) << shift;
    if (!(byte & 128))
      return value;
  }
  refuse("uleb-overflow");
}

int64_t sleb(Span data, uint64_t &offset) {
  __int128 value = 0;
  for (unsigned shift = 0; shift < 70; shift += 7) {
    uint8_t byte = data.u8(offset);
    offset++;
    value |= static_cast<__int128>(byte & 127) << shift;
    if (!(byte & 128)) {
      if (byte & 64)
        value -= static_cast<__int128>(1) << (shift + 7);
      require(value >= INT64_MIN && value <= INT64_MAX, "sleb-overflow");
      return static_cast<int64_t>(value);
    }
  }
  refuse("sleb-overflow");
}

} // namespace cache
