// Operation "prepare": from the three intake documents to the provider plan, the import closure and the source
// baselines, at the seam of Python's run_prepare.prepare_producer. It reads the documents, checks every source
// file against its pin, reads the providers, and writes producer-inputs/KEY (a provider whose install name had to
// be rewritten), import-closure.json, provider-plan.json and source-metadata/. The ObjC transfer plan and the
// report over all of them are still Python's.
#include "../core/files.h"
#include "../core/operation.h"
#include "../intake.h"
#include "baselines.h"
#include "transfer.h"
#include "../worker.h"
#include "hao_worker.h"
#include "plan.h"
#include <atomic>
#include <climits>
#include <cstdlib>
#include <dirent.h>
#include <thread>

using namespace prepare;

namespace prepare {

// Runs WORK(i) for i below COUNT on up to THREADS threads; the first failure is thrown after all have ended.
void parallel(size_t count, unsigned threads, const std::function<void(size_t)> &work) {
  std::atomic<size_t> next{0};
  std::atomic<bool> failed{false};
  std::exception_ptr error;
  std::atomic_flag reported = ATOMIC_FLAG_INIT;
  auto loop = [&] {
    while (!failed) {
      size_t i = next++;
      if (i >= count)
        break;
      try {
        worker::running();
        work(i);
      } catch (...) {
        if (!reported.test_and_set())
          error = std::current_exception();
        failed = true;
      }
    }
  };
  std::vector<std::thread> pool;
  for (unsigned t = 1; t < threads && t < count; t++)
    pool.emplace_back(loop);
  loop();
  for (auto &t : pool)
    t.join();
  if (error)
    std::rethrow_exception(error);
}

} // namespace prepare

namespace {

std::string realPath(const std::string &path) {
  char buffer[PATH_MAX];
  require(realpath(path.c_str(), buffer) != nullptr, "source-path", [&] { return path; });
  return buffer;
}

// PATH is ROOT or below it; both are real paths.
bool inside(const std::string &path, const std::string &root) {
  return path == root || (path.size() > root.size() && path.compare(0, root.size(), root) == 0 && path[root.size()] == '/');
}

struct Source {
  std::string path;
  std::unique_ptr<MappedFile> file;
  std::string sha256;
};

// Python's pin and _verified: the record names the real path, and the file has that size and SHA-256 and did
// not change while it was read.
class Sources {
  std::map<std::string, Source> files; // by path

public:
  // RECORDS are {path, size, sha256}; all are hashed, in parallel.
  void verify(const std::vector<const json::Value *> &records, unsigned threads) {
    std::vector<Source *> fresh;
    for (auto *record : records) {
      const std::string &path = record->at("path").str();
      require(realPath(path) == path, "input-pin-path-not-real", [&] { return path; });
      if (!files.count(path))
        fresh.push_back(&files.emplace(path, Source{path, nullptr, {}}).first->second);
    }
    parallel(fresh.size(), threads, [&](size_t i) {
      fresh[i]->file = std::make_unique<MappedFile>(fresh[i]->path);
      fresh[i]->sha256 = Sha256::hexOf(fresh[i]->file->bytes());
      fresh[i]->file->unchanged();
    });
    for (auto *record : records) {
      const Source &source = files.at(record->at("path").str());
      require(source.file->size() == record->at("size").u64() && source.sha256 == record->at("sha256").str(),
              "input-pin-drift", [&] { return source.path; });
    }
  }
  const MappedFile &file(const std::string &path) const { return *files.at(path).file; }
  // Hashes every file again: nothing may have changed while the plan was made.
  void again(unsigned threads) {
    std::vector<Source *> all;
    for (auto &entry : files)
      all.push_back(&entry.second);
    parallel(all.size(), threads, [&](size_t i) {
      all[i]->file->unchanged();
      require(Sha256::hexOf(all[i]->file->bytes()) == all[i]->sha256, "input-pin-drift", [&] { return all[i]->path; });
      all[i]->file->unchanged();
    });
  }
};

json::Value pinOf(const json::Value &record) {
  return O({{"path", record.at("path")}, {"size", record.at("size")}, {"sha256", record.at("sha256")}});
}

bool emptyFolder(const std::string &path) {
  DIR *d = opendir(path.c_str());
  if (!d)
    return false;
  bool empty = true;
  while (dirent *e = readdir(d))
    if (std::string_view(e->d_name) != "." && std::string_view(e->d_name) != "..")
      empty = false;
  closedir(d);
  return empty;
}

int run() {
  std::string intakeArgument = hao_req_string("intake"), build = hao_req_string("build");
  const char *pinsText = hao_req_json("intake-pins");
  // The plan names the rewritten provider inputs by path. They are named below this folder: the output folder,
  // or the place the caller will move its contents to.
  std::string publishedAt = hao_req_string_or("published-at", "");
  // False leaves out source-metadata/ and objc-transfer.json: for a made-up cache without ObjC, Swift and loader
  // tables (the tests).
  bool baselines = hao_req_bool_or("baselines", true);
  int64_t threadCount = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (threadCount < 1 || threadCount > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range", nullptr);
  if (!pinsText)
    return hao_stop("bad-request", "field", "intake-pins", "problem", "missing", nullptr);
  unsigned threads = static_cast<unsigned>(threadCount);
  hao_phase_t phase = {"prepare", "libraries", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&]() -> int {
    const std::string intake = realPath(intakeArgument), out = realPath(hao_out());
    require(publishedAt.empty() || publishedAt[0] == '/', "published-at-not-absolute");
    const std::string named = publishedAt.empty() ? out : publishedAt;
    json::Value intakePins = json::parse(pinsText);
    static const char *names[] = {"capture-manifest.json", "provider-inputs.json", "run-provenance.json"};
    require(intakePins.dict().size() == 3, "intake-pins-incomplete");
    Sources sources;
    std::vector<const json::Value *> pinRows;
    for (const char *name : names) {
      const json::Value &pin = intakePins.at(name);
      require(pin.at("path").str() == intake + "/" + name, "intake-pin-path");
      pinRows.push_back(&pin);
    }
    sources.verify(pinRows, threads);
    json::Value docs[3];
    for (int i = 0; i < 3; i++) {
      docs[i] = json::parse(sources.file(intakePins.at(names[i]).at("path").str()).bytes().text());
      auto *schema = docs[i].find("schema");
      auto *documentBuild = docs[i].find("build");
      require(schema && schema->isInteger() && schema->u64() == 1 && documentBuild && documentBuild->isString() &&
                  documentBuild->str() == build,
              "intake-build-or-schema");
    }
    const json::Value &capture = docs[0], &pins = docs[1], &provenance = docs[2];
    auto *kind = provenance.find("kind");
    require(kind && kind->isString() && kind->str() == "dyld-cache-build/run-inputs", "intake-provenance-kind");
    const json::Object &selected = pins.at("providers").dict();
    const std::string pristine = realPath(provenance.at("pristine_os").str()),
                      patched = realPath(provenance.at("patched_system").str());
    require(emptyFolder(out) && !inside(out, pristine) && !inside(out, patched) && !inside(out, intake),
            "output-not-fresh-or-inside-sources");

    // Every source file against its pin, before anything is read from it.
    std::vector<const json::Value *> rows;
    for (auto &row : capture.at("files").list())
      rows.push_back(&row);
    for (auto &[key, canonical] : selected.members())
      rows.push_back(&pins.at("inputs").at(key));
    rows.push_back(&provenance.at("target_dyld"));
    for (auto &[name, row] : provenance.at("build_evidence").dict().members())
      rows.push_back(&row);
    sources.verify(rows, threads);
    json::Object verified;
    for (auto *row : rows)
      verified.set(row->at("path").str(), pinOf(*row));
    for (auto &row : capture.at("files").list())
      require(inside(row.at("path").str(), pristine), "cache-source-outside-pristine-os");
    // A provider read from a built file is outside the System by design; the provenance must say so, with the
    // same path and hash as its pinned input.
    const json::Value *origins = provenance.find("provider_sources");
    for (auto &[key, canonical] : selected.members()) {
      const json::Value &input = pins.at("inputs").at(key);
      const json::Value *origin = origins ? origins->find(key) : nullptr;
      const json::Value *where = origin ? origin->find("origin") : nullptr;
      if (where && where->isString() && where->str() == "file")
        require(origin->at("path").str() == input.at("path").str() && origin->at("sha256").str() == input.at("sha256").str(),
                "file-provider-source-differs", [&] { return key; });
      else
        require(inside(input.at("path").str(), patched), "provider-source-outside-patched-system", [&] { return key; });
    }
    require(inside(provenance.at("target_dyld").at("path").str(), patched), "target-dyld-outside-patched-system");
    require(capture.at("main").str() == pins.at("inputs").at("cache_main").at("path").str() &&
                capture.at("main").str() == capture.at("files").list().at(0).at("path").str(),
            "cache-source-identity");

    // The providers: each read alone, so the order of the work does not matter.
    hao_total(static_cast<int64_t>(2 * selected.size() + (baselines ? capture.at("cache_files").u64() : 0))); // the audit counts files
    std::vector<ProviderInput> providers(selected.size());
    std::vector<std::string> normalized(selected.size());
    std::vector<json::Value> transformations(selected.size());
    parallel(selected.size(), threads, [&](size_t i) {
      const std::string &key = selected.members()[i].first, &canonical = selected.members()[i].second.str();
      const json::Value &record = pins.at("inputs").at(key);
      Span raw = sources.file(record.at("path").str()).bytes();
      const json::Value &normalization = record.at("normalization");
      if (!normalization.isNull()) {
        auto [bytes, transformation] = normalizeGraphics(raw, record.at("sha256").str(),
                                                         normalization.at("source_install_name").str(), canonical);
        normalized[i] = std::move(bytes);
        transformations[i] = std::move(transformation);
        raw = Span(normalized[i]);
        providers[i].prepared = O({{"path", named + "/producer-inputs/" + key}, {"size", raw.size}, {"sha256", Sha256::hexOf(raw)}});
      } else {
        providers[i].prepared = pinOf(record);
      }
      providers[i].key = key;
      providers[i].image = std::make_unique<Provider>(key, raw, canonical);
      hao_item(key.c_str());
      hao_add(1);
    });
    json::Object normalizations;
    worker::Outputs outputs;
    for (size_t i = 0; i < providers.size(); i++)
      if (!normalized[i].empty()) {
        json::Value record = providers[i].prepared;
        record.dict().set("transformation", transformations[i]);
        record.dict().set("verification", json::Object{});
        normalizations.set(providers[i].key, std::move(record));
        outputs.add("producer-inputs/" + providers[i].key, normalized[i]);
      }

    Family family(capture.at("main").str(), Contract{static_cast<uint32_t>(capture.at("images").u64()),
                                                     static_cast<uint32_t>(capture.at("cache_files").u64() - 1)});
    family.aliases(); // read once here: the jobs below share the family
    worker::running();
    uint64_t bindUses = 0;
    // Three jobs that share nothing but the read-only family: the plan, the source baselines, the source audit.
    parallel(baselines ? 3 : 1, threads, [&](size_t job) {
      if (job == 0) {
        outputs.add("import-closure.json", json::dump(importClosure(family, providers)) + "\n");
        worker::running();
        const std::string manifest = intake + "/provider-inputs.json";
        PlanInputs inputs{manifest, intakePins.at("provider-inputs.json").at("sha256").str(),
                          json::Value(std::move(normalizations)), json::Value(std::move(verified))};
        Plan planned = producerPlan(family, providers);
        json::Value plan = planDocument(planned, inputs);
        plan.dict().set("source_manifest", O({{"path", intake + "/capture-manifest.json"},
                                              {"sha256", intakePins.at("capture-manifest.json").at("sha256")}}));
        bindUses = plan.at("resolved_pointer_bind_uses").u64();
        outputs.add("provider-plan.json", json::dump(plan) + "\n");
        std::set<std::string> targets;
        for (auto &row : plan.at("path_trie").at("replacements").list())
          targets.insert(row.at("path").str());
        worker::running();
        if (baselines) // needs the cache's ObjC tables, like the baselines
          outputs.add("objc-transfer.json", json::dump(objcTransfer(family, providers, targets)) + "\n");
        hao_add(static_cast<int64_t>(selected.size()));
      } else if (job == 1) {
        sourceMetadata(family, outputs, named, std::max(1u, threads - 1));
      } else {
        // Every signed page and slide chain of the source family, as the operation source-audit does it.
        try {
          for (auto &[name, text] : intake::auditSources(intakePins.at("capture-manifest.json").at("path").str(),
                                                         intakePins.at("capture-manifest.json").at("sha256").str(), false))
            outputs.add("source-metadata/" + name, text);
        } catch (const intake::Stop &stop) {
          refuse(stop.reason, stop.path.string());
        }
      }
    });

    family.unchanged();
    sources.again(threads);
    outputs.publish();
    hao_count("libraries", static_cast<int64_t>(selected.size()));
    hao_count("imports", static_cast<int64_t>(bindUses));
    return outputs.accept();
  });
}

cache::Operation operation("prepare", run);

} // namespace
