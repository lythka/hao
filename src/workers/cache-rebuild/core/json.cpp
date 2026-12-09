#include "json.h"
#include <algorithm>
#include <charconv>
#include <cmath>

namespace cache::json {

Object::Object() = default;
Object::Object(const Object &) = default;
Object::Object(Object &&) noexcept = default;
Object &Object::operator=(Object other) {
  rows.swap(other.rows);
  index.swap(other.index);
  return *this;
}
Object::~Object() = default;
size_t Object::size() const { return rows.size(); }
const std::vector<std::pair<std::string, Value>> &Object::members() const { return rows; }
std::vector<std::pair<std::string, Value>> &Object::members() { return rows; }
const Value *Object::find(std::string_view key) const {
  auto it = index.find(key);
  return it == index.end() ? nullptr : &rows[it->second].second;
}
Value *Object::find(std::string_view key) {
  auto it = index.find(key);
  return it == index.end() ? nullptr : &rows[it->second].second;
}
const Value &Object::at(std::string_view key) const {
  auto *value = find(key);
  require(value != nullptr, "json-key-missing", [&] { return std::string(key); });
  return *value;
}
Value &Object::set(std::string key, Value value) {
  auto it = index.find(key);
  if (it != index.end()) {
    rows[it->second].second = std::move(value);
    return rows[it->second].second;
  }
  index.emplace(key, rows.size());
  rows.emplace_back(std::move(key), std::move(value));
  return rows.back().second;
}
bool Object::erase(std::string_view key) {
  auto it = index.find(key);
  if (it == index.end())
    return false;
  size_t at = it->second;
  rows.erase(rows.begin() + at);
  index.erase(it);
  for (auto &entry : index)
    if (entry.second > at)
      entry.second--;
  return true;
}

bool Value::boolean() const {
  require(kind_ == Bool, "json-kind");
  return n.b;
}
uint64_t Value::u64() const {
  require(kind_ == Uint || (kind_ == Int && n.i >= 0), "json-kind");
  return kind_ == Uint ? n.u : static_cast<uint64_t>(n.i);
}
int64_t Value::i64() const {
  require(kind_ == Int || (kind_ == Uint && n.u <= static_cast<uint64_t>(INT64_MAX)), "json-kind");
  return kind_ == Int ? n.i : static_cast<int64_t>(n.u);
}
double Value::real() const {
  require(kind_ == Double, "json-kind");
  return n.d;
}
const std::string &Value::str() const {
  require(kind_ == String, "json-kind");
  return s;
}
const Array &Value::list() const {
  require(kind_ == List, "json-kind");
  return *a;
}
const Object &Value::dict() const {
  require(kind_ == Dict, "json-kind");
  return *o;
}
Array &Value::list() {
  require(kind_ == List, "json-kind");
  if (a.use_count() > 1)
    a = std::make_shared<Array>(*a);
  return *a;
}
Object &Value::dict() {
  require(kind_ == Dict, "json-kind");
  if (o.use_count() > 1)
    o = std::make_shared<Object>(*o);
  return *o;
}
bool Value::operator==(const Value &other) const {
  if (isInteger() && other.isInteger()) {
    bool negative = kind_ == Int && n.i < 0, otherNegative = other.kind_ == Int && other.n.i < 0;
    if (negative || otherNegative)
      return negative && otherNegative && n.i == other.n.i;
    return u64() == other.u64();
  }
  if (kind_ != other.kind_)
    return false;
  switch (kind_) {
  case Null:
    return true;
  case Bool:
    return n.b == other.n.b;
  case Double:
    return n.d == other.n.d;
  case String:
    return s == other.s;
  case List:
    return a == other.a || *a == *other.a;
  case Dict: {
    if (o == other.o)
      return true;
    if (o->size() != other.o->size())
      return false;
    for (auto &[key, value] : o->members()) {
      auto *theirs = other.o->find(key);
      if (!theirs || !(value == *theirs))
        return false;
    }
    return true;
  }
  default:
    return false;
  }
}

namespace {

struct Parser {
  std::string_view text;
  size_t at = 0;
  unsigned depth = 0;

  [[noreturn]] void bad() { refuse("json-invalid", std::to_string(at)); }
  void space() {
    while (at < text.size() && (text[at] == ' ' || text[at] == '\n' || text[at] == '\t' || text[at] == '\r'))
      at++;
  }
  bool take(char c) {
    if (at < text.size() && text[at] == c) {
      at++;
      return true;
    }
    return false;
  }
  void word(std::string_view w) {
    if (text.substr(at, w.size()) != w)
      bad();
    at += w.size();
  }
  unsigned hex4() {
    if (text.size() - at < 4)
      bad();
    unsigned value = 0;
    for (int i = 0; i < 4; i++) {
      char c = text[at++];
      value <<= 4;
      if (c >= '0' && c <= '9')
        value |= c - '0';
      else if (c >= 'a' && c <= 'f')
        value |= c - 'a' + 10;
      else if (c >= 'A' && c <= 'F')
        value |= c - 'A' + 10;
      else
        bad();
    }
    return value;
  }
  static void utf8(std::string &out, uint32_t c) {
    if (c < 0x80)
      out += static_cast<char>(c);
    else if (c < 0x800)
      out += static_cast<char>(0xc0 | c >> 6), out += static_cast<char>(0x80 | (c & 63));
    else if (c < 0x10000)
      out += static_cast<char>(0xe0 | c >> 12), out += static_cast<char>(0x80 | ((c >> 6) & 63)),
          out += static_cast<char>(0x80 | (c & 63));
    else
      out += static_cast<char>(0xf0 | c >> 18), out += static_cast<char>(0x80 | ((c >> 12) & 63)),
          out += static_cast<char>(0x80 | ((c >> 6) & 63)), out += static_cast<char>(0x80 | (c & 63));
  }
  std::string string() {
    std::string out;
    while (true) {
      if (at >= text.size())
        bad();
      unsigned char c = text[at++];
      if (c == '"')
        return out;
      if (c < 0x20)
        bad();
      if (c != '\\') {
        out += static_cast<char>(c);
        continue;
      }
      if (at >= text.size())
        bad();
      switch (text[at++]) {
      case '"': out += '"'; break;
      case '\\': out += '\\'; break;
      case '/': out += '/'; break;
      case 'b': out += '\b'; break;
      case 'f': out += '\f'; break;
      case 'n': out += '\n'; break;
      case 'r': out += '\r'; break;
      case 't': out += '\t'; break;
      case 'u': {
        uint32_t c1 = hex4();
        if (c1 >= 0xd800 && c1 < 0xdc00 && text.substr(at, 2) == "\\u") {
          size_t keep = at;
          at += 2;
          uint32_t c2 = hex4();
          if (c2 >= 0xdc00 && c2 < 0xe000) {
            utf8(out, 0x10000 + ((c1 - 0xd800) << 10) + (c2 - 0xdc00));
            break;
          }
          at = keep;
        }
        // A lone low surrogate U+DC80..U+DCFF stands for one raw byte (Python's surrogateescape); dump writes it
        // back the same way.
        if (c1 >= 0xdc80 && c1 <= 0xdcff)
          out += static_cast<char>(c1 - 0xdc00);
        else if (c1 >= 0xd800 && c1 < 0xe000)
          bad();
        else
          utf8(out, c1);
        break;
      }
      default:
        bad();
      }
    }
  }
  Value number() {
    size_t start = at;
    bool integer = true;
    take('-');
    if (at >= text.size())
      bad();
    if (text[at] == '0')
      at++;
    else if (text[at] >= '1' && text[at] <= '9')
      while (at < text.size() && isdigit(static_cast<unsigned char>(text[at])))
        at++;
    else
      bad();
    if (at < text.size() && text[at] == '.') {
      integer = false;
      at++;
      size_t digits = at;
      while (at < text.size() && isdigit(static_cast<unsigned char>(text[at])))
        at++;
      if (at == digits)
        bad();
    }
    if (at < text.size() && (text[at] == 'e' || text[at] == 'E')) {
      integer = false;
      at++;
      if (at < text.size() && (text[at] == '+' || text[at] == '-'))
        at++;
      size_t digits = at;
      while (at < text.size() && isdigit(static_cast<unsigned char>(text[at])))
        at++;
      if (at == digits)
        bad();
    }
    auto token = text.substr(start, at - start);
    if (integer) {
      if (token[0] == '-') {
        int64_t value;
        auto r = std::from_chars(token.data(), token.data() + token.size(), value);
        require(r.ec == std::errc() && r.ptr == token.data() + token.size(), "json-integer-range");
        return Value(static_cast<long long>(value));
      }
      uint64_t value;
      auto r = std::from_chars(token.data(), token.data() + token.size(), value);
      require(r.ec == std::errc() && r.ptr == token.data() + token.size(), "json-integer-range");
      return Value(static_cast<unsigned long long>(value));
    }
    return Value(strtod(std::string(token).c_str(), nullptr));
  }
  Value value() {
    space();
    if (at >= text.size())
      bad();
    require(++depth <= 512, "json-depth");
    Value result;
    char c = text[at];
    if (c == '{') {
      at++;
      Object object;
      space();
      if (!take('}')) {
        while (true) {
          space();
          if (!take('"'))
            bad();
          auto key = string();
          space();
          if (!take(':'))
            bad();
          require(object.find(key) == nullptr, "json-duplicate-key", [&] { return key; });
          object.set(std::move(key), value());
          space();
          if (take('}'))
            break;
          if (!take(','))
            bad();
        }
      }
      result = Value(std::move(object));
    } else if (c == '[') {
      at++;
      Array array;
      space();
      if (!take(']')) {
        while (true) {
          array.push_back(value());
          space();
          if (take(']'))
            break;
          if (!take(','))
            bad();
        }
      }
      result = Value(std::move(array));
    } else if (c == '"') {
      at++;
      result = Value(string());
    } else if (c == 't') {
      word("true");
      result = Value(true);
    } else if (c == 'f') {
      word("false");
      result = Value(false);
    } else if (c == 'n') {
      word("null");
    } else {
      result = number();
    }
    depth--;
    return result;
  }
};

uint32_t point(std::string_view s, size_t &i);

void escape(std::string &out, std::string_view s) {
  static const char digits[] = "0123456789abcdef";
  auto unit = [&](unsigned c) {
    out += "\\u";
    for (int shift = 12; shift >= 0; shift -= 4)
      out += digits[(c >> shift) & 15];
  };
  out += '"';
  auto *p = reinterpret_cast<const uint8_t *>(s.data());
  size_t n = s.size(), i = 0;
  while (i < n) {
    uint8_t c = p[i];
    if (c < 0x80) {
      switch (c) {
      case '"': out += "\\\""; break;
      case '\\': out += "\\\\"; break;
      case '\n': out += "\\n"; break;
      case '\r': out += "\\r"; break;
      case '\t': out += "\\t"; break;
      case '\b': out += "\\b"; break;
      case '\f': out += "\\f"; break;
      default:
        if (c < 0x20)
          unit(c);
        else
          out += static_cast<char>(c);
      }
      i++;
      continue;
    }
    uint32_t value = point(s, i); // a byte that is not UTF-8 comes back in Python's surrogateescape form
    if (value >= 0x10000) {
      value -= 0x10000;
      unit(0xd800 + (value >> 10));
      unit(0xdc00 + (value & 0x3ff));
    } else {
      unit(value);
    }
  }
  out += '"';
}

// One code point of S at I, as Python sees the string: a byte that is not UTF-8 is U+DC00 + byte.
uint32_t point(std::string_view s, size_t &i) {
  auto *p = reinterpret_cast<const uint8_t *>(s.data());
  uint8_t c = p[i];
  size_t need = c < 0x80 ? 0 : (c & 0xe0) == 0xc0 ? 1 : (c & 0xf0) == 0xe0 ? 2 : (c & 0xf8) == 0xf0 ? 3 : 4;
  if (need == 0) {
    i++;
    return c;
  }
  if (need < 4 && s.size() - i > need && validUtf8(s.substr(i, need + 1))) {
    uint32_t value = c & (0x3f >> need);
    for (size_t k = 1; k <= need; k++)
      value = value << 6 | (p[i + k] & 0x3f);
    i += need + 1;
    return value;
  }
  i++;
  return 0xdc00 + c;
}

// Python orders str keys by code point. For valid UTF-8 that is byte order; raw bytes need the long way.
bool before(std::string_view x, std::string_view y) {
  if (validUtf8(x) && validUtf8(y))
    return x < y;
  size_t i = 0, j = 0;
  while (i < x.size() && j < y.size()) {
    uint32_t a = point(x, i), b = point(y, j);
    if (a != b)
      return a < b;
  }
  return i == x.size() && j < y.size();
}

// repr(float) of Python: the shortest digits that read back, exponent form below 1e-4 and from 1e16.
void real(std::string &out, double d) {
  require(std::isfinite(d), "json-float");
  char buffer[40];
  auto r = std::to_chars(buffer, buffer + sizeof buffer, d, std::chars_format::scientific);
  std::string_view text(buffer, r.ptr - buffer);
  size_t e = text.find('e');
  std::string digits;
  bool negative = text[0] == '-';
  for (char c : text.substr(0, e))
    if (isdigit(static_cast<unsigned char>(c)))
      digits += c;
  int exponent = atoi(std::string(text.substr(e + 1)).c_str());
  while (digits.size() > 1 && digits.back() == '0')
    digits.pop_back();
  if (negative)
    out += '-';
  if (exponent < -4 || exponent >= 16) {
    out += digits[0];
    if (digits.size() > 1)
      out += '.', out += digits.substr(1);
    out += 'e';
    out += exponent < 0 ? '-' : '+';
    int magnitude = abs(exponent);
    if (magnitude < 10)
      out += '0';
    out += std::to_string(magnitude);
  } else if (exponent < 0) {
    out += "0.";
    out.append(-exponent - 1, '0');
    out += digits;
  } else {
    size_t whole = static_cast<size_t>(exponent) + 1;
    if (digits.size() <= whole) {
      out += digits;
      out.append(whole - digits.size(), '0');
      out += ".0";
    } else {
      out += digits.substr(0, whole);
      out += '.';
      out += digits.substr(whole);
    }
  }
}

void write(std::string &out, const Value &v, const Style &style, unsigned level) {
  auto newline = [&](unsigned l) {
    if (style.indent) {
      out += '\n';
      out.append(2 * l, ' ');
    }
  };
  switch (v.kind()) {
  case Value::Null: out += "null"; break;
  case Value::Bool: out += v.boolean() ? "true" : "false"; break;
  case Value::Int: out += std::to_string(v.i64()); break;
  case Value::Uint: out += std::to_string(v.u64()); break;
  case Value::Double: real(out, v.real()); break;
  case Value::String: escape(out, v.str()); break;
  case Value::List: {
    auto &list = v.list();
    if (list.empty()) {
      out += "[]";
      break;
    }
    out += '[';
    for (size_t i = 0; i < list.size(); i++) {
      if (i)
        out += ',';
      newline(level + 1);
      write(out, list[i], style, level + 1);
    }
    newline(level);
    out += ']';
    break;
  }
  case Value::Dict: {
    auto &members = v.dict().members();
    if (members.empty()) {
      out += "{}";
      break;
    }
    std::vector<const std::pair<std::string, Value> *> order;
    order.reserve(members.size());
    for (auto &m : members)
      order.push_back(&m);
    if (style.sortKeys)
      std::sort(order.begin(), order.end(), [](auto *x, auto *y) { return before(x->first, y->first); });
    out += '{';
    for (size_t i = 0; i < order.size(); i++) {
      if (i)
        out += ',';
      newline(level + 1);
      escape(out, order[i]->first);
      out += style.indent ? ": " : ":";
      write(out, order[i]->second, style, level + 1);
    }
    newline(level);
    out += '}';
    break;
  }
  }
}

} // namespace

Value parse(std::string_view text) {
  Parser p{text};
  Value v = p.value();
  p.space();
  if (p.at != text.size())
    p.bad();
  return v;
}

void quote(std::string &out, std::string_view s) { escape(out, s); }
bool keyBefore(std::string_view a, std::string_view b) { return before(a, b); }

void Stream::item() {
  if (buffer.size() >= (1 << 20)) {
    sink(buffer);
    buffer.clear();
  }
  if (levels.empty())
    return;
  Level &level = levels.back();
  if (level.object) {
    require(keyed, "json-stream-value-without-key");
    keyed = false;
    return;
  }
  if (level.count++)
    buffer += ',';
  buffer += '\n';
  buffer.append(2 * levels.size(), ' ');
}

void Stream::key(std::string_view name) {
  require(!levels.empty() && levels.back().object && !keyed, "json-stream-key-outside-object");
  Level &level = levels.back();
  require(level.count == 0 || before(level.lastKey, name), "json-stream-key-order");
  level.lastKey.assign(name);
  if (level.count++)
    buffer += ',';
  buffer += '\n';
  buffer.append(2 * levels.size(), ' ');
  escape(buffer, name);
  buffer += ": ";
  keyed = true;
}

void Stream::beginObject() {
  item();
  buffer += '{';
  levels.push_back({true, 0, {}});
}

void Stream::beginArray() {
  item();
  buffer += '[';
  levels.push_back({false, 0, {}});
}

void Stream::end() {
  require(!levels.empty() && !keyed, "json-stream-end");
  Level level = levels.back();
  levels.pop_back();
  if (level.count) {
    buffer += '\n';
    buffer.append(2 * levels.size(), ' ');
  }
  buffer += level.object ? '}' : ']';
}

void Stream::number(uint64_t v) {
  item();
  buffer += std::to_string(v);
}
void Stream::integer(int64_t v) {
  item();
  buffer += std::to_string(v);
}
void Stream::string(std::string_view v) {
  item();
  escape(buffer, v);
}
void Stream::boolean(bool v) {
  item();
  buffer += v ? "true" : "false";
}
void Stream::null() {
  item();
  buffer += "null";
}
void Stream::value(const Value &whole) {
  item();
  write(buffer, whole, Style{}, static_cast<unsigned>(levels.size()));
}
void Stream::finish(bool newline) {
  require(levels.empty(), "json-stream-unfinished");
  if (newline)
    buffer += '\n';
  sink(buffer);
  buffer.clear();
}

std::string dump(const Value &value, Style style) {
  std::string out;
  write(out, value, style, 0);
  return out;
}

} // namespace cache::json
