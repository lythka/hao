#include "../intake.h"
#include "hao_worker.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/FormatVariadic.h"
#include <map>
#include <set>

namespace intake {
namespace {
constexpr char base[] = "dyld_shared_cache_x86_64";
std::set<std::string> members(const fs::path &root) {
  std::set<std::string> result;
  for (const auto &entry : fs::directory_iterator(root)) {
    running();
    auto name = entry.path().filename().string();
    if (name.compare(0, sizeof(base) - 1, base) == 0) {
      require(fs::is_regular_file(entry.symlink_status()), "family-type", entry.path());
      result.insert(std::move(name));
    }
  }
  return result;
}
}

std::map<std::string, std::string> inspectFamily(const fs::path &root, unsigned threads, bool reportMembers) {
  const auto names = members(root);
  require(names.count(base), "missing-main-cache", root);
  Files opened;
  uint64_t bytes = 0;
  for (const auto &name : names) {
    auto file = std::make_unique<File>(root / name, cache::InputUse::fresh);
    require(bytes <= INT64_MAX && file->size <= INT64_MAX - bytes, "family-size", root);
    bytes += file->size;
    opened.push_back(std::move(file));
  }
  hao_total(bytes);
  const auto header = opened.front()->read(0, 104);
  require(memcmp(header.data(), "dyld_v1", 7) == 0, "cache-header", root / base);
  const auto hex = llvm::toHex(llvm::ArrayRef<uint8_t>(header).slice(88, 16), true);
  const auto uuid = hex.substr(0,8) + "-" + hex.substr(8,4) + "-" + hex.substr(12,4)
                  + "-" + hex.substr(16,4) + "-" + hex.substr(20);
  json::Object hashes;
  hashFiles(opened, threads);
  require(names == members(root), "family-changed", root);
  for (const auto &file : opened) {
    file->verify();
    const auto name = file->logical.filename().string();
    hashes[name] = file->sha;
    if (reportMembers)
      hao_file_known(name.c_str(), file->size, file->sha.c_str());
  }
  hao_count("files", opened.size());
  json::Value report(json::Object{{"cache_uuid", uuid}, {"files", std::move(hashes)}});
  return {{"family.json", llvm::formatv("{0:2}\n", report).str()}};
}
}
