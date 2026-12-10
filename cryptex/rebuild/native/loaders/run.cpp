// The operation "loaders": the family the conformance stage wrote in, the finished family out, as named steps.
// The pinned generator (dyld's serializer) runs as children; everything else is in this process.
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
using Overlays = std::vector<std::pair<uint64_t, cache::Span>>;
constexpr char BASE[] = "dyld_shared_cache_x86_64";

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}
json::Value readJson(const std::string &path) { return json::parse(cache::readFile(path, 64ull << 20)); }
void writeNew(const fs::path &path, std::string_view bytes, mode_t mode = 0644) {
  int fd = open(path.c_str(), O_WRONLY | O_CREAT | O_EXCL, mode);
  bool ok = fd >= 0 && write(fd, bytes.data(), bytes.size()) == ssize_t(bytes.size());
  require(fd >= 0 && close(fd) == 0 && ok, "cannot-write", path.string());
}
void cloneFile(const fs::path &from, const fs::path &to) {
  require(copyfile(from.c_str(), to.c_str(), nullptr, COPYFILE_CLONE | COPYFILE_EXCL) == 0, "cannot-write",
          to.string());
}
std::string stem(size_t i) {
  char text[32];
  snprintf(text, sizeof text, "program-%04zu", i);
  return text;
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
  fs::path add(const std::string &name) { return paths.emplace_back(out / name); }
};

// The pinned generator as children, each in a process group of its own with its forks; a stop kills the groups.
class Children {
  std::vector<pid_t> pids;
  std::vector<fs::path> logs;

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
    logs.push_back(log);
  }
  // Refuses "generator-failed" (detail: its log) on an exit other than 0.
  void wait() {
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
        logs.erase(logs.begin() + i);
      }
      worker::running();
      if (!pids.empty())
        usleep(50000);
    }
  }
};

// One signed family file: SOURCE's bytes up to its signature with OVERLAYS, its UUID derived again.
cache::Written writeFile(const fs::path &path, const cache::CacheFile &source, const Overlays &overlays,
                         unsigned threads) {
  static const uint8_t zero[16] = {};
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
  return cache::writeSigned(path.string(), content, cache::inspectSignature(source.bytes(), false).identifier,
                            source.mappings.at(0).size, options);
}

// A path's [[[install name, weak], ...], [rpath, ...]] for the closure (dependencies() answers in LLVM's JSON).
json::Value facts(intake::File &file) {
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

struct Request {
  std::string family, source, layout, generator, generatorSha, selection, provenance, build, runtimeRecipe, recipe,
      capture, scratchDir;
  int64_t images, subcaches, sourceImages, sourceSubcaches, threads;
  std::map<std::string, std::string> views;
  uint64_t guestProviderOffset = 0, guestRegionOffset = 0, guestRegionSize = 0;
  bool keepExistingSubcaches = false;
  bool read() {
    family = hao_req_string("family"), source = hao_req_string("source"), layout = hao_req_string("layout");
    generator = hao_req_string("generator"), generatorSha = hao_req_string("generator-sha256");
    selection = hao_req_string("selection"), provenance = hao_req_string("provenance");
    build = hao_req_string("build"), runtimeRecipe = hao_req_string_or("runtime-recipe", "");
    recipe = hao_req_string_or("recipe", ""), capture = hao_req_string_or("capture", "");
    images = hao_req_int("images"), subcaches = hao_req_int("subcaches");
    sourceImages = hao_req_int("source-images"), sourceSubcaches = hao_req_int("source-subcaches");
    threads = hao_req_int_or("threads", 2);
    for (const char *view : {"system", "os", "app", "data"})
      if (auto path = hao_req_string_or(view, ""); *path)
        views[view] = path;
    return hao_req_check();
  }
  bool valid() const {
    return fs::path(family).filename() == BASE && fs::path(family).is_absolute() && images > 0 && images < 65536 &&
           subcaches > 0 && subcaches <= 64 && sourceImages > 0 && sourceImages < 65536 && sourceSubcaches > 0 &&
           sourceSubcaches <= 64 && threads > 0 && threads <= 16 && views.count("system");
  }
};

struct Program {
  std::string path, data;
  MainIdentity id;
};

struct Slot {
  uint64_t address, reserve;
};

class Rebuild {
  const Request &r;
  const unsigned threads;
  Made made;
  const fs::path scratch;
  const json::Value ownedLayout;
  const json::Value &layout;
  const cache::Family family;
  std::unique_ptr<cache::Family> ownedSource;
  const cache::Family &source;
  const Views views;
  const std::string imageCount, fileCount;
  // what the steps find, in the order they find it
  std::set<std::string> retired;
  std::map<std::string, std::string> originalKeys;  // trie key -> program path
  std::map<std::string, fs::path> files;            // virtual path -> file in the views (root.tsv)
  std::vector<std::string> programs;                // Apple's programs this System keeps, sorted
  std::string cached, header, pool, trie;
  std::vector<Loader> cachedLoaders;
  uint64_t pblAddress;

  Slot slot(const char *name) const {
    const auto &row = layout.at(name);
    return {row.at("address").u64(), row.at("reserve").u64()};
  }
  // The offset in the metadata subcache (the last file) of ADDRESS..+SIZE.
  uint64_t metadataOffset(uint64_t address, uint64_t size) const {
    auto where = family.locate(address, size);
    require(where.file == family.files.size() - 1, "metadata-outside-last-file");
    return where.offset;
  }
  fs::path root() const { return scratch / "root.tsv"; }
  fs::path cachedPath() const { return scratch / "cached-dylibs.pbl"; }
  std::vector<std::string> generator(const fs::path &main, const fs::path &output, const char *mode) const {
    return {r.generator, main.string(), files.at(programs[0]).string(), programs[0], output.string(), mode,
            imageCount, fileCount, root().string()};
  }

public:
  explicit Rebuild(const Request &request, const cache::Family *extSource = nullptr,
                   const json::Value *extLayout = nullptr)
      : r(request), threads(unsigned(request.threads)), made{hao_out()},
        scratch(request.scratchDir.empty() ? made.add(".loaders") : fs::path(request.scratchDir)),
        ownedLayout(extLayout ? json::Value() : readJson(request.layout)),
        layout(extLayout ? *extLayout : ownedLayout),
        family(request.family, cache::Contract{uint32_t(request.images), uint32_t(request.subcaches)}),
        ownedSource(extSource ? nullptr
                              : std::make_unique<cache::Family>(
                                    request.source, cache::Contract{uint32_t(request.sourceImages),
                                                                    uint32_t(request.sourceSubcaches)})),
        source(extSource ? *extSource : *ownedSource), views(request.views),
        imageCount(std::to_string(request.images)), fileCount(std::to_string(request.subcaches + 1)) {
    require(fs::create_directory(scratch), "cannot-write", scratch.string());
    pblAddress = slot("cached_pbl").address;
  }

  // Apple's programs (the source cache's pool), those this System does not have or has without an x86_64 slice,
  // and the closure of the others through the views: run_loaders.collect_program_inputs.
  void programInputs() {
    worker::Step step("program-inputs");
    auto head = source.main().bytes();
    auto poolBytes = source.read(head.u64(336), head.u64(344)), trieBytes = source.read(head.u64(352), head.u32(360));
    auto inventory = intake::programInventoryOf({poolBytes.data, size_t(poolBytes.size)},
                                                {trieBytes.data, size_t(trieBytes.size)});
    for (const auto &key : *inventory.getObject("keys"))
      originalKeys[key.first.str()] = key.second.getAsString()->str();
    std::set<std::string> required;
    for (const auto &row : *inventory.getObject("rows"))
      required.insert(row.first.str());
    for (const auto &path : required) {
      worker::running();
      auto found = views.resolve(path);
      if (found) {
        intake::File file(*found, cache::InputUse::programView);
        auto first = file.read(0, std::min<uint64_t>(4096, file.size));
        if (!hasX86_64(cache::Span(first.data(), first.size())))
          found.reset();
      }
      if (!found) {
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
    intake::closureFiles(family, programs, [&](const std::string &path) -> json::Value {
      worker::running();
      auto found = files.count(path) ? std::optional(files[path]) : views.resolve(path);
      if (!found)
        return nullptr;
      files[path] = *found;
      intake::File file(*found, cache::InputUse::programView);
      if (std::binary_search(programs.begin(), programs.end(), path))
        hao_add(1);
      return facts(file);
    });
    std::string text;
    for (const auto &[path, physical] : files) {
      require(path.find_first_of("\t\n") == std::string::npos &&
                  physical.string().find_first_of("\t\n") == std::string::npos,
              "serializer-path", path);
      text += path + '\t' + physical.string() + '\n';
    }
    writeNew(root(), text, 0600);
    hao_count("programs", int64_t(programs.size()));
  }

  // The cached loader set of the conformance family, with the override bit cleared where every on-disk copy is the
  // cache image itself (27's x86_64 OS cryptex ships some with the cache images' UUIDs): producer.serialize and
  // clear_same_uuid_overrides.
  void cachedLoaderSet() {
    worker::Step step("cached-loaders");
    require(cache::MappedFile(r.generator).sha256() == r.generatorSha, "generator-differs", r.generator);
    {
      Children child;
      auto argv = generator(r.family, cachedPath(), "cached");
      argv.push_back("-");
      child.start(argv, scratch / "cached.log");
      child.wait();
    }
    cached = cache::readFile(cachedPath().string(), 256 << 20);
    cachedLoaders = readSet(cache::Span(cached), uint32_t(r.images), false);
    std::string cleared;
    for (size_t i = 0; i < cachedLoaders.size(); ++i) {
      const auto &loader = cachedLoaders[i];
      require(loader.path == family.images[i].path, "cached-loader-order", loader.path);
      std::vector<fs::path> copies;
      for (const char *view : {"system", "os", "app"})
        if (auto root = views.roots.find(view); root != views.roots.end()) {
          struct stat st;
          auto copy = root->second / loader.path.substr(1);
          if (stat(copy.c_str(), &st) == 0 && S_ISREG(st.st_mode))
            copies.push_back(copy);
        }
      bool same = !copies.empty();
      for (const auto &copy : copies)
        same = same && x86_64Uuid(copy) == std::optional(loader.uuid);
      uint16_t bits = cache::Span(cached).u16(loader.offset + 0x2c);
      if (same && (bits & 2)) {
        bits &= ~2;
        std::memcpy(cached.data() + loader.offset + 0x2c, &bits, 2);
        cleared += (cleared.empty() ? "" : ", ") + loader.path;
      }
    }
    if (!cleared.empty())
      hao_log(HAO_INFO, "cached loaders not overridable (on-disk copies are the cache images): %s", cleared.c_str());
    fs::remove(cachedPath());
    writeNew(cachedPath(), cached, 0600);
  }

  // The bootstrap's ObjC header-info rows linked to the cached loaders (each row's third field: its image's loader,
  // relative to the field), then the family the program sets are serialized against, as cached-finalize made it.
  void cachedFamily() {
    worker::Step step("cached-family");
    const auto ro = slot("ro"), pbl = slot("cached_pbl");
    require(cached.size() <= pbl.reserve && family.read(pbl.address, cached.size()).zero(), "cached-loader-slot");
    auto bootstrap = family.read(ro.address, 8);
    uint32_t count = bootstrap.u32(0);
    require(bootstrap.u32(4) == 24 && count > 0, "objc-header-shape");
    header = std::string(family.read(ro.address, 8 + 24ull * count).text());
    for (uint32_t i = 0; i < count; ++i) {
      uint64_t field = ro.address + 8 + 24ull * i;
      auto row = cache::Span(header).sub(8 + 24ull * i, 24);
      auto index = family.imageAt(field + uint64_t(row.i64(0)));
      require(row.i64(16) == 0 && index.has_value(), "objc-header-not-bootstrap");
      int64_t link = int64_t(pbl.address + cachedLoaders[*index].offset) - int64_t(field + 16);
      require(link != 0, "objc-header-loader-alias");
      std::memcpy(header.data() + 8 + 24 * i + 16, &link, 8);
    }
    auto dir = scratch / "cached-family";
    fs::create_directory(dir);
    for (size_t i = 1; i + 1 < family.files.size(); ++i)
      cloneFile(family.files[i]->file.path, dir / family.files[i]->name());
    auto last = writeFile(dir / family.files.back()->name(), *family.files.back(),
                          {{metadataOffset(ro.address, header.size()), cache::Span(header)},
                           {metadataOffset(pbl.address, cached.size()), cache::Span(cached)}},
                          threads);
    writeFile(dir / BASE, family.main(), mainOverlays(last, {}), threads);
  }

  // The main file's changes: the metadata subcache's new UUID in the subcache table, the cached loaders' address
  // (328) and, when given, the program pool and trie (336: pool, size, trie, trie size).
  Overlays mainOverlays(const cache::Written &last, cache::Span programHeader) const {
    const auto &main = family.main().bytes();
    require(main.u32(396) == uint32_t(r.subcaches), "subcache-count");
    Overlays o = {{main.u32(392) + (uint64_t(r.subcaches) - 1) * 56, cache::Span(last.uuid.data(), 16)},
                  {328, cache::Span(reinterpret_cast<const uint8_t *>(&pblAddress), 8)}};
    if (programHeader.size)
      o.emplace_back(336, programHeader);
    return o;
  }

  // The program sets: the generator in threads/4 slices of the program list (each forks four serializers; a set
  // does not depend on its slice). A program without a set is left to dyld's JIT loaders when the generator says
  // why (interposing, unlaunchable); anything else stops.
  std::vector<Program> programSets() {
    worker::Step step("program-sets");
    hao_total(int64_t(programs.size()));
    const auto sets = scratch / "programs";
    fs::create_directory(sets);
    {
      const size_t slices = std::clamp<size_t>(threads / 4, 1, 4);
      Children children;
      for (size_t s = 0; s < slices; ++s) {
        std::string batch;
        for (size_t i = s * programs.size() / slices; i < (s + 1) * programs.size() / slices; ++i)
          batch += programs[i] + '\t' + (sets / stem(i)).string() + ".pbl\t" + (sets / stem(i)).string() + ".log\n";
        auto list = scratch / ("batch-" + std::to_string(s) + ".tsv");
        writeNew(list, batch, 0600);
        auto argv = generator(scratch / "cached-family" / BASE, scratch / ("batch-output-" + std::to_string(s)),
                              "program-batch");
        argv.insert(argv.end(), {cachedPath().string(), list.string()});
        children.start(argv, scratch / ("batch-" + std::to_string(s) + ".log"));
      }
      children.wait();
    }
    std::vector<Program> made;
    for (size_t i = 0; i < programs.size(); ++i) {
      worker::running();
      hao_add(1);
      auto blob = sets / (stem(i) + ".pbl");
      if (!fs::exists(blob)) {
        auto log = cache::readFile((sets / (stem(i) + ".log")).string(), 1 << 20);
        constexpr char unlaunchable[] = "generation skipped (unlaunchable): ";
        if (auto at = log.find(unlaunchable); at != std::string::npos) {
          auto why = log.substr(at + sizeof unlaunchable - 1);
          hao_log(HAO_INFO, "program not launchable on this image, no set: %s: %s", programs[i].c_str(),
                  why.substr(0, why.find('\n')).c_str());
        } else
          require(log.find("generation skipped (interposing)") != std::string::npos, "program-serializer-refused",
                  programs[i]);
        continue;
      }
      Program p{programs[i], cache::readFile(blob.string(), 64 << 20), {}};
      p.id = mainIdentity(cache::Span(p.data));
      require(p.id.path == p.path && cache::Span(p.data).u32(28) == 0, "program-set-identity", p.path);
      readSet(cache::Span(p.data), uint32_t(r.images), true);
      made.push_back(std::move(p));
    }
    hao_count("program-sets", int64_t(made.size()));
    return made;
  }

  // The pool (sets in path order, each 8-aligned) and its trie: every original key of a kept program and each
  // checked set's CDHash (program_pool.build_pool).
  void poolAndTrie(std::vector<Program> sets) {
    const auto poolSlot = slot("program_pbl"), trieSlot = slot("program_trie");
    std::sort(sets.begin(), sets.end(), [](const Program &a, const Program &b) { return a.path < b.path; });
    std::map<std::string, uint64_t> offsets, indexed;
    for (const auto &p : sets) {
      offsets[p.path] = pool.size();
      pool += p.data;
      pool.resize((pool.size() + 7) & ~size_t(7), '\0');
      require(pool.size() <= poolSlot.reserve, "program-pool-reserve");
    }
    for (const auto &[key, path] : originalKeys)
      if (key.compare(0, 8, "/cdhash/") != 0 && offsets.count(path))
        indexed[key] = offsets[path];
    for (const auto &p : sets) {
      if (p.id.checkCdhash)
        indexed["/cdhash/" + p.id.cdhash] = offsets[p.path];
      require(indexed.count(p.path) && indexed[p.path] == offsets[p.path], "program-trie-canonical", p.path);
    }
    trie = writePathTrie(indexed, pool.size());
    trie.resize((trie.size() + 7) & ~size_t(7), '\0');
    require(trie.size() <= trieSlot.reserve && poolSlot.address % 8 == 0 && trieSlot.address % 8 == 0 &&
                family.read(poolSlot.address, pool.size()).zero() && family.read(trieSlot.address, trie.size()).zero(),
            "program-slot");
  }

  // The finished family: 32 files cloned (or already written in place), the metadata subcache and main written once.
  void writeFamily() {
    worker::Step step("write-family");
    const auto ro = slot("ro"), pbl = slot("cached_pbl"), poolSlot = slot("program_pbl"),
               trieSlot = slot("program_trie");
    hao_total(int64_t(family.main().bytes().size + family.files.back()->bytes().size));
    if (!r.keepExistingSubcaches)
      for (size_t i = 1; i + 1 < family.files.size(); ++i)
        cloneFile(family.files[i]->file.path, made.add(family.files[i]->name()));
    auto last = writeFile(made.add(family.files.back()->name()), *family.files.back(),
                          {{metadataOffset(ro.address, header.size()), cache::Span(header)},
                           {metadataOffset(pbl.address, cached.size()), cache::Span(cached)},
                           {metadataOffset(poolSlot.address, pool.size()), cache::Span(pool)},
                           {metadataOffset(trieSlot.address, trie.size()), cache::Span(trie)}},
                          threads);
    struct __attribute__((packed)) {
      uint64_t pool, poolSize, trie;
      uint32_t trieSize;
    } programHeader{poolSlot.address, pool.size(), trieSlot.address, uint32_t(trie.size())};
    writeFile(made.add(BASE), family.main(), mainOverlays(last, {reinterpret_cast<const uint8_t *>(&programHeader), 28}),
              threads);
    fs::remove_all(scratch);
  }

  // The atlas and map (sidecars.derive, with libobjc's __OBJC_RO and __OBJC_RW left out as the source's are).
  void sidecars() {
    cache::Family finished((made.out / BASE).string(), cache::Contract{uint32_t(r.images), uint32_t(r.subcaches)});
    auto objc = std::find_if(source.images.begin(), source.images.end(),
                             [](const auto &image) { return image.path == "/usr/lib/libobjc.A.dylib"; });
    require(objc != source.images.end(), "sidecar-exclusions");
    llvm::json::Array rules;
    const auto record = sidecars::imageRecord(source, *objc); // kept: the loop reads into it
    for (const auto &seg : *record.getArray("segs")) {
      const auto &s = *seg.getAsObject();
      if (s.getString("name") != llvm::StringRef("__OBJC_RO") && s.getString("name") != llvm::StringRef("__OBJC_RW"))
        continue;
      llvm::json::Object rule{{"image", objc->path}};
      for (const char *key : {"name", "padr", "size", "fsze", "maximum", "initial", "sections", "flags", "raw_name"})
        rule[key] = *s.get(key);
      rules.push_back(std::move(rule));
    }
    auto [atlas, map] = sidecars::derive(finished, rules);
    writeNew(made.add(std::string(BASE) + ".atlas"), atlas);
    writeNew(made.add(std::string(BASE) + ".map"), map);
    hao_count("images", r.images);
    besideFiles(finished);
  }

  // The files beside the family: what the fold reads (build.json, provider-provenance.json, retired-roots.txt) and
  // the guest metadata provider's sidecar, checked against the header the witness runtime's recipe placed.
  void besideFiles(const cache::Family &finished) {
    std::map<std::string, std::string> out;
    const auto selection = readJson(r.selection);
    for (const auto &[name, path] : selection.at("providers").dict().members())
      out["retired-roots.txt"] += path.str().substr(path.str().find_first_not_of('/')) + '\n';
    json::Object provenance;
    provenance.set("schema", 1);
    provenance.set("build", r.build);
    provenance.set("provider_sources", readJson(r.provenance).at("provider_sources"));
    out["provider-provenance.json"] = json::dump(json::Value(std::move(provenance))) + "\n";
    out["build.json"] = buildRecord(selection) + "\n";
    if (!r.runtimeRecipe.empty() || r.guestProviderOffset != 0)
      out["hao-cache-provider"] = providerSidecar(finished);
    if (!r.recipe.empty()) {
      hao_phase("recipes"); // kept for developers: make runtime-probes reads them
      for (auto &[name, bytes] : intake::preserveRecipes(r.recipe))
        out[name] = std::move(bytes);
    }
    for (const auto &[name, bytes] : out) {
      writeNew(made.add(name), bytes);
      require(hao_file(name.c_str()), "cannot-write", name);
    }
  }

  std::string buildRecord(const json::Value &selection) const {
    uint32_t n = 0;
    _NSGetExecutablePath(nullptr, &n);
    std::string self(n, '\0');
    require(_NSGetExecutablePath(self.data(), &n) == 0, "worker-path");
    json::Object record;
    record.set("architecture", "x86_64");
    record.set("build", r.build);
    record.set("cache_files", r.subcaches + 1);
    record.set("git_commit", nullptr);
    record.set("git_dirty", nullptr);
    record.set("images", r.images);
    if (!r.capture.empty()) { // the source cache's files with the sha256 read-cache checked: the builder VM's fold
      const auto capture = readJson(r.capture);
      json::Array inputs;
      for (const auto &row : capture.at("files").list())
        inputs.push_back(row);
      record.set("inputs", json::Value(std::move(inputs)));
    }
    record.set("os", r.views.count("os") ? r.views.at("os") : "");
    record.set("prebuilt_loaders", true);
    record.set("providers", selection.at("providers"));
    record.set("revision", "cache-rebuild " + cache::MappedFile(self.c_str()).sha256().substr(0, 12));
    record.set("system", r.views.at("system"));
    record.set("unit", "cache/shared-cache");
    return json::dump(json::Value(std::move(record)));
  }

  std::string providerSidecar(const cache::Family &finished) const {
    uint64_t offset = r.guestProviderOffset, regOffset = r.guestRegionOffset, regSize = r.guestRegionSize;
    if (!r.runtimeRecipe.empty()) {
      const auto runtime = readJson(r.runtimeRecipe);
      const auto &provider = runtime.at("guest_provider");
      offset = provider.at("offset").u64();
      regOffset = provider.at("region_offset").u64();
      regSize = provider.at("region_size").u64();
    }
    require(offset && offset % 8 == 0, "guest-provider-offset");
    auto head = finished.read(finished.base + offset, 48);
    auto version = head.u32(8), size = head.u32(12);
    require(head.u64(0) == 0x315056444d535748 && ((version == 2 && size == 40) || (version == 3 && size == 48)) &&
                head.u64(16) == 0 && (version == 2 || head.u64(40) == 0) &&
                head.u64(24) == regOffset && head.u64(32) == regSize,
            "guest-provider-header");
    std::string sidecar("HAOCACHE", 8);
    uint32_t words[2] = {1, 48};
    uint64_t tail[2] = {offset, 0};
    sidecar.append(reinterpret_cast<const char *>(words), 8);
    sidecar.append(reinterpret_cast<const char *>(finished.main().bytes().at(88, 16)), 16);
    sidecar.append(reinterpret_cast<const char *>(tail), 16);
    return sidecar;
  }

  void keep() { made.kept = true; }
};

int run() {
  Request r;
  if (!r.read())
    return HAO_EXIT_STOP;
  if (!r.valid())
    return hao_stop("bad-request", "field", "family", "problem", "geometry", nullptr);
  // weights: shares of the time measured at the seam
  std::vector<hao_phase_t> phases = {{"program-inputs", "programs", HAO_UNKNOWN, 4},
                                     {"cached-loaders", "bytes", HAO_UNKNOWN, 8},
                                     {"programs", "programs", HAO_UNKNOWN, 45},
                                     {"write-family", "bytes", HAO_UNKNOWN, 8},
                                     {"sidecars", "images", HAO_UNKNOWN, 2}};
  if (!r.recipe.empty())
    phases.push_back({"recipes", "bytes", HAO_UNKNOWN, 3});
  phases.push_back({"verify", "bytes", HAO_UNKNOWN, 6});
  hao_plan(phases.data(), phases.size());
  return worker::guarded([&]() -> int {
    try {
      require(fs::is_empty(hao_out()), "output-not-empty", hao_out());
      Rebuild rebuild(r);
      hao_phase("program-inputs");
      rebuild.programInputs();
      hao_phase("cached-loaders");
      rebuild.cachedLoaderSet();
      rebuild.cachedFamily();
      hao_phase("programs");
      rebuild.poolAndTrie(rebuild.programSets());
      hao_phase("write-family");
      rebuild.writeFamily();
      hao_phase("sidecars");
      rebuild.sidecars();
      hao_phase("verify"); // one independent read-back: the result names each family file with its size and sha256
      intake::inspectFamily(hao_out(), unsigned(r.threads), true);
      rebuild.keep();
      return hao_done();
    } catch (const intake::Stop &e) {
      cache::refuse(e.reason, e.path.string());
    }
  });
}
cache::Operation operation("loaders", run);
} // namespace

void runDirect(const DirectRequest &dr, const cache::Family &source, const cache::json::Value &layout) {
  Request r;
  r.family = dr.family;
  r.generator = dr.generator;
  r.generatorSha = dr.generatorSha;
  r.selection = dr.selection;
  r.provenance = dr.provenance;
  r.build = dr.build;
  r.capture = dr.capture;
  r.images = dr.images;
  r.subcaches = dr.subcaches;
  r.sourceImages = int64_t(source.images.size());
  r.sourceSubcaches = int64_t(source.files.size() - 1);
  r.threads = dr.threads;
  r.views = dr.views;
  r.guestProviderOffset = dr.guestProviderOffset;
  r.guestRegionOffset = dr.guestRegionOffset;
  r.guestRegionSize = dr.guestRegionSize;
  r.keepExistingSubcaches = dr.keepExistingSubcaches;
  r.scratchDir = dr.scratchDir;
  try {
    Rebuild rebuild(r, &source, &layout);
    hao_phase("program-inputs");
    rebuild.programInputs();
    hao_phase("cached-loaders");
    rebuild.cachedLoaderSet();
    rebuild.cachedFamily();
    hao_phase("programs");
    rebuild.poolAndTrie(rebuild.programSets());
    hao_phase("write-family");
    rebuild.writeFamily();
    hao_phase("sidecars");
    rebuild.sidecars();
    if (dr.runVerify) {
      hao_phase("verify");
      intake::inspectFamily(hao_out(), dr.threads, true);
    }
    rebuild.keep();
  } catch (const intake::Stop &e) {
    cache::refuse(e.reason, e.path.string());
  }
}

} // namespace loaders
