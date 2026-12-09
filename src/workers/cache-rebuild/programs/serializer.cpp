#include "serializer.h"
#include "hao_worker.h"
#include "llvm/Support/FormatVariadic.h"
#include <iomanip>
#include <set>
#include <sstream>

namespace intake {
namespace {
void tsvField(const std::string &s) {
  require(!s.empty() && s.find_first_of("\n\t") == std::string::npos &&
              s.find('\0') == std::string::npos,
          "serializer-path");
}
} // namespace
std::map<std::string, std::string>
serializerInputs(const fs::path &manifest, const std::string &sha,
                 const fs::path &root, const fs::path &directory, bool batch) {
  File input(manifest);
  require(input.size <= 64ULL << 20, "serializer-manifest-size", manifest);
  auto bytes = input.read(0, input.size);
  input.verify();
  require(digest(bytes) == sha, "serializer-manifest-changed", manifest);
  auto value =
      parseJson(llvm::StringRef(reinterpret_cast<const char *>(bytes.data()),
                                bytes.size()),
                manifest);
  auto &m = object(value, manifest);
  require(m.getInteger("schema").value_or(0) == 1 &&
              m.getString("coverage").value_or("") == "explicit-inputs",
          "serializer-manifest-format", manifest);
  auto *records = m.getArray("files"), *programs = m.getArray("programs");
  require(records && programs && !programs->empty(),
          "serializer-manifest-inventory", manifest);
  std::map<std::string, std::string> files;
  int64_t total = 0;
  for (const auto &v : *records) {
    auto n = object(v, manifest).getInteger("size");
    require(n && *n >= 0 && *n <= INT64_MAX - total, "serializer-input-size",
            manifest);
    total += *n;
  }
  hao_total(total);
  for (const auto &v : *records) {
    running();
    auto &record = object(v, manifest);
    auto virt = field(record, "virtual_path", manifest);
    tsvField(virt);
    fs::path path(virt);
    require(path.is_absolute() && path.lexically_normal().string() == virt &&
                std::find(path.begin(), path.end(), fs::path("..")) ==
                    path.end() &&
                !files.count(virt),
            "serializer-virtual-path", path);
    File physical(root / field(record, "path", manifest), cache::InputUse::programView);
    tsvField(physical.path.string());
    auto size = record.getInteger("size");
    require(size && *size >= 0 && uint64_t(*size) == physical.size,
            "serializer-input-size", physical.path);
    physical.hash();
    physical.verify();
    require(physical.sha == field(record, "sha256", manifest),
            "serializer-input-digest", physical.path);
    files.emplace(std::move(virt), physical.path.string());
  }
  std::map<std::string, std::string> outputs;
  auto &mapping = outputs["root.tsv"];
  for (const auto &[virt, physical] : files)
    mapping += virt + '\t' + physical + '\n';
  std::set<std::string> unique;
  json::Array paths;
  std::string physicalMain;
  std::ostringstream lines;
  tsvField(directory.string());
  for (const auto &v : *programs) {
    auto p = v.getAsString();
    require(bool(p), "serializer-program");
    auto path = p->str();
    require(files.count(path) && unique.insert(path).second,
            "serializer-program", path);
    if (paths.empty())
      physicalMain = files.at(path);
    if (batch) {
      std::ostringstream stem;
      stem << "program-" << std::setfill('0') << std::setw(4) << paths.size();
      auto prefix = (directory / stem.str()).string();
      lines << path << '\t' << prefix << ".pbl\t" << prefix << ".log\n";
    }
    paths.push_back(path);
  }
  if (batch)
    outputs["batch.tsv"] = lines.str();
  json::Object args{{"programs", std::move(paths)}, {"main", physicalMain}};
  outputs["arguments.json"] =
      llvm::formatv("{0}\n", json::Value(std::move(args))).str();
  return outputs;
}
} // namespace intake
