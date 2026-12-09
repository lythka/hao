// Operation "emit": from the provider plan to the structural family, at the seam of
// `tools/build-cache.py --stage family`. It writes the main file, the original subcaches, one subcache for each
// provider, build-report.json and image-records.json.
//
// Python copies each file and edits the copy in place. Here each file is described (source ranges of the mapped
// input, the new bytes, checked edits) and written once with its signature; then every written file is mapped
// and read back: its structure, every page against its signature, and the family as a whole.
#include "emit.h"
#include "../core/operation.h"
#include "../core/writer.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <mutex>
#include <unistd.h>

using namespace emit;
using cache::require;

namespace {

// Cache files written below the output folder; removed again unless the result takes them.
struct Made {
  std::vector<std::string> paths;
  std::mutex lock;
  bool taken = false;
  void add(const std::string &path) {
    std::lock_guard<std::mutex> hold(lock);
    paths.push_back(path);
  }
  ~Made() {
    if (!taken)
      for (auto &path : paths)
        unlink(path.c_str());
  }
};

struct FileOut {
  std::string name;
  cache::Written written;
  std::unique_ptr<cache::CacheFile> readBack;
  cache::SignatureInfo signature;
};

json::Object signatureReport(const FileOut &file) {
  json::Object o;
  o.set("identifier", file.signature.identifier);
  o.set("code_limit", file.signature.codeLimit);
  o.set("signature_size", file.signature.signatureSize);
  o.set("text_size", file.signature.textSize);
  o.set("pages", file.signature.pages);
  o.set("cdhash", file.signature.cdhash);
  o.set("uuid", cache::hexBytes(file.written.uuid.data(), 16));
  return o;
}

// The written file, mapped: a cache file by structure, signed as the writer said, every page as its signature
// says, and the signature itself the one our signer makes from the bytes on disk.
void readBack(FileOut &file, const std::string &path, std::string_view identifier, uint64_t textSize,
              const Cancel &cancel, size_t index) {
  file.readBack = std::make_unique<cache::CacheFile>(path);
  Span data = file.readBack->bytes();
  require(data.size == file.written.size, "written-file-size", [&] { return file.name; });
  file.signature = cache::inspectSignature(data, false);
  uint64_t limit = file.signature.codeLimit;
  std::vector<cache::PageHash> hashes(limit / 4096);
  const uint64_t window = 4 << 20;
  for (uint64_t at = 0; at < limit; at += window) {
    if (cancel(index))
      cache::refuse("stopped");
    uint64_t end = std::min(limit, at + window);
    for (uint64_t page = at; page < end; page += 4096)
      hashes[page / 4096] = cache::Sha256::of(data.sub(page, 4096));
    hao_add(static_cast<int64_t>(end - at));
  }
  std::string expected = cache::signatureBlob(hashes, limit, identifier, textSize);
  Span found = data.from(limit);
  uint64_t table = 36 + cache::signatureGeometry(limit, identifier).hashesOffset;
  require(found.size == expected.size(), "written-signature-differs", [&] { return file.name; });
  require(found.sub(table, 32 * hashes.size()).equals(Span(expected).sub(table, 32 * hashes.size())), "code-page-hash",
          [&] { return file.name; });
  require(found.equals(Span(expected)) && file.signature.cdhash == file.written.cdhash &&
              !std::memcmp(data.at(88, 16), file.written.uuid.data(), 16),
          "written-signature-differs", [&] { return file.name; });
  hao_add(static_cast<int64_t>(found.size));
}

int emitFamily(const std::string &planPath, const std::string &planSha256, const std::string &manifestPath,
               const std::string &manifestSha256, unsigned threads) {
  Inputs in;
  hao_phase("emit-read");
  readInputs(in, planPath, planSha256, manifestPath, manifestSha256, threads,
             {[](int64_t total) { hao_total(total); }, [](uint64_t n) { hao_add(static_cast<int64_t>(n)); }});
  const cache::Family &family = *in.family;
  const cache::CacheFile &main = family.main();
  const std::string mainName = main.name();
  size_t originals = family.files.size(), providers = in.providers.size();

  hao_phase("emit-libraries");
  hao_total(static_cast<int64_t>(providers));
  parallel(providers, threads, [&](size_t i, const Cancel &) {
    ProviderInput &input = in.providers[i];
    input.image =
        std::make_unique<cache::Provider>(input.plan->at("key").str(), input.raw, input.plan->at("path").str());
  });
  std::vector<Record> records = imageRecords(in);
  // Every subcache in final order: the family's own, then one for each provider.
  std::vector<SubcacheRow> subcaches;
  for (size_t i = 1; i < originals; i++) {
    char suffix[32];
    snprintf(suffix, sizeof suffix, ".%02zu", i);
    subcaches.push_back({suffix, family.files[i]->mappings[0].address});
  }
  for (auto &input : in.providers)
    subcaches.push_back(
        {input.plan->at("new_subcache_suffix").str(), input.plan->at("placement").at("cache_header_address").u64()});
  cache::EditSet edits;
  std::vector<SubcachePlan> subcachePlans(originals);
  for (size_t i = 1; i < originals; i++)
    subcachePlans[i] = planSubcache(*family.files[i], static_cast<uint32_t>(i), records, family.images.size(), edits);
  MainPlan mainPlan = planMain(in, records, subcaches, edits, threads, nullptr);
  edits.seal();
  Span templateHeader = main.bytes().sub(0, main.headerSize);
  std::vector<ProviderFile> providerFiles(providers);
  parallel(providers, threads, [&](size_t i, const Cancel &) {
    providerFiles[i] = emitProvider(in.providers[i], templateHeader, records, mainName);
    hao_item(in.providers[i].plan->at("key").str().c_str());
    hao_add(1);
  });

  in.forgetProviders();

  // Writing: the subcaches side by side, then the main file, which names the others by the UUIDs they got.
  hao_phase("emit-write");
  size_t fileCount = originals + providers;
  std::vector<FileOut> files(fileCount);
  uint64_t bytes = mainPlan.limit + mainPlan.signatureSize;
  files[0].name = mainName;
  for (size_t i = 1; i < originals; i++) {
    files[i].name = family.files[i]->name();
    bytes += family.files[i]->bytes().size;
  }
  for (size_t i = 0; i < providers; i++) {
    files[originals + i].name = providerFiles[i].name;
    bytes += providerFiles[i].bytes.size();
  }
  hao_total(static_cast<int64_t>(bytes));
  const std::string out = hao_out();
  static const uint8_t noUuid[16] = {};
  Made made;
  worker::Outputs outputs;
  auto options = [&](unsigned hashThreads, const Cancel *cancel, size_t index) {
    cache::WriteOptions o;
    o.threads = hashThreads;
    o.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
    o.stopping = [cancel, index] { return cancel ? (*cancel)(index) : hao_stopping(); };
    return o;
  };
  parallel(fileCount - 1, threads, [&](size_t job, const Cancel &cancel) {
    size_t i = job + 1;
    const std::string path = out + "/" + files[i].name;
    hao_item(files[i].name.c_str());
    if (i < originals) {
      const cache::CacheFile &source = *family.files[i];
      const SubcachePlan &plan = subcachePlans[i];
      cache::Content content(source.signatureOffset);
      content.source(0, source.bytes().sub(0, source.signatureOffset));
      content.overlay(88, Span(noUuid, 16));
      content.overlay(plan.listsOffset, plan.lists.span().sub(0, plan.listEnd - plan.listsOffset));
      content.edits(edits, static_cast<uint32_t>(i));
      content.seal();
      files[i].written = cache::writeSigned(path, content, plan.identifier, plan.textSize, options(1, &cancel, job));
      made.add(path);
    } else {
      ProviderFile &provider = providerFiles[i - originals];
      cache::Content content(provider.limit);
      content.source(0, provider.bytes.span().sub(0, provider.limit));
      content.seal();
      files[i].written =
          cache::writeSigned(path, content, provider.identifier, provider.textSize, options(1, &cancel, job));
      made.add(path);
      provider.bytes = Bytes();
    }
  });
  for (size_t i = 1; i < fileCount; i++)
    mainPlan.setUuid(i - 1, files[i].written.uuid);
  {
    const std::string path = out + "/" + mainName;
    hao_item(mainName.c_str());
    uint64_t cutoff = mainPlan.cutoff;
    cache::Content content(mainPlan.limit);
    content.source(0, main.bytes().sub(0, cutoff));
    content.source(cutoff, mainPlan.extension.span());
    content.source(cutoff + mainPlan.growth, main.bytes().sub(cutoff, main.signatureOffset - cutoff));
    content.overlay(88, Span(noUuid, 16));
    content.edits(edits, 0);
    content.seal();
    files[0].written =
        cache::writeSigned(path, content, mainPlan.identifier, mainPlan.textSize, options(threads, nullptr, 0));
    made.add(path);
  }

  hao_phase("emit-check");
  hao_total(static_cast<int64_t>(bytes));
  parallel(fileCount, threads, [&](size_t i, const Cancel &cancel) {
    const std::string path = out + "/" + files[i].name;
    if (i == 0) {
      readBack(files[i], path, mainPlan.identifier, mainPlan.textSize, cancel, i);
    } else if (i < originals) {
      readBack(files[i], path, subcachePlans[i].identifier, subcachePlans[i].textSize, cancel, i);
    } else {
      const ProviderFile &provider = providerFiles[i - originals];
      readBack(files[i], path, provider.identifier, provider.textSize, cancel, i);
      require(files[i].readBack->mappings.size() == provider.mappings, "written-mapping-count",
              [&] { return provider.name; });
    }
  });
  std::vector<std::unique_ptr<cache::CacheFile>> written;
  for (auto &file : files)
    written.push_back(std::move(file.readBack));
  json::Value checks = verifyFamily(written, records, in.plan);
  written.clear();
  in.unchanged();

  // The report, with its members in the order build-cache.py gives them.
  json::Array outputReports, originalReports;
  {
    json::Object report;
    report.set("extension_used_end", mainPlan.extensionUsedEnd);
    report.set("signature", signatureReport(files[0]));
    report.set("file", mainName);
    report.set("size", files[0].written.size);
    report.set("sha256", files[0].written.sha256);
    originalReports.emplace_back(std::move(report));
  }
  for (size_t i = 1; i < originals; i++) {
    json::Object report;
    report.set("image_list_end", subcachePlans[i].listEnd);
    report.set("preserved_from", subcachePlans[i].preservedFrom);
    report.set("signature", signatureReport(files[i]));
    report.set("sha256", files[i].written.sha256);
    report.set("size", files[i].written.size);
    report.set("file", files[i].name);
    report.set("payload_bytes_preserved", family.files[i]->signatureOffset - subcachePlans[i].preservedFrom);
    originalReports.emplace_back(std::move(report));
  }
  for (size_t i = 0; i < providers; i++) {
    const json::Object &partial = providerFiles[i].report;
    const FileOut &file = files[originals + i];
    json::Object report;
    report.set("key", partial.at("key"));
    report.set("image_header", partial.at("image_header"));
    report.set("signature", signatureReport(file));
    report.set("pointer_count", partial.at("pointer_count"));
    report.set("image_list_end", partial.at("image_list_end"));
    report.set("macho", partial.at("macho"));
    report.set("sha256", file.written.sha256);
    report.set("size", file.written.size);
    report.set("file", file.name);
    outputReports.emplace_back(std::move(report));
  }
  json::Object result;
  result.set("schema", 1);
  result.set("classification", "emitted scratch components; metadata integration incomplete");
  result.set("stage", "family");
  result.set("producer_plan_sha256", in.planSha256);
  result.set("images", static_cast<uint64_t>(records.size()));
  result.set("outputs", std::move(outputReports));
  result.set("complete_candidate", false);
  result.set("original_files", std::move(originalReports));
  result.set("family_checks", std::move(checks));
  json::Array gates;
  for (const char *gate :
       {"Regenerate the path trie and v4 patch tables for the final graph.",
        "Retarget existing external references and encode the eight audited fixed missing-use literals.",
        "Emit provider ObjC category/class transformations and global ObjC lookup/header tables.",
        "Apply the verified Swift identity-index transformation while preserving required caches.",
        "Generate final cached-dylib and all required program loader sets from the final filesystem.",
        "Update atlas/map sidecars and regenerate affected identities/signatures after metadata integration.",
        "Pass complete offline checks and separately authorized target dyld/kernel/cryptex/SSV acceptance."})
    gates.emplace_back(gate);
  result.set("remaining_gates", std::move(gates));
  result.set("runtime_acceptance", "OPEN: no cache execution, shared-region operation or target test");
  {
    json::Object manifest, plan;
    manifest.set("path", in.manifestPath);
    manifest.set("sha256", in.manifestSha256);
    plan.set("path", in.planPath);
    plan.set("sha256", in.planSha256);
    result.set("source_manifest", std::move(manifest));
    result.set("producer_plan", std::move(plan));
  }

  for (auto &file : files)
    outputs.adopt(file.name, file.written.size, file.written.sha256);
  made.taken = true;
  outputs.add("build-report.json", json::dump(json::Value(std::move(result)), {true, false}) + "\n");
  outputs.add("image-records.json", json::dump(recordsDocument(records), {true, false}) + "\n");
  outputs.publish();
  hao_count("files", static_cast<int64_t>(fileCount + 2));
  hao_count("images", static_cast<int64_t>(records.size()));
  hao_count("libraries", static_cast<int64_t>(providers));
  return outputs.accept();
}

int run() {
  std::string plan = hao_req_string("plan"), planSha256 = hao_req_string("plan-sha256");
  std::string manifest = hao_req_string("source-manifest"), manifestSha256 = hao_req_string("source-manifest-sha256");
  int64_t threads = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range", nullptr);
  // Weights: seconds of a measured run on the 26B131 family.
  hao_phase_t phases[] = {{"emit-read", "bytes", HAO_UNKNOWN, 5},
                          {"emit-libraries", "libraries", HAO_UNKNOWN, 1},
                          {"emit-write", "bytes", HAO_UNKNOWN, 10},
                          {"emit-check", "bytes", HAO_UNKNOWN, 4}};
  hao_plan(phases, 4);
  return worker::guarded(
      [&] { return emitFamily(plan, planSha256, manifest, manifestSha256, static_cast<unsigned>(threads)); });
}

cache::Operation operation("emit", run);

} // namespace
