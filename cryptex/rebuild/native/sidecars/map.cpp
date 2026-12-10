#include "../intake.h"
#include "model.h"
#include "hao_worker.h"
#include <iomanip>
#include <sstream>

namespace intake {
namespace {
const json::Array &array(const json::Object &o, const char *key) {
  auto *a = o.getArray(key);
  require(a, "map-records");
  return *a;
}
uint64_t number(const json::Object &o, const char *key) {
  const auto *value = o.get(key);
  auto n = value ? value->getAsUINT64() : llvm::Optional<uint64_t>();
  require(n.has_value(), "map-number");
  return *n;
}
void span(std::ostringstream &s, const json::Object &record, int width) {
  auto start = number(record, "padr"), size = number(record, "size");
  require(size <= UINT64_MAX - start, "map-span");
  s << std::uppercase << std::hex << std::setfill('0') << "0x" << std::setw(width)
    << start << " -> 0x" << std::setw(width) << start + size << '\n'
    << std::dec << std::setfill(' ');
}
}
std::map<std::string, std::string> renderMap(const fs::path &model) {
  File input(model);
  require(input.size <= 128U * 1024 * 1024, "map-model-size", model);
  auto bytes = input.read(0, input.size);
  input.verify();
  auto value = parseJson(llvm::StringRef(reinterpret_cast<char *>(bytes.data()), bytes.size()), model);
  const auto &o = object(value, model);
  return {{"cache.map", encodeMap(o)}};
}
std::string encodeMap(const json::Object &o) {
  std::ostringstream text;
  for (const auto &record : array(o, "mappings")) {
    running();
    const auto &m = object(record, {});
    auto perm = number(m, "prot"), size = number(m, "size");
    require(perm == 1 || perm == 3 || perm == 5, "map-protection");
    bool mb = size > 1024 * 1024;
    text << "mapping  " << (perm == 1 ? "RO" : perm == 3 ? "RW" : "EX")
         << ' ' << std::setw(4) << size / (mb ? 1024 * 1024 : 1024)
         << (mb ? "MB " : "KB ");
    span(text, m, 0);
  }
  text << "\n\n";
  const auto &images = array(o, "images");
  hao_total(images.size());
  for (const auto &record : images) {
    running();
    const auto &image = object(record, {});
    text << field(image, "name", {}) << '\n';
    for (const auto &segment : array(image, "segments")) {
      const auto &seg = object(segment, {});
      text << '\t' << std::setw(16) << field(seg, "name", {}) << ' ';
      span(text, seg, 8);
    }
    text << '\n';
    hao_add(1);
  }
  return text.str();
}
}
