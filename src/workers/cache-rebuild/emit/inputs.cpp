// The plan, the source manifest and every file they pin. Python reads each cache file several times on the way
// (verify_file, pin, the plan's inputs); here each file is hashed once, the family's own files from the very
// mapping the emitter then reads, and every opened file is checked again for a change before the result is given.
#include "../worker.h"
#include "emit.h"
#include <algorithm>
#include <climits>
#include <cstdlib>
#include <fcntl.h>
#include <map>
#include <set>
#include <sys/stat.h>
#include <unistd.h>

namespace emit {

using cache::refuse;
using cache::require;

namespace {

std::string realPath(const std::string &path, const char *reason) {
  char buffer[PATH_MAX];
  require(realpath(path.c_str(), buffer) != nullptr, reason, [&] { return path; });
  return buffer;
}

struct Hashed {
  uint64_t size = 0;
  std::string sha256;
};

Hashed hashBytes(Span bytes, const std::function<void(uint64_t)> &add, const Cancel &cancel, size_t index) {
  cache::Sha256 hash;
  const uint64_t step = 4 << 20;
  for (uint64_t at = 0; at < bytes.size; at += step) {
    if (cancel(index))
      refuse("stopped");
    uint64_t n = std::min(step, bytes.size - at);
    hash.update(bytes.data + at, n);
    add(n);
  }
  return {bytes.size, hash.hex()};
}

// A file that is only pinned, not read later: hashed from the open file, which must be a plain file and the
// same before and after.
Hashed hashFile(const std::string &path, const std::function<void(uint64_t)> &add, const Cancel &cancel, size_t index) {
  int fd = open(path.c_str(), O_RDONLY | O_CLOEXEC);
  require(fd >= 0, "source-open", [&] { return path; });
  struct Close {
    int fd;
    ~Close() { close(fd); }
  } closer{fd};
  struct stat before{}, after{}, named{};
  require(fstat(fd, &before) == 0 && S_ISREG(before.st_mode), "source-not-a-file", [&] { return path; });
  cache::Sha256 hash;
  std::vector<uint8_t> buffer(1 << 20);
  uint64_t size = 0;
  while (true) {
    if (cancel(index))
      refuse("stopped");
    ssize_t n = read(fd, buffer.data(), buffer.size());
    if (n < 0 && errno == EINTR)
      continue;
    require(n >= 0, "source-open", [&] { return path; });
    if (n == 0)
      break;
    hash.update(buffer.data(), static_cast<size_t>(n));
    size += static_cast<uint64_t>(n);
    add(static_cast<uint64_t>(n));
  }
  auto same = [&](const struct stat &now) {
    return now.st_dev == before.st_dev && now.st_ino == before.st_ino && now.st_size == before.st_size &&
           now.st_mtimespec.tv_sec == before.st_mtimespec.tv_sec &&
           now.st_mtimespec.tv_nsec == before.st_mtimespec.tv_nsec &&
           now.st_ctimespec.tv_sec == before.st_ctimespec.tv_sec &&
           now.st_ctimespec.tv_nsec == before.st_ctimespec.tv_nsec;
  };
  require(fstat(fd, &after) == 0 && same(after) && stat(path.c_str(), &named) == 0 && same(named) &&
              size == static_cast<uint64_t>(before.st_size),
          "source-changed", [&] { return path; });
  return {size, hash.hex()};
}

std::string baseName(const std::string &path) {
  auto slash = path.rfind('/');
  return slash == std::string::npos ? path : path.substr(slash + 1);
}

bool pinned(const json::Value &row, const Hashed &found) {
  return row.at("size").isInteger() && row.at("size") == json::Value(found.size) && row.at("sha256").isString() &&
         row.at("sha256").str() == found.sha256;
}

} // namespace

void Inputs::forgetProviders() {
  for (auto &provider : providers) {
    provider.plan = nullptr;
    provider.image.reset();
  }
  plan.dict().erase("providers");
}

void Inputs::unchanged() const {
  family->unchanged();
  for (auto &provider : providers)
    provider.file->unchanged();
}

void readInputs(Inputs &in, const std::string &plan, const std::string &planSha256, const std::string &manifest,
                const std::string &manifestSha256, unsigned threads, const Progress &progress) {
  // The plan, by its digest.
  in.planPath = realPath(plan, "plan-path");
  in.planSha256 = planSha256;
  {
    // Read from the mapping: the text is large, and the tree made from it is all that is kept.
    cache::MappedFile text(in.planPath);
    require(planSha256.size() == 64 && cache::Sha256::hexOf(text.bytes()) == planSha256, "plan-digest");
    in.plan = json::parse(text.bytes().text());
    text.unchanged();
  }
  require(in.plan.at("schema") == json::Value(1) && !in.plan.at("providers").list().empty() &&
              in.plan.at("providers").list().size() < 120,
          "plan-schema");

  // The source manifest: the family's files with their pins, and the counts the family must have.
  in.manifestPath = realPath(manifest, "source-manifest-path");
  in.manifestSha256 = manifestSha256;
  {
    std::string text = cache::readFile(in.manifestPath);
    require(cache::Sha256::hexOf(Span(text)) == manifestSha256, "source-manifest-pin");
    in.manifest = json::parse(text);
  }
  const json::Value &contract = in.manifest;
  require(contract.find("schema") && *contract.find("schema") == json::Value(1) && contract.find("images") &&
              contract.find("cache_files") && contract.find("build") && contract.find("files") && contract.find("main"),
          "source-manifest-contract");
  const std::string &main = contract.at("main").str();
  require(!main.empty() && main[0] == '/', "source-path-relative", [&] { return main; });
  const json::Array &rows = contract.at("files").list();
  std::set<std::string> members;
  for (auto &row : rows) {
    const std::string &path = row.at("path").str();
    require(!path.empty() && path[0] == '/', "source-path-relative", [&] { return path; });
    require(members.insert(path).second, "duplicate-cache-pin", [&] { return path; });
  }
  uint64_t cacheFiles = 0;
  const std::string mainName = baseName(main);
  for (auto &path : members) {
    std::string name = baseName(path), rest = name.size() > mainName.size() ? name.substr(mainName.size()) : "";
    rest.erase(0, rest.find_first_not_of('.'));
    bool digits = !rest.empty() && std::all_of(rest.begin(), rest.end(), [](char c) { return c >= '0' && c <= '9'; });
    if (name == mainName || digits)
      cacheFiles++;
  }
  require(cacheFiles > 1 && members.count(main), "missing-cache-pins");
  for (uint64_t i = 1; i < cacheFiles; i++) {
    char suffix[32];
    snprintf(suffix, sizeof suffix, ".%02llu", static_cast<unsigned long long>(i));
    require(members.count(main + suffix), "missing-cache-file", [&] { return main + suffix; });
  }
  require(contract.at("cache_files").isInteger() && contract.at("images").isInteger() &&
              contract.at("cache_files") == json::Value(cacheFiles),
          "source-family-count");
  uint64_t images = contract.at("images").u64();
  require(images > 0 && images < 65536 && cacheFiles - 1 < 128, "source-family-count");
  for (auto &path : members)
    require(realPath(path, "source-open") == path, "source-path-not-canonical", [&] { return path; });

  // The plan was made from this manifest.
  {
    const json::Value *bound = in.plan.find("source_manifest");
    json::Object expected;
    expected.set("path", in.manifestPath);
    expected.set("sha256", manifestSha256);
    require(bound && *bound == json::Value(expected), "plan-source-manifest-binding");
  }

  in.family = std::make_unique<cache::Family>(
      main, cache::Contract{static_cast<uint32_t>(images), static_cast<uint32_t>(cacheFiles - 1)});
  std::map<std::string, Span> mapped;
  for (auto &file : in.family->files)
    mapped.emplace(file->file.path, file->bytes());

  // Every pinned file once: the manifest's and the plan's.
  std::vector<std::string> paths(members.begin(), members.end());
  for (auto &entry : in.plan.at("inputs").dict().members()) {
    const std::string &name = entry.first;
    require(!name.empty() && name[0] == '/', "source-path-relative", [&] { return name; });
    if (!members.count(name))
      paths.push_back(name);
  }
  for (auto &provider : in.plan.at("providers").list()) {
    ProviderInput input;
    input.plan = &provider;
    const std::string &path = provider.at("input_path").str();
    require(!path.empty() && path[0] == '/', "source-path-relative", [&] { return path; });
    input.file = std::make_unique<cache::MappedFile>(realPath(path, "source-open"));
    input.raw = input.file->bytes().sub(provider.at("slice_offset").u64(), provider.at("input_size").u64());
    in.providers.push_back(std::move(input));
  }
  uint64_t total = 0;
  for (auto &path : paths) {
    struct stat status{};
    require(stat(path.c_str(), &status) == 0 && S_ISREG(status.st_mode), "source-not-a-file", [&] { return path; });
    total += mapped.count(path) ? mapped.at(path).size : static_cast<uint64_t>(status.st_size);
  }
  for (auto &provider : in.providers)
    total += provider.raw.size;
  progress.total(static_cast<int64_t>(total));
  // The largest first, so the threads end together.
  std::vector<size_t> order(paths.size());
  for (size_t i = 0; i < order.size(); i++)
    order[i] = i;
  std::stable_sort(order.begin(), order.end(),
                   [&](size_t a, size_t b) { return mapped.count(paths[a]) > mapped.count(paths[b]); });
  std::vector<Hashed> found(paths.size());
  std::atomic<uint64_t> counted{0};
  auto add = [&](uint64_t n) {
    // A file that grows while it is read must not push the count past the total; it is refused when it ends.
    if (counted.fetch_add(n) + n <= total)
      progress.add(n);
  };
  parallel(paths.size(), threads, [&](size_t i, const Cancel &cancel) {
    const std::string &path = paths[order[i]];
    auto at = mapped.find(path);
    found[order[i]] = at != mapped.end() ? hashBytes(at->second, add, cancel, i) : hashFile(path, add, cancel, i);
  });
  std::map<std::string, const Hashed *> byPath;
  for (size_t i = 0; i < paths.size(); i++)
    byPath.emplace(paths[i], &found[i]);
  for (auto &row : rows)
    require(pinned(row, *byPath.at(row.at("path").str())), "source-pin-differs", [&] { return row.at("path").str(); });
  const json::Object &inputs = in.plan.at("inputs").dict();
  for (auto &entry : inputs.members())
    require(pinned(entry.second, *byPath.at(entry.first)), "pinned-input-drift", [&] { return entry.first; });
  for (auto &row : rows) {
    const json::Value *planned = inputs.find(row.at("path").str());
    require(planned && *planned == row, "source-family-not-pinned-by-plan", [&] { return row.at("path").str(); });
  }
  parallel(in.providers.size(), threads, [&](size_t i, const Cancel &cancel) {
    ProviderInput &provider = in.providers[i];
    require(hashBytes(provider.raw, add, cancel, i).sha256 == provider.plan->at("input_sha256").str(),
            "provider-slice-digest", [&] { return provider.plan->at("key").str(); });
  });
  // What was counted short (a file that shrank is refused above; this keeps the count whole).
  if (counted.load() < total)
    progress.add(total - counted.load());
}

} // namespace emit
