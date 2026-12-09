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
  cache::Sha256 fileHash;
  std::vector<cache::PageHash> hashes(limit / 4096);
  const uint64_t window = 4 << 20;
  for (uint64_t at = 0; at < limit; at += window) {
    if (cancel(index))
      cache::refuse("stopped");
    uint64_t end = std::min(limit, at + window);
    fileHash.update(data.sub(at, end - at));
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
  fileHash.update(found);
  file.written.sha256 = fileHash.hex();
  hao_add(static_cast<int64_t>(found.size));
}

// The libraries phase: every provider parsed and built in memory, and the family's own files planned.
void planFamily(Emission &e, unsigned threads) {
  Inputs &in = e.in;
  const cache::Family &family = *in.family;
  const cache::CacheFile &main = family.main();
  size_t originals = family.files.size(), providers = in.providers.size();
  hao_total(static_cast<int64_t>(providers));
  parallel(providers, threads, [&](size_t i, const Cancel &) {
    ProviderInput &input = in.providers[i];
    input.image = std::make_unique<cache::Provider>(input.plan->at("key").str(), input.raw, input.plan->at("path").str());
  });
  e.records = imageRecords(in);
  // Every subcache in final order: the family's own, then one for each provider.
  std::vector<SubcacheRow> subcaches;
  for (size_t i = 1; i < originals; i++) {
    char suffix[32];
    snprintf(suffix, sizeof suffix, ".%02zu", i);
    subcaches.push_back({suffix, family.files[i]->mappings[0].address});
  }
  for (auto &input : in.providers)
    subcaches.push_back({input.plan->at("new_subcache_suffix").str(), input.plan->at("placement").at("cache_header_address").u64()});
  e.subcachePlans.resize(originals);
  for (size_t i = 1; i < originals; i++)
    e.subcachePlans[i] = planSubcache(*family.files[i], static_cast<uint32_t>(i), e.records, family.images.size(), e.edits);
  e.mainPlan = planMain(in, e.records, subcaches, e.edits, threads, nullptr);
  e.edits.seal();
  Span templateHeader = main.bytes().sub(0, main.headerSize);
  e.providerFiles.resize(providers);
  parallel(providers, threads, [&](size_t i, const Cancel &) {
    e.providerFiles[i] = emitProvider(in.providers[i], templateHeader, e.records, main.name());
    hao_item(in.providers[i].plan->at("key").str().c_str());
    hao_add(1);
  });
  in.forgetProviders();
  e.files.resize(originals + providers);
  e.bytes = e.mainPlan.limit + e.mainPlan.signatureSize;
  e.files[0].name = main.name();
  for (size_t i = 1; i < originals; i++) {
    e.files[i].name = family.files[i]->name();
    e.bytes += family.files[i]->bytes().size;
  }
  for (size_t i = 0; i < providers; i++) {
    e.files[originals + i].name = e.providerFiles[i].name;
    e.bytes += e.providerFiles[i].bytes.size();
  }
}

const uint8_t NO_UUID[16] = {};

cache::WriteOptions writeOptions(unsigned hashThreads, const Cancel *cancel, size_t index,
                                 const cache::MappedFile *original = nullptr) {
  cache::WriteOptions o;
  o.threads = hashThreads;
  o.original = original;
  o.hashOnWrite = false; // readBack hashes each complete output on disk
  o.wrote = [](uint64_t n) { hao_add(static_cast<int64_t>(n)); };
  o.stopping = [cancel, index] { return cancel ? (*cancel)(index) : hao_stopping(); };
  return o;
}

// One subcache: an original with the final image lists in its padding, or a provider's file from our buffer.
void writeSubcache(Emission &e, size_t i, const std::string &path, const Cancel &cancel, size_t job) {
  const cache::Family &family = *e.in.family;
  size_t originals = family.files.size();
  if (i < originals) {
    const cache::CacheFile &source = *family.files[i];
    const SubcachePlan &plan = e.subcachePlans[i];
    cache::Content content(source.signatureOffset);
    content.source(0, source.bytes().sub(0, source.signatureOffset));
    content.overlay(88, Span(NO_UUID, 16));
    content.overlay(plan.listsOffset, plan.lists.span().sub(0, plan.listEnd - plan.listsOffset));
    content.edits(e.edits, static_cast<uint32_t>(i));
    content.seal();
    e.files[i].written = cache::writeSigned(path, content, plan.identifier, plan.textSize, writeOptions(1, &cancel, job, &source.file));
  } else {
    ProviderFile &provider = e.providerFiles[i - originals];
    cache::Content content(provider.limit);
    content.source(0, provider.bytes.span().sub(0, provider.limit));
    content.seal();
    e.files[i].written = cache::writeSigned(path, content, provider.identifier, provider.textSize, writeOptions(1, &cancel, job));
    provider.bytes = Bytes();
  }
  e.made.add(path);
}

// The main file: the source up to the cut, the extension, the rest moved up by the growth.
void writeMain(Emission &e, const std::string &path, unsigned threads) {
  const cache::CacheFile &main = e.in.family->main();
  uint64_t cutoff = e.mainPlan.cutoff;
  cache::Content content(e.mainPlan.limit);
  content.source(0, main.bytes().sub(0, cutoff));
  content.source(cutoff, e.mainPlan.extension.span());
  content.source(cutoff + e.mainPlan.growth, main.bytes().sub(cutoff, main.signatureOffset - cutoff));
  content.overlay(88, Span(NO_UUID, 16));
  content.edits(e.edits, 0);
  content.seal();
  e.files[0].written = cache::writeSigned(path, content, e.mainPlan.identifier, e.mainPlan.textSize, writeOptions(threads, nullptr, 0, &main.file));
  e.made.add(path);
}

// Writing: the subcaches side by side, then the main file, which names the others by the UUIDs they got.
void writeFamily(Emission &e, unsigned threads) {
  hao_total(static_cast<int64_t>(e.bytes));
  const std::string out = hao_out();
  parallel(e.files.size() - 1, threads, [&](size_t job, const Cancel &cancel) {
    hao_item(e.files[job + 1].name.c_str());
    writeSubcache(e, job + 1, out + "/" + e.files[job + 1].name, cancel, job);
  });
  for (size_t i = 1; i < e.files.size(); i++)
    e.mainPlan.setUuid(i - 1, e.files[i].written.uuid);
  hao_item(e.files[0].name.c_str());
  writeMain(e, out + "/" + e.files[0].name, threads);
}

// Every written file read back from disk, then the family as a whole, then the sources once more.
void checkFamily(Emission &e, unsigned threads) {
  size_t originals = e.in.family->files.size();
  hao_total(static_cast<int64_t>(e.bytes));
  const std::string out = hao_out();
  parallel(e.files.size(), threads, [&](size_t i, const Cancel &cancel) {
    const std::string path = out + "/" + e.files[i].name;
    if (i == 0) {
      readBack(e.files[i], path, e.mainPlan.identifier, e.mainPlan.textSize, cancel, i);
    } else if (i < originals) {
      readBack(e.files[i], path, e.subcachePlans[i].identifier, e.subcachePlans[i].textSize, cancel, i);
    } else {
      const ProviderFile &provider = e.providerFiles[i - originals];
      readBack(e.files[i], path, provider.identifier, provider.textSize, cancel, i);
      require(e.files[i].readBack->mappings.size() == provider.mappings, "written-mapping-count", [&] { return provider.name; });
    }
  });
  std::vector<std::unique_ptr<cache::CacheFile>> written;
  for (auto &file : e.files)
    written.push_back(std::move(file.readBack));
  e.checks = verifyFamily(written, e.records, e.in.plan);
  written.clear();
  e.in.unchanged();
}

// build-report.json, with its members in the order build-cache.py gives them.
json::Value reportDocument(const Emission &e) {
  const cache::Family &family = *e.in.family;
  size_t originals = family.files.size();
  json::Array outputReports, originalReports;
  {
    json::Object report;
    report.set("extension_used_end", e.mainPlan.extensionUsedEnd);
    report.set("signature", signatureReport(e.files[0]));
    report.set("file", e.files[0].name);
    report.set("size", e.files[0].written.size);
    report.set("sha256", e.files[0].written.sha256);
    originalReports.emplace_back(std::move(report));
  }
  for (size_t i = 1; i < originals; i++) {
    json::Object report;
    report.set("image_list_end", e.subcachePlans[i].listEnd);
    report.set("preserved_from", e.subcachePlans[i].preservedFrom);
    report.set("signature", signatureReport(e.files[i]));
    report.set("sha256", e.files[i].written.sha256);
    report.set("size", e.files[i].written.size);
    report.set("file", e.files[i].name);
    report.set("payload_bytes_preserved", family.files[i]->signatureOffset - e.subcachePlans[i].preservedFrom);
    originalReports.emplace_back(std::move(report));
  }
  for (size_t i = 0; i < e.providerFiles.size(); i++) {
    const json::Object &partial = e.providerFiles[i].report;
    const FileOut &file = e.files[originals + i];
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
  result.set("producer_plan_sha256", e.in.planSha256);
  result.set("images", static_cast<uint64_t>(e.records.size()));
  result.set("outputs", std::move(outputReports));
  result.set("complete_candidate", false);
  result.set("original_files", std::move(originalReports));
  result.set("family_checks", e.checks);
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
  json::Object manifest, plan;
  manifest.set("path", e.in.manifestPath);
  manifest.set("sha256", e.in.manifestSha256);
  plan.set("path", e.in.planPath);
  plan.set("sha256", e.in.planSha256);
  result.set("source_manifest", std::move(manifest));
  result.set("producer_plan", std::move(plan));
  return json::Value(std::move(result));
}

} // namespace

namespace emit {

void emitFamily(Emission &e, const std::string &planPath, const std::string &planSha256, const std::string &manifestPath,
                const std::string &manifestSha256, unsigned threads) {
  hao_phase("emit-read");
  readInputs(e.in, planPath, planSha256, manifestPath, manifestSha256, threads,
             {[](int64_t total) { hao_total(total); }, [](uint64_t n) { hao_add(static_cast<int64_t>(n)); }});
  hao_phase("emit-libraries");
  planFamily(e, threads);
  hao_phase("emit-write");
  writeFamily(e, threads);
  hao_phase("emit-check");
  checkFamily(e, threads);
}

} // namespace emit

namespace {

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
  return worker::guarded([&] {
    Emission e;
    worker::Outputs outputs;
    emitFamily(e, plan, planSha256, manifest, manifestSha256, static_cast<unsigned>(threads));
    for (auto &file : e.files)
      outputs.adopt(file.name, file.written.size, file.written.sha256);
    e.made.taken = true;
    outputs.add("build-report.json", json::dump(reportDocument(e), {true, false}) + "\n");
    outputs.add("image-records.json", json::dump(recordsDocument(e.records), {true, false}) + "\n");
    outputs.publish();
    hao_count("files", static_cast<int64_t>(e.files.size() + 2));
    hao_count("images", static_cast<int64_t>(e.records.size()));
    hao_count("libraries", static_cast<int64_t>(e.providerFiles.size()));
    int64_t reused = 0;
    for (const auto &file : e.files)
      reused += static_cast<int64_t>(file.written.reusedPages);
    hao_count("source-pages-reused", reused);
    return outputs.accept();
  });
}

cache::Operation operation("emit", run);

} // namespace
