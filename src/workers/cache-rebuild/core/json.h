// JSON documents at the seams, written exactly as Python's json.dump writes them (indent=2 or compact, keys
// sorted or in insertion order, non-ASCII escaped), so a native phase and the Python phase make the same bytes.
#pragma once
#include "check.h"
#include <map>
#include <memory>
#include <string>
#include <utility>
#include <vector>

namespace cache::json {

class Value;
using Array = std::vector<Value>;

// Members in insertion order, as a Python dict keeps them.
class Object {
  std::vector<std::pair<std::string, Value>> rows;
  std::map<std::string, size_t, std::less<>> index;

public:
  Object();
  Object(const Object &);
  Object(Object &&) noexcept;
  Object &operator=(Object);
  ~Object();
  size_t size() const;
  const Value *find(std::string_view key) const;
  Value *find(std::string_view key);
  const Value &at(std::string_view key) const; // refuses "json-key-missing"
  Value &set(std::string key, Value value);     // replaces in place or appends
  bool erase(std::string_view key);
  const std::vector<std::pair<std::string, Value>> &members() const;
  std::vector<std::pair<std::string, Value>> &members();
};

class Value {
public:
  enum Kind { Null, Bool, Int, Uint, Double, String, List, Dict };

private:
  Kind kind_ = Null;
  union {
    bool b;
    int64_t i;
    uint64_t u;
    double d;
  } n{};
  std::string s;
  std::shared_ptr<Array> a;  // shared on copy until written: plans repeat large subtrees
  std::shared_ptr<Object> o;

public:
  Value() = default;
  Value(std::nullptr_t) {}
  Value(bool v) : kind_(Bool) { n.b = v; }
  Value(int v) : kind_(Int) { n.i = v; }
  Value(long v) : kind_(Int) { n.i = v; }
  Value(long long v) : kind_(Int) { n.i = v; }
  Value(unsigned v) : kind_(Uint) { n.u = v; }
  Value(unsigned long v) : kind_(Uint) { n.u = v; }
  Value(unsigned long long v) : kind_(Uint) { n.u = v; }
  Value(double v) : kind_(Double) { n.d = v; }
  Value(const char *v) : kind_(String), s(v) {}
  Value(std::string v) : kind_(String), s(std::move(v)) {}
  Value(std::string_view v) : kind_(String), s(v) {}
  Value(Array v) : kind_(List), a(std::make_shared<Array>(std::move(v))) {}
  Value(Object v) : kind_(Dict), o(std::make_shared<Object>(std::move(v))) {}

  Kind kind() const { return kind_; }
  bool isNull() const { return kind_ == Null; }
  bool isString() const { return kind_ == String; }
  bool isInteger() const { return kind_ == Int || kind_ == Uint; }
  // Each getter refuses "json-kind" when the value is of another kind.
  bool boolean() const;
  uint64_t u64() const; // an integer that is not negative
  int64_t i64() const;
  double real() const;
  const std::string &str() const;
  const Array &list() const;
  const Object &dict() const;
  Array &list();   // copies first when shared
  Object &dict();
  const Value &at(std::string_view key) const { return dict().at(key); }
  const Value *find(std::string_view key) const { return kind_ == Dict ? o->find(key) : nullptr; }
  bool operator==(const Value &other) const;
  bool operator!=(const Value &other) const { return !(*this == other); }
};

// Refuses "json-invalid" on anything Python's json.loads refuses, and on duplicate keys.
Value parse(std::string_view text);

struct Style {
  bool indent = true;    // indent=2; false: separators (',', ':')
  bool sortKeys = true;
};
// json.dumps(value, ...): no trailing newline.
std::string dump(const Value &value, Style style = {});

} // namespace cache::json
