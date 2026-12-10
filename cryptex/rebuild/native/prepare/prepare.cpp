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
#include "prepare.h"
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

// PATH is ROOT or below it; both are real paths.
bool inside(const std::string &path, const std::string &root) {
  return path == root || (path.size() > root.size() && path.compare(0, root.size(), root) == 0 && path[root.size()] == '/');
}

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

const char *const INTAKE[] = {"capture-manifest.json", "provider-inputs.json", "run-provenance.json"};

// The intake documents, each checked against its pin and for this build.
void readIntake(Preparation &p, const Request &request, const std::string &outDir) {
  p.intake = realPath(request.intake), p.out = realPath(outDir);
  require(request.publishedAt.empty() || request.publishedAt[0] == '/', "published-at-not-absolute");
  p.named = request.publishedAt.empty() ? p.out : request.publishedAt;
  p.intakePins = json::parse(request.pins);
  require(p.intakePins.dict().size() == 3, "intake-pins-incomplete");
  std::vector<const json::Value *> pinRows;
  for (const char *name : INTAKE) {
    const json::Value &pin = p.intakePins.at(name);
    require(pin.at("path").str() == p.intake + "/" + name, "intake-pin-path");
    pinRows.push_back(&pin);
  }
  p.sources.verify(pinRows, request.threads);
  json::Value *documents[] = {&p.capture, &p.pins, &p.provenance};
  for (int i = 0; i < 3; i++) {
    *documents[i] = json::parse(p.sources.file(p.intakePins.at(INTAKE[i]).at("path").str()).bytes().text());
    auto *schema = documents[i]->find("schema");
    auto *build = documents[i]->find("build");
    require(schema && schema->isInteger() && schema->u64() == 1 && build && build->isString() && build->str() == request.build,
            "intake-build-or-schema");
  }
  auto *kind = p.provenance.find("kind");
  require(kind && kind->isString() && kind->str() == "dyld-cache-build/run-inputs", "intake-provenance-kind");
  p.pristine = realPath(p.provenance.at("pristine_os").str()), p.patched = realPath(p.provenance.at("patched_system").str());
  require(emptyFolder(p.out) && !inside(p.out, p.pristine) && !inside(p.out, p.patched) && !inside(p.out, p.intake),
          "output-not-fresh-or-inside-sources");
}

// Every source file against its pin, before anything is read from it.
void verifySources(Preparation &p, unsigned threads) {
  std::vector<const json::Value *> rows;
  for (auto &row : p.capture.at("files").list())
    rows.push_back(&row);
  for (auto &[key, canonical] : p.selected().members())
    rows.push_back(&p.pins.at("inputs").at(key));
  rows.push_back(&p.provenance.at("target_dyld"));
  for (auto &[name, row] : p.provenance.at("build_evidence").dict().members())
    rows.push_back(&row);
  p.sources.verify(rows, threads);
  for (auto *row : rows)
    p.verified.set(row->at("path").str(), pinOf(*row));
}

// Each source is where the provenance says: the cache in the pristine OS, providers and dyld in the patched
// System, or a provider in a built file that the provenance names with the same path and hash.
void checkOrigins(const Preparation &p) {
  for (auto &row : p.capture.at("files").list())
    require(inside(row.at("path").str(), p.pristine), "cache-source-outside-pristine-os");
  const json::Value *origins = p.provenance.find("provider_sources");
  for (auto &[key, canonical] : p.selected().members()) {
    const json::Value &input = p.pins.at("inputs").at(key);
    const json::Value *origin = origins ? origins->find(key) : nullptr;
    const json::Value *where = origin ? origin->find("origin") : nullptr;
    if (where && where->isString() && where->str() == "file")
      require(origin->at("path").str() == input.at("path").str() && origin->at("sha256").str() == input.at("sha256").str(),
              "file-provider-source-differs", [&] { return key; });
    else
      require(inside(input.at("path").str(), p.patched), "provider-source-outside-patched-system", [&] { return key; });
  }
  require(inside(p.provenance.at("target_dyld").at("path").str(), p.patched), "target-dyld-outside-patched-system");
  require(p.capture.at("main").str() == p.pins.at("inputs").at("cache_main").at("path").str() &&
              p.capture.at("main").str() == p.capture.at("files").list().at(0).at("path").str(),
          "cache-source-identity");
}

// The providers, each read alone (so the order of the work does not matter); one whose install name differs
// from its path in the cache is rewritten first, in memory.
void readProviders(Preparation &p, unsigned threads, worker::Outputs &outputs) {
  const json::Object &selected = p.selected();
  p.providers.resize(selected.size());
  p.normalized.resize(selected.size());
  std::vector<json::Value> transformations(selected.size());
  parallel(selected.size(), threads, [&](size_t i) {
    const std::string &key = selected.members()[i].first, &canonical = selected.members()[i].second.str();
    const json::Value &record = p.pins.at("inputs").at(key);
    Span raw = p.sources.file(record.at("path").str()).bytes();
    const json::Value &normalization = record.at("normalization");
    if (!normalization.isNull()) {
      auto [bytes, transformation] = normalizeGraphics(raw, record.at("sha256").str(),
                                                       normalization.at("source_install_name").str(), canonical);
      p.normalized[i] = std::move(bytes);
      transformations[i] = std::move(transformation);
      raw = Span(p.normalized[i]);
      p.providers[i].prepared = O({{"path", p.named + "/producer-inputs/" + key}, {"size", raw.size}, {"sha256", Sha256::hexOf(raw)}});
    } else {
      p.providers[i].prepared = pinOf(record);
    }
    p.providers[i].key = key;
    p.providers[i].image = std::make_unique<Provider>(key, raw, canonical);
    hao_item(key.c_str());
    hao_add(1);
  });
  for (size_t i = 0; i < p.providers.size(); i++)
    if (!p.normalized[i].empty()) {
      json::Value record = p.providers[i].prepared;
      record.dict().set("transformation", transformations[i]);
      record.dict().set("verification", json::Object{});
      p.normalizations.set(p.providers[i].key, std::move(record));
      outputs.add("producer-inputs/" + p.providers[i].key, p.normalized[i]);
    }
}

// The plan and what follows from it, with their documents.
void planProviders(Preparation &p, bool transfer, worker::Outputs &outputs) {
  {
    worker::Step step("import-closure");
    outputs.add("import-closure.json", json::dump(importClosure(*p.family, p.providers)) + "\n");
  }
  worker::running();
  {
    worker::Step step("plan");
    p.plan = producerPlan(*p.family, p.providers);
  }
  worker::Step documents("plan-document-and-transfer");
  PlanInputs inputs{p.intake + "/provider-inputs.json", p.intakePins.at("provider-inputs.json").at("sha256").str(),
                    json::Value(p.normalizations), json::Value(p.verified)};
  json::Value document = planDocument(p.plan, inputs);
  document.dict().set("source_manifest", O({{"path", p.intake + "/capture-manifest.json"},
                                            {"sha256", p.intakePins.at("capture-manifest.json").at("sha256")}}));
  p.planDoc = document;
  outputs.add("provider-plan.json", json::dump(document) + "\n");
  worker::running();
  if (transfer) { // needs the cache's ObjC tables, like the baselines
    std::set<std::string> targets;
    for (auto &planned : p.plan.providers)
      if (planned.replaces)
        targets.insert(planned.input->image->canonical);
    p.transfer = objcTransfer(*p.family, p.providers, targets);
    outputs.add("objc-transfer.json", json::dump(p.transfer) + "\n");
  }
  hao_add(static_cast<int64_t>(p.providers.size()));
}

// Every signed page and slide chain of the source family, as the operation source-audit does it.
void auditSource(const Preparation &p, worker::Outputs &outputs) {
  const json::Value &pin = p.intakePins.at("capture-manifest.json");
  try {
    for (auto &[name, text] : intake::auditSources(pin.at("path").str(), pin.at("sha256").str(), false))
      outputs.add("source-metadata/" + name, text);
  } catch (const intake::Stop &stop) {
    refuse(stop.reason, stop.path.string());
  }
}

} // namespace

namespace prepare {

void prepareProducer(Preparation &p, const Request &request, worker::Outputs &outputs) {
  unsigned threads = request.threads;
  readIntake(p, request, outputs.root());
  {
    worker::Step step("verify-sources");
    verifySources(p, threads);
  }
  checkOrigins(p);
  for (const auto &row : p.capture.at("files").list())
    p.sources.file(row.at("path").str()).retainSource();
  // The audit counts the cache's files; the providers count twice, read and planned.
  hao_total(static_cast<int64_t>(2 * p.selected().size() + (request.baselines ? p.capture.at("cache_files").u64() : 0)));
  {
    worker::Step step("read-providers");
    readProviders(p, threads, outputs);
  }
  p.family = std::make_unique<Family>(p.capture.at("main").str(),
                                      Contract{static_cast<uint32_t>(p.capture.at("images").u64()),
                                               static_cast<uint32_t>(p.capture.at("cache_files").u64() - 1)});
  p.family->aliases(); // read once here: the jobs below share the family
  worker::running();
  // Three jobs that share nothing but the read-only family: the plan, the source baselines, the source audit.
  size_t jobs = !request.baselines ? 1 : (request.writeBaselines ? 3 : 2);
  parallel(jobs, threads, [&](size_t job) {
    if (job == 0) {
      planProviders(p, request.baselines, outputs);
    } else if (request.writeBaselines && job == 1) {
      worker::Step step("source-baselines");
      sourceMetadata(*p.family, outputs, p.named, std::max(1u, threads - 1));
    } else {
      worker::Step step("source-audit");
      auditSource(p, outputs);
    }
  });
  p.family->unchanged();
  worker::Step step("verify-sources-again");
  p.sources.again(threads);
}

} // namespace prepare

namespace {

int run() {
  Request request;
  request.intake = hao_req_string("intake"), request.build = hao_req_string("build");
  const char *pinsText = hao_req_json("intake-pins");
  // The plan names the rewritten provider inputs by path. They are named below this folder: the output folder,
  // or the place the caller will move its contents to.
  request.publishedAt = hao_req_string_or("published-at", "");
  // False leaves out source-metadata/ and objc-transfer.json: for a made-up cache without ObjC, Swift and loader
  // tables (the tests).
  request.baselines = hao_req_bool_or("baselines", true);
  int64_t threads = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range", nullptr);
  if (!pinsText)
    return hao_stop("bad-request", "field", "intake-pins", "problem", "missing", nullptr);
  request.pins = pinsText, request.threads = static_cast<unsigned>(threads);
  hao_phase_t phase = {"prepare", "libraries", HAO_UNKNOWN, 1};
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  return worker::guarded([&]() -> int {
    Preparation prepared;
    worker::Outputs outputs;
    prepareProducer(prepared, request, outputs);
    outputs.publish();
    hao_count("libraries", static_cast<int64_t>(prepared.providers.size()));
    hao_count("imports", static_cast<int64_t>(prepared.plan.bindUses));
    return outputs.accept();
  });
}

cache::Operation operation("prepare", run);

} // namespace
