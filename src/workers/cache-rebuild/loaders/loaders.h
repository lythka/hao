// The rebuild's last part in one operation: from the family the conformance stage wrote to the finished family.
// Python's reference: dyld_rebuild/producer.py (_loaders, serialize, the end of _build), run_loaders.py,
// program_pool.py, tools/finalize-cached-loaders.py and tools/finalize-program-loaders.py.
#pragma once
#include "../core/check.h"
#include "../intake.h"
#include <array>
#include <map>
#include <optional>
#include <string>
#include <utility>
#include <vector>

namespace loaders {
namespace fs = std::filesystem;

// The image's volumes as run_loaders.FilesystemViews sees them: system, os, app and data, and the System's
// firmlink table. Only paths below these roots are ever read.
class Views {
public:
  std::map<std::string, fs::path> roots; // a view not given is absent
  std::vector<std::pair<std::string, std::string>> firmlinks; // (prefix, target in data), longest prefix first
  explicit Views(const std::map<std::string, std::string> &given);
  // The file LOGICAL names in the views, following their links; nullopt when no view has it. Refuses
  // "views-missing" when the path needs a view that was not given.
  std::optional<fs::path> resolve(std::string logical) const;
};
// posixpath.normpath for an absolute path.
std::string normalize(const std::string &path);
// Whether the first bytes of a Mach-O file (thin or fat) have an x86_64 slice (run_loaders.has_x86_64).
bool hasX86_64(cache::Span head);
// The LC_UUID of the x86_64 slice of the file at PATH, or nullopt (producer.x86_64_uuid; nullopt also when the file
// cannot be read as Mach-O).
std::optional<std::array<uint8_t, 16>> x86_64Uuid(const fs::path &path);

// One loader of a PrebuiltLoaderSet (loader_generation.read_set, the fields this part uses).
struct Loader {
  std::string path;
  uint32_t offset;
  uint16_t flags;
  std::array<uint8_t, 16> uuid;
};
std::vector<Loader> readSet(cache::Span set, uint32_t cachedCount, bool app);
// The main loader of a program set (program_pool.main_identity).
struct MainIdentity {
  std::string path, cdhash; // cdhash empty when the loader has no file validation
  bool checkCdhash = false;
};
MainIdentity mainIdentity(cache::Span set);
// The dyld path trie of ENTRIES (path -> value below LIMIT), as lookup_tables.write_path_trie writes it.
std::string writePathTrie(const std::map<std::string, uint64_t> &entries, uint64_t limit);
} // namespace loaders
