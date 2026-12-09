#include "write.h"
#include "hao_worker.h"
#include <copyfile.h>
#include <unistd.h>

namespace intake {
namespace {
int checkStop(int, int stage, copyfile_state_t, const char *, const char *, void *) {
  return stage == COPYFILE_ERR || hao_stopping() ? COPYFILE_QUIT : COPYFILE_CONTINUE;
}
struct Scratch {
  fs::path directory;
  Scratch() {
    auto name = (fs::path(hao_out()) / ".family.XXXXXX").string();
    require(mkdtemp(name.data()), "staging-directory", hao_out());
    directory = name;
  }
  ~Scratch() {
    std::error_code ignored;
    fs::remove_all(directory, ignored);
  }
};
}
FamilyCopies::~FamilyCopies() {
  for (const auto &path : published)
    unlink(path.c_str());
}
void FamilyCopies::copy(const fs::path &root) {
  constexpr llvm::StringLiteral base("dyld_shared_cache_x86_64");
  Scratch scratch;
  std::vector<fs::path> paths;
  for (const auto &entry : fs::directory_iterator(root)) {
    auto name = entry.path().filename().string();
    llvm::StringRef suffix(name);
    if (!suffix.consume_front(base)) continue;
    require(suffix.empty() || (suffix.consume_front(".") && !suffix.empty() &&
            suffix.find_first_not_of("0123456789") == llvm::StringRef::npos),
            "unexpected-cache-member", entry.path());
    require(fs::is_regular_file(entry.symlink_status()), "family-type", entry.path());
    paths.push_back(entry.path());
  }
  std::sort(paths.begin(), paths.end());
  require(!paths.empty() && paths.front().filename() == base.str(), "missing-main-cache", root);
  uint64_t bytes = 0;
  for (const auto &path : paths) bytes += fs::file_size(path);
  hao_total(bytes);
  for (const auto &path : paths) {
    running();
    auto name = path.filename();
    auto temporary = scratch.directory / name;
    auto dest = fs::path(hao_out()) / name;
    auto state = copyfile_state_alloc();
    require(state, "copy-state", path);
    int rc = copyfile_state_set(state, COPYFILE_STATE_STATUS_CB, reinterpret_cast<const void *>(checkStop));
    if (!rc)
      rc = copyfile(path.c_str(), temporary.c_str(), state,
                    COPYFILE_ALL | COPYFILE_CLONE | COPYFILE_EXCL | COPYFILE_NOFOLLOW);
    auto error = errno;
    copyfile_state_free(state);
    running();
    if (rc) throw std::system_error(error, std::generic_category());
    require(fs::is_regular_file(fs::symlink_status(temporary)), "family-type", temporary);
    if (link(temporary.c_str(), dest.c_str()))
      throw std::system_error(errno, std::generic_category());
    published.push_back(dest);
    File written(dest);
    written.hash();
    hao_file_known(name.c_str(), written.size, written.sha.c_str());
  }
  hao_count("files", paths.size());
}
}
