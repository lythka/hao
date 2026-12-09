// The operation "loaders": the family the conformance stage wrote in, the finished family out. The program inputs,
// the cached and program loader sets (dyld's serializer, the pinned generator, as children), the ObjC header links,
// the program pool and trie, both changed files signed once, the atlas and map, the metadata files beside the
// family, and one independent read-back. Python's reference and its seams are named in loaders.h.
#include "loaders.h"
#include "../core/family.h"
#include "../core/json.h"
#include "../core/operation.h"
#include "../core/writer.h"
#include "../programs/closure.h"
#include "../programs/dependencies.h"
#include "../programs/inventory.h"
#include "../sidecars/model.h"
#include "../worker.h"
#include "hao_worker.h"
#include <copyfile.h>
#include <fcntl.h>
#include <mach-o/dyld.h>
#include <set>
#include <signal.h>
#include <spawn.h>
#include <sys/wait.h>
#include <unistd.h>

namespace loaders {
namespace {
namespace json = cache::json;
void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}
constexpr char BASE[] = "dyld_shared_cache_x86_64";

struct Slot {
  uint64_t address, reserve;
};
Slot slot(const json::Value &layout, const char *name) {
  const auto &row = layout.at(name);
  return {row.at("address").u64(), row.at("reserve").u64()};
}
json::Value readJson(const std::string &path, uint64_t limit = 64ull << 20) {
  return json::parse(cache::readFile(path, limit));
}
std::string hexOf(const uint8_t *p, size_t n) {
  static const char digits[] = "0123456789abcdef";
  std::string s;
  for (size_t i = 0; i < n; ++i)
    s += {digits[p[i] >> 4], digits[p[i] & 15]};
  return s;
}

// What the run made below hao_out(): removed unless the operation finishes.
struct Made {
  fs::path out;
  std::vector<fs::path> paths;
  bool kept = false;
  ~Made() {
    std::error_code ignored;
    if (!kept)
      for (auto it = paths.rbegin(); it != paths.rend(); ++it)
        fs::remove_all(*it, ignored);
  }
  fs::path add(const std::string &name) {
    paths.push_back(out / name);
    return paths.back();
  }
};

// The pinned generator as a child (with its own forks in its process group); a stop kills the group.
class Children {
  std::vector<pid_t> pids;

public:
  ~Children() {
    for (auto pid : pids) {
      killpg(pid, SIGKILL);
      waitpid(pid, nullptr, 0);
    }
  }
  void start(const std::vector<std::string> &argv, const fs::path &log) {
    posix_spawn_file_actions_t files;
    posix_spawn_file_actions_init(&files);
    posix_spawn_file_actions_addopen(&files, 0, "/dev/null", O_RDONLY, 0);
    posix_spawn_file_actions_addopen(&files, 1, log.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0600);
    posix_spawn_file_actions_adddup2(&files, 1, 2);
    posix_spawnattr_t attributes;
    posix_spawnattr_init(&attributes);
    posix_spawnattr_setflags(&attributes, POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT);
    posix_spawnattr_setpgroup(&attributes, 0);
    std::vector<char *> args;
    for (const auto &a : argv)
      args.push_back(const_cast<char *>(a.c_str()));
    args.push_back(nullptr);
    char path[] = "PATH=/usr/bin:/bin";
    char *env[] = {path, nullptr};
    pid_t pid = 0;
    int error = posix_spawn(&pid, argv[0].c_str(), &files, &attributes, args.data(), env);
    posix_spawn_file_actions_destroy(&files);
    posix_spawnattr_destroy(&attributes);
    require(error == 0, "generator-start", argv[0]);
    pids.push_back(pid);
  }
  // Waits for every child; refuses "generator-failed" (detail: its log) on an exit other than 0.
  void wait(const std::vector<fs::path> &logs) {
    while (!pids.empty()) {
      for (size_t i = 0; i < pids.size();) {
        int status = 0;
        auto done = waitpid(pids[i], &status, WNOHANG);
        if (done == 0) {
          ++i;
          continue;
        }
        require(done == pids[i] && WIFEXITED(status) && WEXITSTATUS(status) == 0, "generator-failed",
                logs[i].string());
        pids.erase(pids.begin() + i);
      }
      worker::running();
      if (!pids.empty())
        usleep(50000);
    }
  }
};

std::string selfSha256() {
  uint32_t n = 0;
  _NSGetExecutablePath(nullptr, &n);
  std::string path(n, '\0');
  require(_NSGetExecutablePath(path.data(), &n) == 0, "worker-path");
  path.resize(strlen(path.c_str()));
  return cache::MappedFile(path).sha256();
}

// One signed family file: SOURCE's bytes up to its signature, with OVERLAYS, the UUID derived again.
cache::Written writeFile(const fs::path &path, const cache::CacheFile &source,
                         const std::vector<std::pair<uint64_t, cache::Span>> &overlays, unsigned threads) {
  static const uint8_t zero[16] = {};
  auto info = cache::inspectSignature(source.bytes(), false);
  cache::Content content(source.signatureOffset);
  content.source(0, source.bytes().sub(0, source.signatureOffset));
  content.overlay(88, cache::Span(zero, 16));
  for (const auto &[offset, bytes] : overlays)
    content.overlay(offset, bytes);
  content.seal();
  cache::WriteOptions options;
  options.threads = threads;
  options.hashOnWrite = false;
  options.stopping = [] { return hao_stopping(); };
  options.wrote = [](uint64_t n) { hao_add(int64_t(n)); };
  return cache::writeSigned(path.string(), content, info.identifier, source.mappings.at(0).size, options);
}

void cloneFile(const fs::path &from, const fs::path &to) {
  require(copyfile(from.c_str(), to.c_str(), nullptr, COPYFILE_CLONE | COPYFILE_EXCL) == 0, "cannot-write",
          to.string());
}

json::Value facts(intake::File &file) {
  // dependencies() answers in LLVM's JSON; the closure reads the core's.
  auto value = intake::dependencies(file);
  json::Array deps, rpaths;
  for (const auto &row : *value[0].getAsArray()) {
    const auto &pair = *row.getAsArray();
    deps.push_back(json::Array{json::Value(pair[0].getAsString()->str()), json::Value(*pair[1].getAsBoolean())});
  }
  for (const auto &r : *value[1].getAsArray())
    rpaths.push_back(json::Value(r.getAsString()->str()));
  return json::Array{json::Value(std::move(deps)), json::Value(std::move(rpaths))};
}

struct Program {
  std::string path;
  std::string data;
  MainIdentity id;
  size_t loaders = 0;
};

int run() {
  const fs::path familyPath = hao_req_string("family"), sourcePath = hao_req_string("source");
  const std::string layoutPath = hao_req_string("layout"), generator = hao_req_string("generator"),
                    generatorSha = hao_req_string("generator-sha256"), selectionPath = hao_req_string("selection"),
                    provenancePath = hao_req_string("provenance"), build = hao_req_string("build"),
                    runtimeRecipe = hao_req_string_or("runtime-recipe", ""), recipe = hao_req_string_or("recipe", ""),
                    capture = hao_req_string_or("capture", "");
  const auto images = hao_req_int("images"), subcaches = hao_req_int("subcaches"),
             sourceImages = hao_req_int("source-images"), sourceSubcaches = hao_req_int("source-subcaches"),
             threadCount = hao_req_int_or("threads", 2);
  std::map<std::string, std::string> viewPaths;
  for (const char *view : {"system", "os", "app", "data"})
    if (auto path = hao_req_string_or(view, ""); *path)
      viewPaths[view] = path;
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (familyPath.filename() != BASE || !familyPath.is_absolute() || images < 1 || images >= 65536 ||
      subcaches < 1 || subcaches > 64 || sourceImages < 1 || sourceImages >= 65536 || sourceSubcaches < 1 ||
      sourceSubcaches > 64 || threadCount < 1 || threadCount > 16)
    return hao_stop("bad-request", "field", "family", "problem", "geometry", nullptr);
  const unsigned threads = unsigned(threadCount);
  // weights: shares of the time measured at the seam
  std::vector<hao_phase_t> phases = {{"program-inputs", "programs", HAO_UNKNOWN, 4},
                                     {"cached-loaders", "bytes", HAO_UNKNOWN, 8},
                                     {"programs", "programs", HAO_UNKNOWN, 45},
                                     {"write-family", "bytes", HAO_UNKNOWN, 8},
                                     {"sidecars", "images", HAO_UNKNOWN, 2}};
  if (!recipe.empty())
    phases.push_back({"recipes", "bytes", HAO_UNKNOWN, 3});
  phases.push_back({"verify", "bytes", HAO_UNKNOWN, 6});
  hao_plan(phases.data(), phases.size());
  return worker::guarded([&]() -> int {
   try {
    const fs::path out = hao_out();
    require(fs::is_empty(out), "output-not-empty", out.string());
    Made made{out};
    const auto scratch = made.add(".loaders");
    fs::create_directory(scratch);
    const auto layout = readJson(layoutPath);
    cache::Family family(familyPath.string(), cache::Contract{uint32_t(images), uint32_t(subcaches)});
    cache::Family source(sourcePath.string(), cache::Contract{uint32_t(sourceImages), uint32_t(sourceSubcaches)});
    const Views views(viewPaths);

    // program inputs: Apple's programs, those this System retires, and the closure of the others on disk
    hao_phase("program-inputs");
    std::set<std::string> required, retired;
    std::map<std::string, std::string> originalKeys; // trie key -> program path
    {
      worker::Step step("program-inventory");
      auto head = source.main().bytes();
      auto pool = source.read(head.u64(336), head.u64(344));
      auto trie = source.read(head.u64(352), head.u32(360));
      auto inventory = intake::programInventoryOf({pool.data, size_t(pool.size)}, {trie.data, size_t(trie.size)});
      for (const auto &row : *inventory.getObject("rows"))
        required.insert(row.first.str());
      for (const auto &key : *inventory.getObject("keys"))
        originalKeys[key.first.str()] = key.second.getAsString()->str();
    }
    std::map<std::string, fs::path> files; // virtual path -> file in the views
    std::vector<std::string> programs;
    {
      worker::Step step("program-closure");
      for (const auto &path : required) {
        worker::running();
        auto found = views.resolve(path);
        bool x86 = false;
        if (found) {
          intake::File file(*found, cache::InputUse::programView);
          x86 = hasX86_64(cache::Span(file.read(0, std::min<uint64_t>(4096, file.size)).data(),
                                      std::min<uint64_t>(4096, file.size)));
        }
        if (!found || !x86) {
          retired.insert(path);
          continue;
        }
        files[path] = *found;
        programs.push_back(path);
      }
      require(!programs.empty(), "no-programs");
      if (!retired.empty())
        hao_log(HAO_INFO, "programs retired (not on this System, or no x86_64 slice): %zu", retired.size());
      hao_total(int64_t(programs.size()));
      auto order = intake::closureFiles(family, programs, [&](const std::string &path) -> json::Value {
        worker::running();
        auto found = files.count(path) ? std::optional<fs::path>(files[path]) : views.resolve(path);
        if (!found)
          return nullptr;
        files[path] = *found;
        intake::File file(*found, cache::InputUse::programView);
        if (std::binary_search(programs.begin(), programs.end(), path))
          hao_add(1);
        return facts(file);
      });
      (void)order; // the root map is every file found, sorted by path, as root.tsv lists them
    }
    hao_count("programs", int64_t(programs.size()));

    // the cached loader set from the conformance family
    hao_phase("cached-loaders");
    require(cache::MappedFile(generator).sha256() == generatorSha, "generator-differs", generator);
    const auto root = scratch / "root.tsv";
    {
      std::string text;
      for (const auto &[path, physical] : files) {
        require(path.find_first_of("\t\n") == std::string::npos &&
                    physical.string().find_first_of("\t\n") == std::string::npos,
                "serializer-path", path);
        text += path + '\t' + physical.string() + '\n';
      }
      int fd = open(root.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0600);
      require(fd >= 0 && write(fd, text.data(), text.size()) == ssize_t(text.size()) && close(fd) == 0,
              "cannot-write", root.string());
    }
    const auto first = files.at(programs[0]).string();
    const std::string imageCount = std::to_string(images), fileCount = std::to_string(subcaches + 1);
    const auto cachedPath = scratch / "cached-dylibs.pbl";
    {
      worker::Step step("cached-loaders");
      Children children;
      auto log = scratch / "cached.log";
      children.start({generator, familyPath.string(), first, programs[0], cachedPath.string(), "cached", imageCount,
                      fileCount, root.string(), "-"},
                     log);
      children.wait({log});
    }
    std::string cached = cache::readFile(cachedPath.string(), 256 << 20);
    const auto cachedLoaders = readSet(cache::Span(cached), uint32_t(images), false);
    for (size_t i = 0; i < cachedLoaders.size(); ++i)
      require(cachedLoaders[i].path == family.images[i].path, "cached-loader-order", cachedLoaders[i].path);
    {
      // 27's cached loaders are all overridable, and a file at a cached path drops every dependent to JIT loaders;
      // one that is the cache image (the same x86_64 UUID in every view) is not an override.
      std::string cleared;
      for (const auto &loader : cachedLoaders) {
        std::vector<fs::path> copies;
        for (const char *view : {"system", "os", "app"})
          if (auto r = views.roots.find(view); r != views.roots.end()) {
            auto copy = r->second / loader.path.substr(1);
            struct stat st;
            if (stat(copy.c_str(), &st) == 0 && S_ISREG(st.st_mode))
              copies.push_back(copy);
          }
        if (copies.empty())
          continue;
        bool same = true;
        for (const auto &copy : copies)
          same = same && x86_64Uuid(copy) == std::optional(loader.uuid);
        auto at = loader.offset + 0x2c;
        uint16_t bits = cache::Span(cached).u16(at);
        if (same && (bits & 2)) {
          bits &= ~2;
          std::memcpy(cached.data() + at, &bits, 2);
          cleared += (cleared.empty() ? "" : ", ") + loader.path;
        }
      }
      if (!cleared.empty())
        hao_log(HAO_INFO, "cached loaders not overridable (on-disk copies are the cache images): %s", cleared.c_str());
      fs::remove(cachedPath);
      int fd = open(cachedPath.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0600);
      require(fd >= 0 && write(fd, cached.data(), cached.size()) == ssize_t(cached.size()) && close(fd) == 0,
              "cannot-write", cachedPath.string());
    }

    // the ObjC header links to the cached loaders, and the family the programs are serialized against
    const auto ro = slot(layout, "ro"), pbl = slot(layout, "cached_pbl"), programPool = slot(layout, "program_pbl"),
               programTrie = slot(layout, "program_trie");
    const auto &last = *family.files.back();
    const auto &main = family.main();
    auto metadataOffset = [&](uint64_t address, uint64_t size) {
      auto where = family.locate(address, size);
      require(where.file == family.files.size() - 1, "metadata-outside-last-file");
      return where.offset;
    };
    require(cached.size() <= pbl.reserve && family.read(pbl.address, cached.size()).zero(), "cached-loader-slot");
    std::string header;
    {
      auto bootstrap = family.read(ro.address, 8);
      uint32_t count = bootstrap.u32(0);
      require(bootstrap.u32(4) == 24 && count > 0, "objc-header-shape");
      header.assign(reinterpret_cast<const char *>(family.read(ro.address, 8 + 24ull * count).data), 8 + 24ull * count);
      for (uint32_t i = 0; i < count; ++i) {
        uint64_t field = ro.address + 8 + 24ull * i;
        auto row = cache::Span(header).sub(8 + 24ull * i, 24);
        require(row.i64(16) == 0, "objc-header-not-bootstrap");
        auto index = family.imageAt(field + uint64_t(row.i64(0)));
        require(index.has_value(), "objc-header-image");
        int64_t link = int64_t(pbl.address + cachedLoaders[*index].offset) - int64_t(field + 16);
        require(link != 0, "objc-header-loader-alias");
        std::memcpy(header.data() + 8 + 24 * i + 16, &link, 8);
      }
    }
    const uint64_t subcacheEntry = main.bytes().u32(392) + (uint64_t(subcaches) - 1) * 56;
    require(main.bytes().u32(396) == uint32_t(subcaches), "subcache-count");
    auto pblAddress = cache::Span(reinterpret_cast<const uint8_t *>(&pbl.address), 8);
    const auto cachedFamily = scratch / "cached-family";
    fs::create_directory(cachedFamily);
    {
      worker::Step step("cached-family");
      for (size_t i = 1; i + 1 < family.files.size(); ++i)
        cloneFile(family.files[i]->file.path, cachedFamily / family.files[i]->name());
      auto lastWritten = writeFile(cachedFamily / last.name(), last,
                                   {{metadataOffset(ro.address, header.size()), cache::Span(header)},
                                    {metadataOffset(pbl.address, cached.size()), cache::Span(cached)}},
                                   threads);
      writeFile(cachedFamily / BASE, main,
                {{subcacheEntry, cache::Span(lastWritten.uuid.data(), 16)}, {328, pblAddress}}, threads);
    }

    // the program sets: the generator in slices of the program list, each forking four serializers
    hao_phase("programs");
    hao_total(int64_t(programs.size()));
    const auto setsDir = scratch / "programs";
    fs::create_directory(setsDir);
    {
      worker::Step step("program-sets");
      const size_t slices = std::clamp<size_t>(threads / 4, 1, 4);
      Children children;
      std::vector<fs::path> logs;
      for (size_t s = 0; s < slices; ++s) {
        std::string batch;
        for (size_t i = s * programs.size() / slices; i < (s + 1) * programs.size() / slices; ++i) {
          char stem[32];
          snprintf(stem, sizeof stem, "program-%04zu", i);
          batch += programs[i] + '\t' + (setsDir / stem).string() + ".pbl\t" + (setsDir / stem).string() + ".log\n";
        }
        auto list = scratch / ("batch-" + std::to_string(s) + ".tsv");
        int fd = open(list.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0600);
        require(fd >= 0 && write(fd, batch.data(), batch.size()) == ssize_t(batch.size()) && close(fd) == 0,
                "cannot-write", list.string());
        logs.push_back(scratch / ("batch-" + std::to_string(s) + ".log"));
        children.start({generator, (cachedFamily / BASE).string(), first, programs[0],
                        (scratch / ("batch-output-" + std::to_string(s))).string(), "program-batch", imageCount,
                        fileCount, root.string(), cachedPath.string(), list.string()},
                       logs.back());
      }
      children.wait(logs);
    }
    std::vector<Program> sets;
    std::set<std::string> jit;
    for (size_t i = 0; i < programs.size(); ++i) {
      worker::running();
      char stem[32];
      snprintf(stem, sizeof stem, "program-%04zu", i);
      auto blob = setsDir / (std::string(stem) + ".pbl");
      if (!fs::exists(blob)) {
        auto log = cache::readFile((setsDir / (std::string(stem) + ".log")).string(), 1 << 20);
        constexpr char unlaunchable[] = "generation skipped (unlaunchable): ";
        if (auto at = log.find(unlaunchable); at != std::string::npos) {
          auto why = log.substr(at + sizeof unlaunchable - 1);
          hao_log(HAO_INFO, "program not launchable on this image, no set: %s: %s", programs[i].c_str(),
                  why.substr(0, why.find('\n')).c_str());
        } else
          require(log.find("generation skipped (interposing)") != std::string::npos, "program-serializer-refused",
                  programs[i]);
        jit.insert(programs[i]);
        hao_add(1);
        continue;
      }
      Program p{programs[i], cache::readFile(blob.string(), 64 << 20), {}, 0};
      p.id = mainIdentity(cache::Span(p.data));
      require(p.id.path == p.path, "program-set-identity", p.path);
      require(cache::Span(p.data).u32(28) == 0, "program-set-cache-bound", p.path);
      p.loaders = readSet(cache::Span(p.data), uint32_t(images), true).size();
      sets.push_back(std::move(p));
      hao_add(1);
    }
    hao_count("program-sets", int64_t(sets.size()));

    // the pool (sets in path order, 8-aligned) and its trie: every original key of a kept program, and its CDHash
    std::sort(sets.begin(), sets.end(), [](const Program &a, const Program &b) { return a.path < b.path; });
    std::string pool;
    std::map<std::string, uint64_t> offsets;
    for (const auto &p : sets) {
      offsets[p.path] = pool.size();
      pool += p.data;
      pool.resize((pool.size() + 7) & ~size_t(7), '\0');
      require(pool.size() <= programPool.reserve, "program-pool-reserve");
    }
    std::map<std::string, uint64_t> indexed;
    for (const auto &[key, path] : originalKeys)
      if (key.compare(0, 8, "/cdhash/") != 0 && offsets.count(path))
        indexed[key] = offsets[path];
    for (const auto &p : sets)
      if (p.id.checkCdhash)
        indexed["/cdhash/" + p.id.cdhash] = offsets[p.path];
    for (const auto &p : sets)
      require(indexed.count(p.path) && indexed[p.path] == offsets[p.path], "program-trie-canonical", p.path);
    std::string trie = writePathTrie(indexed, pool.size());
    trie.resize((trie.size() + 7) & ~size_t(7), '\0');
    require(trie.size() <= programTrie.reserve && pool.size() < (1ull << 32), "program-trie-reserve");
    require(programPool.address % 8 == 0 && programTrie.address % 8 == 0 &&
                family.read(programPool.address, pool.size()).zero() &&
                family.read(programTrie.address, trie.size()).zero(),
            "program-slot");
    (void)required;

    // the finished family: the unchanged files cloned, the metadata file and main written once
    hao_phase("write-family");
    hao_total(int64_t(main.bytes().size + last.bytes().size));
    for (size_t i = 1; i + 1 < family.files.size(); ++i)
      cloneFile(family.files[i]->file.path, made.add(family.files[i]->name()));
    auto finalLast = writeFile(made.add(last.name()), last,
                               {{metadataOffset(ro.address, header.size()), cache::Span(header)},
                                {metadataOffset(pbl.address, cached.size()), cache::Span(cached)},
                                {metadataOffset(programPool.address, pool.size()), cache::Span(pool)},
                                {metadataOffset(programTrie.address, trie.size()), cache::Span(trie)}},
                               threads);
    struct {
      uint64_t pool, poolSize, trie;
      uint32_t trieSize;
    } __attribute__((packed)) programs336{programPool.address, pool.size(), programTrie.address, uint32_t(trie.size())};
    auto finalMain = writeFile(made.add(BASE), main,
                               {{subcacheEntry, cache::Span(finalLast.uuid.data(), 16)},
                                {328, pblAddress},
                                {336, cache::Span(reinterpret_cast<const uint8_t *>(&programs336), 28)}},
                               threads);
    fs::remove_all(scratch);

    // the atlas and the map, and the files beside the family
    hao_phase("sidecars");
    {
      cache::Family finished((out / BASE).string(), cache::Contract{uint32_t(images), uint32_t(subcaches)});
      llvm::json::Array rules;
      auto objc = std::find_if(source.images.begin(), source.images.end(),
                               [](const auto &image) { return image.path == "/usr/lib/libobjc.A.dylib"; });
      require(objc != source.images.end(), "sidecar-exclusions");
      auto record = sidecars::imageRecord(source, *objc);
      for (const auto &seg : *record.getArray("segs")) {
        const auto &s = *seg.getAsObject();
        auto name = s.getString("name");
        if (!name || (*name != "__OBJC_RO" && *name != "__OBJC_RW"))
          continue;
        llvm::json::Object rule{{"image", objc->path}};
        for (const char *key : {"name", "padr", "size", "fsze", "maximum", "initial", "sections", "flags", "raw_name"})
          if (auto *v = s.get(key))
            rule[key] = *v;
        rules.push_back(std::move(rule));
      }
      auto [atlas, map] = sidecars::derive(finished, rules);
      hao_count("images", images);
      for (const auto &[name, bytes] : {std::pair{std::string(BASE) + ".atlas", &atlas},
                                        std::pair{std::string(BASE) + ".map", &map}}) {
        auto path = made.add(name);
        int fd = open(path.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0644);
        require(fd >= 0 && write(fd, bytes->data(), bytes->size()) == ssize_t(bytes->size()) && close(fd) == 0,
                "cannot-write", path.string());
      }
      std::map<std::string, std::string> metadata;
      auto selection = readJson(selectionPath);
      std::string roots;
      for (const auto &[name, path] : selection.at("providers").dict().members())
        roots += path.str().substr(path.str().find_first_not_of('/')) + '\n';
      metadata["retired-roots.txt"] = roots;
      json::Object provenance;
      provenance.set("schema", 1);
      provenance.set("build", build);
      provenance.set("provider_sources", readJson(provenancePath).at("provider_sources"));
      metadata["provider-provenance.json"] = json::dump(json::Value(std::move(provenance))) + "\n";
      json::Object record2;
      record2.set("architecture", "x86_64");
      record2.set("build", build);
      record2.set("cache_files", subcaches + 1);
      record2.set("git_commit", nullptr);
      record2.set("git_dirty", nullptr);
      record2.set("images", images);
      if (!capture.empty()) {
        // the source cache's files with the sha256 read-cache checked: what the builder VM's fold reads
        json::Array inputs;
        for (const auto &row : readJson(capture).at("files").list())
          inputs.push_back(json::Object(row.dict()));
        record2.set("inputs", json::Value(std::move(inputs)));
      }
      record2.set("os", viewPaths.count("os") ? viewPaths["os"] : "");
      record2.set("prebuilt_loaders", true);
      record2.set("providers", selection.at("providers"));
      record2.set("revision", "cache-rebuild " + selfSha256().substr(0, 12));
      record2.set("system", viewPaths["system"]);
      record2.set("unit", "cache/shared-cache");
      metadata["build.json"] = json::dump(json::Value(std::move(record2))) + "\n";
      if (!runtimeRecipe.empty()) {
        // the guest metadata provider header the witness runtime's recipe placed, read back from the finished cache
        const auto runtime = readJson(runtimeRecipe);
        const auto &provider = runtime.at("guest_provider");
        uint64_t offset = provider.at("offset").u64();
        require(offset && offset % 8 == 0, "guest-provider-offset");
        auto head = finished.read(finished.base + offset, 48);
        auto version = head.u32(8), size = head.u32(12);
        require(head.u64(0) == 0x315056444d535748 && ((version == 2 && size == 40) || (version == 3 && size == 48)) &&
                    head.u64(16) == 0 && (version == 2 || head.u64(40) == 0) &&
                    head.u64(24) == provider.at("region_offset").u64() &&
                    head.u64(32) == provider.at("region_size").u64(),
                "guest-provider-header");
        std::string sidecar("HAOCACHE", 8);
        uint32_t words[2] = {1, 48};
        sidecar.append(reinterpret_cast<const char *>(words), 8);
        sidecar.append(reinterpret_cast<const char *>(finished.main().bytes().at(88, 16)), 16);
        uint64_t tail[2] = {offset, 0};
        sidecar.append(reinterpret_cast<const char *>(tail), 16);
        metadata["hao-cache-provider"] = sidecar;
      }
      if (!recipe.empty()) {
        hao_phase("recipes"); // kept for developers: make runtime-probes reads them
        for (auto &[name, bytes] : intake::preserveRecipes(recipe))
          metadata[name] = std::move(bytes);
      }
      for (const auto &[name, bytes] : metadata) {
        auto path = made.add(name);
        int fd = open(path.c_str(), O_WRONLY | O_CREAT | O_EXCL, 0644);
        require(fd >= 0 && write(fd, bytes.data(), bytes.size()) == ssize_t(bytes.size()) && close(fd) == 0,
                "cannot-write", path.string());
        require(hao_file(name.c_str()), "cannot-write", path.string());
      }
    }

    // one independent read-back of every family file: the result names each with its size and sha256
    hao_phase("verify");
    intake::inspectFamily(out, threads, true);
    (void)finalMain;
    made.kept = true;
    return hao_done();
   } catch (const intake::Stop &e) {
    cache::refuse(e.reason, e.path.string());
   }
  });
}
cache::Operation operation("loaders", run);
} // namespace
} // namespace loaders
