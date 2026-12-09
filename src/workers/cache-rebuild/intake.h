#pragma once
#include "core/files.h"
#include "llvm/ADT/ArrayRef.h"
#include "llvm/Support/JSON.h"
#include <filesystem>
#include <map>
#include <memory>
#include <stdexcept>
#include <string>
#include <sys/stat.h>
#include <vector>

namespace intake {
namespace fs = std::filesystem;
namespace json = llvm::json;
using Bytes = std::vector<uint8_t>;
struct Stop : std::runtime_error {
  const char *reason;
  fs::path path;
  Stop(const char *id, const fs::path &p)
      : std::runtime_error(id), reason(id), path(p) {}
};
void require(bool ok, const char *reason, const fs::path &path = {});
void running();
bool within(const fs::path &path, const fs::path &root);
fs::path rooted(const fs::path &root, const std::string &virtualPath);
std::string digest(llvm::ArrayRef<uint8_t> bytes);
std::string dumpJson(const json::Value &value, unsigned indent = 0,
                     bool newline = true);
json::Value parseJson(llvm::StringRef bytes, const fs::path &path);
const json::Object &object(const json::Value &value, const fs::path &path);
std::string field(const json::Object &value, llvm::StringRef key,
                  const fs::path &path);

class File {
  std::unique_ptr<cache::InputFile> input;

public:
  fs::path logical, path;
  uint64_t size, sliceOffset = 0, sliceSize = 0;
  std::string sha, sliceSha;
  explicit File(const fs::path &input, cache::InputUse use = cache::InputUse::ordinary);
  File(const File &) = delete;
  Bytes read(uint64_t offset, size_t length) const;
  void verify() const;
  void retainSource() const;
  void recordPageAudit(const std::string &hash) const;
  void hash();
  std::string audit(const std::function<void(cache::Sha256 *)> &check) const;
  json::Object record() const;
};
using Files = std::vector<std::unique_ptr<File>>;
void hashFiles(const Files &files, unsigned threads);
struct Request {
  fs::path system, os, selection, executable, identity;
  std::string build, identitySha;
  unsigned threads;
};
std::map<std::string, std::string> readInputs(const Request &);
std::map<std::string, std::string> auditSources(const fs::path &,
                                                const std::string &, bool total = true);
std::map<std::string, std::string> inspectFamily(const fs::path &, unsigned threads, bool reportMembers = false);
std::map<std::string, std::string> renderMap(const fs::path &);
std::map<std::string, std::string> renderAtlas(const fs::path &);
std::map<std::string, std::string> preserveRecipes(const fs::path &);
std::map<std::string, std::string>
packageObjC(const fs::path &tables, const fs::path &headers,
            const fs::path &names, const fs::path &provider,
            const fs::path &allocation, const fs::path &executable);
std::map<std::string, std::string> canonicalNames(const fs::path &allocation,
                                                  const fs::path &missing,
                                                  const fs::path &methods,
                                                  const fs::path &out);
std::map<std::string, std::string> checkObjCTable(const fs::path &fixture,
                                                  const fs::path &table);
std::map<std::string, std::string> objcHeaders(const fs::path &input);
} // namespace intake
