#include "hao_worker.h"
#include "intake.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/FormatVariadic.h"
#include <algorithm>
#include <limits>
#include <set>

namespace intake {
namespace {
using Obj = json::Object;
using Array = json::Array;
using Value = json::Value;

const Value &value(const Obj &o, llvm::StringRef key) {
  auto *v = o.get(key);
  require(v, "objc-package-field");
  return *v;
}
const Obj &dict(const Value &v) {
  auto *o = v.getAsObject();
  require(o, "objc-package-object");
  return *o;
}
const Array &array(const Value &v) {
  auto *a = v.getAsArray();
  require(a, "objc-package-array");
  return *a;
}
const Obj &child(const Obj &o, llvm::StringRef key) {
  return dict(value(o, key));
}
std::string str(const Obj &o, llvm::StringRef key) { return field(o, key, {}); }
int64_t number(const Value &v) {
  if (auto i = v.getAsInteger()) {
    require(*i >= 0, "objc-package-number");
    return *i;
  }
  auto text = v.getAsString();
  uint64_t n;
  require(text && !text->getAsInteger(0, n) && n <= INT64_MAX,
          "objc-package-number");
  return static_cast<int64_t>(n);
}
int64_t num(const Obj &o, llvm::StringRef k) { return number(value(o, k)); }
struct Doc {
  Value contents;
  std::string sha;
  fs::path path;
  const Obj &obj() const { return dict(contents); }
};
Doc document(const fs::path &path) {
  File f(path);
  require(f.size <= 1024ull * 1024 * 1024, "objc-package-document-size", path);
  auto data = f.read(0, f.size);
  auto v = parseJson(
      llvm::StringRef(reinterpret_cast<const char *>(data.data()), data.size()),
      path);
  f.verify();
  return {std::move(v), digest(data), f.path};
}
void checkedFile(const fs::path &path, int64_t size, llvm::StringRef expected) {
  File f(path);
  require(f.size == static_cast<uint64_t>(size), "objc-package-blob-size",
          path);
  f.hash();
  f.verify();
  require(f.sha == expected, "objc-package-blob-hash", path);
}
Obj pin(const Doc &d) {
  return Obj{{"path", d.path.string()}, {"sha256", d.sha}};
}
fs::path member(const fs::path &folder, const std::string &name) {
  require(!name.empty() && fs::path(name).filename() == name && name != "." &&
              name != "..",
          "objc-package-member");
  auto path = fs::canonical(folder / name);
  require(within(path, fs::canonical(folder)), "objc-package-member", path);
  return path;
}
int64_t width(const Value &v) {
  auto s = v.getAsString();
  require(s && s->size() % 2 == 0 &&
              std::all_of(s->begin(), s->end(),
                          [](char c) { return llvm::isHexDigit(c); }),
          "objc-package-hex");
  return static_cast<int64_t>(s->size() / 2);
}

struct Range {
  int64_t start, end;
};
Range range(int64_t start, int64_t length) {
  require(length <= INT64_MAX - start, "objc-package-range");
  return {start, start + length};
}
bool intersects(Range a, Range b) { return a.start < b.end && b.start < a.end; }

// Provider byte and pointer edits may coincide with one another. Only the
// global metadata package must be disjoint from every provider reservation.
void disjoint(std::vector<Range> own, const Obj &provider) {
  std::sort(own.begin(), own.end(), [](Range a, Range b) {
    return std::tie(a.start, a.end) < std::tie(b.start, b.end);
  });
  for (size_t i = 1; i < own.size(); ++i)
    require(own[i - 1].end <= own[i].start, "objc-package-global-overlap");
  for (auto key : {"byte_edits", "pointer_edits", "blobs"}) {
    for (auto &v : array(value(provider, key))) {
      const auto &r = dict(v);
      const int64_t size =
          llvm::StringRef(key) == "byte_edits"      ? width(value(r, "before"))
          : llvm::StringRef(key) == "pointer_edits" ? 8
                                                    : num(r, "size");
      Range test = range(num(r, "address"), size);
      auto at = std::lower_bound(
          own.begin(), own.end(), test.start,
          [](Range a, int64_t start) { return a.end <= start; });
      require(at == own.end() || !intersects(*at, test),
              "objc-package-provider-overlap");
    }
  }
}

// Preserve the producer's order within each typed table. Missing optional
// types are allowed. Reject unrelated shapes at this format boundary.
template <class Fn>
void ordered(const Obj &rows, std::initializer_list<const char *> order,
             Fn fn) {
  size_t seen = 0;
  for (auto k : order)
    if (auto *v = rows.get(k)) {
      fn(std::string(k), dict(*v));
      ++seen;
    }
  require(seen == rows.size(), "objc-package-table-kind");
}
} // namespace

std::map<std::string, std::string>
packageObjC(const fs::path &tables, const fs::path &headers,
            const fs::path &names, const fs::path &providerFile,
            const fs::path &allocationFile, const fs::path &exe) {
  auto t = document(tables / "report.json"),
       h = document(headers / "report.json"),
       n = document(names / "names.json");
  auto p = document(providerFile), a = document(allocationFile);
  require(str(child(t.obj(), "allocation"), "sha256") == a.sha &&
              str(h.obj(), "allocation_sha256") == a.sha &&
              str(n.obj(), "allocation_sha256") == a.sha,
          "objc-package-allocation");
  require(str(child(t.obj(), "metadata_plan"), "sha256") ==
              str(h.obj(), "metadata_plan_sha256"),
          "objc-package-plan");
  auto order = document(tables / "objc-order.json");
  auto &imgs = array(order.contents),
       &ids = array(value(h.obj(), "identities"));
  require(imgs.size() == ids.size(), "objc-package-order");
  for (size_t i = 0; i < ids.size(); ++i)
    require(imgs[i].getAsString() &&
                *imgs[i].getAsString() == str(dict(ids[i]), "image"),
            "objc-package-order");
  auto bootstrap = child(h.obj(), "loader_proof").getBoolean("bootstrap_only");
  require(bootstrap &&
              str(h.obj(), "mode") ==
                  (*bootstrap ? "bootstrap_only_header_blobs" : "header_blobs"),
          "objc-package-header-mode");
  Array blobs, files, edits;
  std::vector<Range> own;
  auto blob = [&](const Obj &r, const fs::path &path, const std::string &slot) {
    auto size = num(r, r.get("bytes") ? "bytes" : "size"),
         addr = num(r, "address");
    auto sha = str(r, "sha256");
    checkedFile(path, size, sha);
    auto &s = child(a.obj(), slot);
    require(addr == num(s, "address") && size <= num(s, "reserve"),
            "objc-package-reservation", path);
    blobs.push_back(Obj{{"reservation", slot},
                        {"address", addr},
                        {"path", path.string()},
                        {"size", size},
                        {"sha256", sha}});
    own.push_back(range(addr, size));
  };
  ordered(child(t.obj(), "tables"), {"selector", "class", "protocol"},
          [&](auto k, const Obj &r) {
            blob(r, member(tables, str(r, "file")), k);
          });
  ordered(child(h.obj(), "outputs"), {"ro", "rw", "imageinfo"},
          [&](auto k, const Obj &r) {
            blob(r, member(headers, str(r, "file")), k);
          });
  ordered(child(n.obj(), "pools"), {"classes", "protocols", "selectors"},
          [&](auto k, const Obj &r) {
            std::string slot = k == "classes"     ? "class_names"
                               : k == "protocols" ? "protocol_names"
                                                  : "selector_names";
            blob(r, member(names, k + ".bin"), slot);
          });
  auto &sw = child(h.obj(), "swift_outputs");
  ordered(sw, {"type", "metadata", "foreign", "descriptor_indexes"},
          [&](auto k, const Obj &r) {
            auto path = member(headers, str(r, "file"));
            auto size = num(r, "bytes"), addr = num(r, "address");
            auto sha = str(r, "sha256");
            checkedFile(path, size, sha);
            files.push_back(Obj{{"address", addr},
                                {"path", path.string()},
                                {"size", size},
                                {"sha256", sha},
                                {"expected_sha256", str(r, "expected_sha256")},
                                {"reason", "Swift owner-index remap " + k}});
            own.push_back(range(addr, size));
          });
  auto readEdits = [&](const fs::path &path, const std::string &expected,
                       const char *reason) {
    auto d = document(path);
    require(d.sha == expected, "objc-package-edits-hash", path);
    auto &rows = d.contents.getAsArray() ? *d.contents.getAsArray()
                                         : array(value(d.obj(), "edits"));
    for (auto &v : rows) {
      auto &r = dict(v);
      auto addr = num(r, "address");
      auto &before = value(r, "expected"), &after = value(r, "replacement");
      auto size = width(before);
      require(size == width(after), "objc-package-edit-width", path);
      edits.push_back(Obj{{"address", addr},
                          {"before", before},
                          {"after", after},
                          {"reason", reason}});
      own.push_back(range(addr, size));
    }
  };
  readEdits(headers / "root-edits.json", str(h.obj(), "root_edits_sha256"),
            "global ObjC root");
  readEdits(tables / "relative-list-index-edits.json",
            str(t.obj(), "relative_list_edits_sha256"),
            "conditional ObjC list owner index");
  disjoint(own, p.obj());
  std::stable_sort(edits.begin(), edits.end(),
                   [](const Value &a, const Value &b) {
                     return num(dict(a), "address") < num(dict(b), "address");
                   });
  File self(exe);
  self.hash();
  self.verify();
  Obj inputs{{"tables", pin(t)},
             {"headers", pin(h)},
             {"names", pin(n)},
             {"provider", pin(p)},
             {"allocation", pin(a)}};
  Obj result{
      {"schema", 1},
      {"mode", *bootstrap ? "global_objc_bootstrap" : "global_objc_final"},
      {"bootstrap_only", *bootstrap},
      {"final_publication_allowed", !*bootstrap},
      {"blobs", std::move(blobs)},
      {"file_edits", std::move(files)},
      {"byte_edits", std::move(edits)},
      {"pointer_edits", Array{}},
      {"inputs", std::move(inputs)},
      {"source_sha256", self.sha},
      {"provider_overlap_conflicts", 0},
      {"required_final_checks",
       Array{"Final cached PBL header population and cached-set regeneration "
             "identity",
             "Complete emitted-family ObjC/Swift rewalk and separately "
             "authorized native acceptance"}}};
  return {{"recipe.json",
           llvm::formatv("{0:2}\n", Value(std::move(result))).str()}};
}

std::map<std::string, std::string>
canonicalNames(const fs::path &allocationPath, const fs::path &missingPath,
               const fs::path &methodsPath, const fs::path &out) {
  auto allocation = document(allocationPath), missing = document(missingPath),
       methods = document(methodsPath);
  Obj names{{"schema", 1},
            {"allocation_sha256", allocation.sha},
            {"missing_names_sha256", missing.sha}};
  Obj pools, methodAddresses;
  std::map<std::string, std::string> files;
  auto sorted = [](const Value &arrayValue) {
    std::set<std::string> strings;
    for (auto &v : array(arrayValue)) {
      if (!(strings.size() % 65536))
        running();
      auto text = v.getAsString();
      require(text && !text->empty() && !text->contains('\0') &&
                  strings.insert(text->str()).second,
              "objc-name-string");
    }
    return strings;
  };
  for (auto [group, slot] : {std::pair{"selectors", "selector_names"},
                             {"classes", "class_names"},
                             {"protocols", "protocol_names"}}) {
    auto &layout = child(allocation.obj(), slot);
    const auto start = num(layout, "address"), reserve = num(layout, "reserve");
    require(reserve > 0 && reserve <= INT64_MAX - start, "objc-name-reserve");
    Obj locations;
    std::string bytes;
    auto append = [&](const std::string &s) {
      require(s.size() < static_cast<uint64_t>(reserve) - bytes.size(),
              "objc-name-overflow");
      auto addr = start + static_cast<int64_t>(bytes.size());
      bytes += s;
      bytes.push_back('\0');
      return addr;
    };
    for (auto &name : sorted(value(missing.obj(), group)))
      locations[name] = append(name);
    if (llvm::StringRef(group) == "selectors") {
      for (auto &name : sorted(methods.contents)) {
        auto *existing = locations.get(name);
        methodAddresses[name] = existing ? number(*existing) : append(name);
      }
    }
    std::string filename = std::string(group) + ".bin";
    std::string addr = "0x" + llvm::utohexstr(start, true);
    pools[group] = Obj{{"address", addr},
                       {"bytes", int64_t(bytes.size())},
                       {"reserve", reserve},
                       {"path", (out / filename).string()},
                       {"sha256", digest(llvm::arrayRefFromStringRef(bytes))}};
    names[group] = std::move(locations);
    files.emplace(filename, std::move(bytes));
  }
  names["pools"] = std::move(pools);
  files.emplace("names.json",
                llvm::formatv("{0:2}\n", Value(std::move(names))).str());
  files.emplace(
      "method-offsets.json",
      llvm::formatv("{0:2}\n", Value(std::move(methodAddresses))).str());
  return files;
}
std::map<std::string, std::string> objcHeaders(const fs::path &input) {
  auto doc = document(input);
  const auto &rows = array(value(doc.obj(), "rows"));
  auto bootstrap = doc.obj().getBoolean("bootstrap");
  require(bootstrap && !rows.empty() && rows.size() < 65536,
          "objc-header-rows");
  const auto &addresses = child(doc.obj(), "addresses");
  auto ro = num(addresses, "ro"), rw = num(addresses, "rw"),
       info = num(addresses, "imageinfo");
  for (auto start : {ro, rw, info})
    require(start > 0 && start % 8 == 0, "objc-header-alignment");
  require(ro <= INT64_MAX - (8 + 24 * int64_t(rows.size())) &&
              info <= INT64_MAX - 8 * int64_t(rows.size()),
          "objc-header-range");
  auto append = [](std::string &target, uint64_t value, unsigned bytes) {
    while (bytes--) {
      target.push_back(static_cast<char>(value & 255));
      value >>= 8;
    }
  };
  std::string header, writable, infos;
  append(header, rows.size(), 4);
  append(header, 24, 4);
  append(writable, rows.size(), 4);
  append(writable, 8, 4);
  writable.resize(8 + 8 * rows.size());
  int64_t prev = 0;
  for (size_t i = 0; i < rows.size(); ++i) {
    const auto &row = dict(rows[i]);
    auto mh = num(row, "mh"), pbl = num(row, "pbl"),
         version = num(row, "version"), flags = num(row, "flags");
    require(mh > prev && (*bootstrap ? pbl == 0 : pbl > 0),
            "objc-header-identity");
    require(version == 0 && flags <= UINT32_MAX && (flags & 8),
            "objc-header-imageinfo");
    auto field = ro + 8 + 24 * static_cast<int64_t>(i);
    require(*bootstrap || pbl != field + 16, "objc-header-loader-alias");
    append(header, mh - field, 8);
    append(header, info + 8 * static_cast<int64_t>(i) - (field + 8), 8);
    append(header, *bootstrap ? 0 : pbl - (field + 16), 8);
    append(infos, version, 4);
    append(infos, flags, 4);
    prev = mh;
  }
  return {{"ro.bin", std::move(header)},
          {"rw.bin", std::move(writable)},
          {"imageinfo.bin", std::move(infos)}};
}
} // namespace intake
