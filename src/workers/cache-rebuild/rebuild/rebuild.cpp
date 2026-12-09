// Operation "rebuild": complete shared-cache rebuild in one worker invocation with zero Python processes.
// Orchestrates intake -> prepare (+ source audit) -> in-memory emit -> metadata (ObjC + Swift + witness) ->
// patch-tables -> global-objc -> single-write assemble -> swift-conformance -> loaders -> sidecars -> verify.
#include "../assemble/assemble.h"
#include "../core/operation.h"
#include "../core/slide.h"
#include "../emit/emit.h"
#include "../intake.h"
#include "../loaders/loaders.h"
#include "../metadata/conformance.h"
#include "../metadata/provider_objc.h"
#include "../patch/patch_tables.h"
#include "../prepare/prepare.h"
#include "../tables/global_objc.h"
#include "../worker.h"
#include "hao_worker.h"
#include <algorithm>
#include <array>
#include <cstring>
#include <filesystem>
#include <mach-o/dyld.h>
#include <map>
#include <set>

namespace rebuild {
namespace {

namespace fs = std::filesystem;
namespace json = cache::json;
using cache::Family;
using cache::Span;

constexpr char BASE[] = "dyld_shared_cache_x86_64";
const uint8_t kZero16[16] = {};

void require(bool ok, const char *reason, const std::string &detail = {}) {
  if (!ok)
    cache::refuse(reason, detail);
}

fs::path selfExecutable() {
  uint32_t n = 0;
  _NSGetExecutablePath(nullptr, &n);
  std::vector<char> buf(n);
  require(_NSGetExecutablePath(buf.data(), &n) == 0, "worker-path");
  return fs::canonical(buf.data());
}

template <class T> std::string packLE(const T &v) {
  std::string s(sizeof(T), '\0');
  std::memcpy(s.data(), &v, sizeof(T));
  return s;
}

void writeU64(std::string &buf, size_t off, uint64_t v) { std::memcpy(buf.data() + off, &v, 8); }
void writeU32(std::string &buf, size_t off, uint32_t v) { std::memcpy(buf.data() + off, &v, 4); }

struct RebuildReq {
  std::string os, system, app, data, selection, build, identity, identitySha, scratch;
  std::string swiftCatalog, swiftCatalogSha;
  std::string generator, generatorSha;
  std::string objcWriter, objcWriterSha;
  std::string confWriter, confWriterSha;
  metadata::SwiftHelpers swiftHelpers;
  int64_t threads = 4;

  bool read() {
    os = hao_req_string("os");
    system = hao_req_string("system");
    app = hao_req_string_or("app", "");
    data = hao_req_string_or("data", "");
    selection = hao_req_string("selection");
    build = hao_req_string("build");
    identity = hao_req_string_or("pristine-identity", "");
    identitySha = hao_req_string_or("pristine-sha256", "");
    scratch = hao_req_string_or("scratch", "");
    swiftCatalog = hao_req_string_or("swift-catalog", "");
    swiftCatalogSha = hao_req_string_or("swift-catalog-sha256", "");
    generator = hao_req_string("generator");
    generatorSha = hao_req_string("generator-sha256");
    objcWriter = hao_req_string("objc-writer");
    objcWriterSha = hao_req_string_or("objc-writer-sha256", "");
    confWriter = hao_req_string("swift-conformance-writer");
    confWriterSha = hao_req_string_or("swift-conformance-writer-sha256", "");
    swiftHelpers.tableWriterPath = hao_req_string_or("swift-table-writer", "");
    swiftHelpers.tableWriterSha256 = hao_req_string_or("swift-table-writer-sha256", "");
    swiftHelpers.relocatePath = hao_req_string_or("relocate", "");
    swiftHelpers.relocateSha256 = hao_req_string_or("relocate-sha256", "");
    swiftHelpers.runtimeObjPath = hao_req_string_or("runtime-o", "");
    swiftHelpers.runtimeObjSha256 = hao_req_string_or("runtime-o-sha256", "");
    swiftHelpers.witnessTemplatePath = hao_req_string_or("witness-template", "");
    swiftHelpers.witnessTemplateSha256 = hao_req_string_or("witness-template-sha256", "");
    swiftHelpers.disasmLibPath = hao_req_string_or("disasm-lib", "");
    swiftHelpers.disasmLibSha256 = hao_req_string_or("disasm-lib-sha256", "");
    threads = hao_req_int_or("threads", 4);
    return hao_req_check();
  }
};

struct GuardedDirs {
  fs::path out, scratch;
  bool kept = false;
  ~GuardedDirs() {
    std::error_code ec;
    if (!scratch.empty())
      fs::remove_all(scratch, ec);
    if (!kept && !out.empty())
      for (auto &e : fs::directory_iterator(out, ec))
        fs::remove_all(e.path(), ec);
  }
};

void writeOutputsToDir(const fs::path &dir, const std::map<std::string, std::string> &docs) {
  fs::create_directories(dir);
  for (const auto &[name, bytes] : docs) {
    fs::path p = dir / name;
    fs::create_directories(p.parent_path());
    worker::writeNew(p.string(), bytes);
  }
}

cache::WriteOptions signOpts(unsigned threads, const cache::MappedFile *original = nullptr, bool trackBytes = true) {
  cache::WriteOptions o;
  o.threads = threads;
  o.hashOnWrite = false; // independent readback hashes the finished output
  o.original = original;
  o.stopping = [] { return hao_stopping(); };
  if (trackBytes)
    o.wrote = [](uint64_t n) { hao_add(int64_t(n)); };
  return o;
}

int run() {
  RebuildReq req;
  if (!req.read())
    return HAO_EXIT_STOP;
  if (req.threads < 1 || req.threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range", nullptr);
  if (req.identity.empty() != req.identitySha.empty())
    return hao_stop("bad-request", "field", "pristine-identity", "problem", "missing-pair", nullptr);
  const unsigned threads = unsigned(req.threads);

  std::vector<hao_phase_t> phases = {
      {"read-cache", "bytes", HAO_UNKNOWN, 2},        {"prepare", "files", HAO_UNKNOWN, 7},
      {"metadata", "items", HAO_UNKNOWN, 7},          {"patch-tables", "tables", HAO_UNKNOWN, 3},
      {"tables", "tables", HAO_UNKNOWN, 18},          {"assemble", "bytes", HAO_UNKNOWN, 6},
      {"swift-conformance", "images", HAO_UNKNOWN, 13}, {"program-inputs", "programs", HAO_UNKNOWN, 2},
      {"cached-loaders", "bytes", HAO_UNKNOWN, 7},    {"programs", "programs", HAO_UNKNOWN, 31},
      {"write-family", "bytes", HAO_UNKNOWN, 2},      {"sidecars", "images", HAO_UNKNOWN, 1},
      {"verify", "bytes", HAO_UNKNOWN, 1},
  };
  hao_plan(phases.data(), phases.size());

  return worker::guarded([&]() -> int {
    fs::path out = fs::canonical(hao_out());
    require(fs::is_empty(out), "output-not-empty", out.string());
    fs::path scratch = req.scratch.empty() ? (out / ".rebuild") : (fs::path(req.scratch) / ".rebuild-work");
    require(!fs::exists(scratch), "scratch-not-empty", scratch.string());
    fs::create_directories(scratch);
    scratch = fs::canonical(scratch);
    GuardedDirs guard{out, scratch, false};

    // 1. Intake (read-cache): validates OS/System views and hashes source files once into RunInputs.
    fs::path intakeDir = scratch / "intake";
    std::string intakePinsJson;
    {
      worker::Step step("read-cache");
      hao_phase("read-cache");
      intake::Request ir;
      ir.system = req.system;
      ir.os = req.os;
      ir.selection = req.selection;
      ir.executable = selfExecutable();
      ir.identity = req.identity;
      ir.build = req.build;
      ir.identitySha = req.identitySha;
      ir.threads = threads;
      std::map<std::string, std::string> docs;
      try {
        docs = intake::readInputs(ir);
      } catch (const intake::Stop &e) {
        cache::refuse(e.reason, e.path.string());
      }
      writeOutputsToDir(intakeDir, docs);
      json::Object pins;
      for (const auto &[name, bytes] : docs) {
        json::Object rec;
        rec.set("path", (intakeDir / name).string());
        rec.set("size", bytes.size());
        rec.set("sha256", cache::Sha256::hexOf(Span(bytes)));
        pins.set(name, std::move(rec));
      }
      intakePinsJson = json::dump(json::Value(std::move(pins)));
    }

    // State carried into the loaders phase after intermediate front-half buffers are freed.
    std::unique_ptr<Family> source;
    json::Value layoutDoc;
    uint32_t finalImages = 0, finalSubcaches = 0;
    uint64_t guestProvOff = 0, guestRegOff = 0, guestRegSz = 0;
    fs::path confDir = scratch / "conformance";

    {
      // 2. Prepare (+ source audit in parallel, skipping 313 MB JSON baseline dumps).
      hao_phase("prepare");
      fs::path prepDir = scratch / "prepare";
      fs::create_directory(prepDir);
      prepare::Preparation prep;
      {
        worker::Step step("prepare");
        prepare::Request pr;
        pr.intake = intakeDir.string();
        pr.build = req.build;
        pr.pins = intakePinsJson;
        pr.baselines = true;
        pr.writeBaselines = false;
        pr.threads = threads;
        worker::Outputs prepOut(prepDir.string());
        prepare::prepareProducer(prep, pr, prepOut);
        prepOut.publish();
        prepOut.keep();
      }
      source = std::move(prep.family);
      uint64_t atlasSize = 0;
      for (const auto &row : prep.capture.at("files").list()) {
        const std::string &p = row.at("path").str();
        if (p.size() >= 6 && p.compare(p.size() - 6, 6, ".atlas") == 0)
          atlasSize = row.at("size").u64();
      }
      require(atlasSize > 0, "source-atlas-missing");

      // 3. In-memory emit planning: never writes 6.0 GB of structural .01..06 to disk!
      emit::Emission e;
      fs::path provDir = scratch / "providers";
      fs::create_directory(provDir);
      {
        worker::Step step("emit-plan");
        e.in.plan = prep.planDoc;
        e.in.family = std::make_unique<Family>(
            source->main().file.path,
            cache::Contract{uint32_t(source->images.size()), uint32_t(source->files.size() - 1)});
        const auto &planProvs = e.in.plan.at("providers").list();
        e.in.providers.resize(prep.providers.size());
        for (size_t i = 0; i < prep.providers.size(); ++i) {
          e.in.providers[i].plan = &planProvs[i];
          e.in.providers[i].raw = prep.providers[i].image->data;
          e.in.providers[i].image = std::make_unique<cache::Provider>(
              prep.providers[i].key, e.in.providers[i].raw, prep.providers[i].image->canonical);
        }
        e.records = emit::imageRecords(e.in);
        size_t origCount = source->files.size();
        std::vector<emit::SubcacheRow> subRows;
        for (size_t i = 1; i < origCount; ++i) {
          char suf[16];
          std::snprintf(suf, sizeof suf, ".%02zu", i);
          subRows.push_back({suf, source->files[i]->mappings[0].address});
        }
        for (const auto &pi : e.in.providers)
          subRows.push_back({pi.plan->at("new_subcache_suffix").str(),
                             pi.plan->at("placement").at("cache_header_address").u64()});
        e.subcachePlans.resize(origCount);
        for (size_t i = 1; i < origCount; ++i)
          e.subcachePlans[i] =
              emit::planSubcache(*source->files[i], uint32_t(i), e.records, source->images.size(), e.edits);
        e.mainPlan = emit::planMain(e.in, e.records, subRows, e.edits, threads, nullptr);
        e.edits.seal();

        Span tmplHdr = source->main().bytes().sub(0, source->main().headerSize);
        e.providerFiles.resize(e.in.providers.size());
        emit::parallel(e.in.providers.size(), threads, [&](size_t i, const emit::Cancel &) {
          e.providerFiles[i] = emit::emitProvider(e.in.providers[i], tmplHdr, e.records, BASE);
          cache::Content c(e.providerFiles[i].limit);
          c.source(0, e.providerFiles[i].bytes.span().sub(0, e.providerFiles[i].limit));
          c.seal();
          cache::writeSigned((provDir / e.providerFiles[i].name).string(), c, e.providerFiles[i].identifier,
                             e.providerFiles[i].textSize, signOpts(1, nullptr, false));
          e.providerFiles[i].bytes = emit::Bytes(); // free buffer immediately
        });
      }

      // Construct virtual structural Family in memory: source main + source .01..06 + emitted .07..32.
      std::vector<std::unique_ptr<cache::CacheFile>> candFiles;
      candFiles.reserve(source->files.size() + e.providerFiles.size());
      for (const auto &f : source->files)
        candFiles.push_back(std::make_unique<cache::CacheFile>(f->file.path));
      for (const auto &pf : e.providerFiles)
        candFiles.push_back(std::make_unique<cache::CacheFile>((provDir / pf.name).string()));
      std::vector<cache::ImageEntry> candImages;
      candImages.reserve(e.records.size());
      for (const auto &r : e.records)
        candImages.push_back({r.path, r.address});
      Family candidate(std::move(candFiles), std::move(candImages));
      finalImages = uint32_t(candidate.images.size());
      finalSubcaches = uint32_t(candidate.files.size()); // includes .33

      // 4. Metadata (ObjC provider inventory + layout + name pools + Swift catalog/tables/witness runtime).
      hao_phase("metadata");
      std::vector<const cache::Provider *> provPtrs;
      std::vector<std::pair<std::string, const cache::Image *>> provImages;
      provPtrs.reserve(prep.providers.size());
      provImages.reserve(prep.providers.size());
      for (const auto &pr : prep.providers) {
        provPtrs.push_back(pr.image.get());
        provImages.emplace_back(pr.image->canonical, &pr.image->image);
      }
      metadata::MetadataResult metaRes;
      {
        worker::Step step("metadata");
        metaRes = metadata::prepareMetadata(*source, candidate, prep.planDoc, prep.transfer, provPtrs, atlasSize,
                                            req.swiftCatalog, req.swiftCatalogSha, req.swiftHelpers,
                                            (scratch / "metadata").string(), false);
      }
      layoutDoc = metaRes.layoutDoc;
      if (metaRes.swift) {
        guestProvOff = metaRes.swift->guestProviderOffset;
        guestRegOff = metaRes.swift->guestRegionOffset;
        guestRegSz = metaRes.swift->guestRegionSize;
      }

      // 5. Patch tables + path trie.
      hao_phase("patch-tables");
      patch::PatchResult patchRes;
      {
        worker::Step step("patch-tables");
        patchRes = patch::buildPatchTables(*source, candidate, prep.planDoc, metaRes.layout, provImages);
      }

      // Free preparation and emit input buffers before global-objc to keep peak memory well below 1.5 GB.
      const size_t addCount = prep.planDoc.at("path_trie").at("additions").list().size();
      const uint64_t newImages = prep.planDoc.at("base_layout").at("images_file_offset").u64();
      const uint64_t newText = prep.planDoc.at("base_layout").at("image_text_file_offset").u64();
      const uint64_t extEnd = prep.planDoc.at("main_updates").at("extension_end").u64();
      provPtrs.clear();
      provImages.clear();
      e.in = emit::Inputs{};
      prep = prepare::Preparation{};

      // 6. Global ObjC tables + bootstrap headers + Swift owner-index remaps + root edits.
      hao_phase("tables");
      tables::GlobalObjCResult globalRes;
      {
        worker::Step step("tables");
        globalRes = tables::buildGlobalObjC(*source, candidate, metaRes.tablesInput, metaRes.layout, req.objcWriter,
                                            req.objcWriterSha, (scratch / "global").string(), false);
        tables::checkDisjointFromProvider(globalRes, metaRes.providerBlobs, metaRes.providerByteEdits,
                                          metaRes.providerPointerEdits);
        metaRes.tablesInput = {};
      }

      // 7. Single-write assemble: write .01..32 ONCE directly into out/, and .33 + main into scratch/assembled/.
      hao_phase("assemble");
      fs::path asmDir = scratch / "assembled";
      fs::create_directory(asmDir);
      {
        worker::Step step("assemble");
        // Verify final path trie covers all source aliases + candidate images.
        auto expectedAliases = cache::readPathTrie(source->pathTrie(), uint32_t(source->images.size()));
        for (uint32_t i = 0; i < candidate.images.size(); ++i) {
          auto it = expectedAliases.find(candidate.images[i].path);
          require(it == expectedAliases.end() || it->second == i, "structural-alias-collides");
          expectedAliases[candidate.images[i].path] = i;
        }
        require(cache::readPathTrie(Span(patchRes.pathTrie), finalImages) == expectedAliases, "final-path-trie-differs");

        // Combine all blobs, byte edits, pointer edits, and new pointer fields directly in memory.
        std::vector<assemble::Blob> allBlobs;
        auto moveBlobs = [&](std::vector<assemble::Blob> &v) {
          for (auto &b : v)
            allBlobs.push_back(std::move(b));
        };
        moveBlobs(globalRes.blobs);
        moveBlobs(metaRes.namePoolBlobs);
        moveBlobs(metaRes.providerBlobs);
        if (metaRes.swift)
          moveBlobs(metaRes.swift->blobs);
        allBlobs.push_back({"patch_table", metaRes.layout.slots.at("patch_table").address, std::move(patchRes.patchTable)});
        allBlobs.push_back({"path_trie", metaRes.layout.slots.at("path_trie").address, std::move(patchRes.pathTrie)});

        std::vector<assemble::ByteEdit> allByteEdits;
        auto moveBytes = [&](std::vector<assemble::ByteEdit> &v) {
          for (auto &b : v)
            allByteEdits.push_back(std::move(b));
        };
        moveBytes(globalRes.byteEdits);
        moveBytes(metaRes.providerByteEdits);
        if (metaRes.swift)
          moveBytes(metaRes.swift->byteEdits);

        std::vector<assemble::PointerEdit> allPtrEdits;
        auto movePtrs = [&](std::vector<assemble::PointerEdit> &v) {
          for (auto &p : v)
            allPtrEdits.push_back(std::move(p));
        };
        movePtrs(metaRes.providerPointerEdits);
        if (metaRes.swift)
          movePtrs(metaRes.swift->pointerEdits);
        movePtrs(patchRes.pointerEdits);

        std::vector<assemble::NewPointer> allNewPtrs = std::move(metaRes.providerNewPointers);
        if (metaRes.swift)
          allNewPtrs.insert(allNewPtrs.end(), metaRes.swift->newPointerFields.begin(),
                            metaRes.swift->newPointerFields.end());

        auto slides = cache::familySlides(candidate);
        auto pagePlans = assemble::planPointerPages(candidate, slides, allPtrEdits);
        for (const auto &pp : pagePlans)
          for (const auto &w : pp.writes)
            allByteEdits.push_back(w);
        auto checked = assemble::checkByteEdits(candidate, std::move(allByteEdits));

        // Group assemble byte edits + slide-start edits by file index (0..32).
        std::map<size_t, std::vector<std::pair<uint64_t, std::string>>> fileOverlays;
        for (const auto &ed : checked) {
          auto loc = candidate.locate(ed.address, ed.before.size());
          fileOverlays[loc.file].emplace_back(loc.offset, ed.after);
        }
        for (const auto &pp : pagePlans) {
          if (pp.oldStart == pp.newStart)
            continue;
          uint64_t infoOff = candidate.files[pp.file]->slides[pp.mapping].offset;
          uint64_t at = infoOff + 40 + 2ull * pp.page;
          require(candidate.files[pp.file]->bytes().u16(at) == pp.oldStart, "slide-start-source-drift");
          fileOverlays[pp.file].emplace_back(at, packLE<uint16_t>(pp.newStart));
        }

        // Compute exact byte total across .33 + .01..32 + main before writing.
        uint64_t metaLimit =
            cache::add(metaRes.layout.mappings[2].fileOffset, metaRes.layout.mappings[2].size);
        uint64_t writeTotal = metaLimit + cache::signatureGeometry(metaLimit, e.mainPlan.identifier).size +
                              e.mainPlan.limit + e.mainPlan.signatureSize;
        for (size_t i = 1; i < candidate.files.size(); ++i)
          writeTotal += candidate.files[i]->bytes().size;
        hao_total(int64_t(writeTotal));

        // Write .33 metadata subcache into scratch/assembled/.
        std::string metaName = std::string(BASE) + metaRes.layout.subcacheSuffix;
        cache::Written metaWritten = assemble::writeMetadataSubcache(
            (asmDir / metaName).string(), candidate, metaRes.layout, allBlobs, allNewPtrs, threads, &e.records);

        // Write .01..32 ONCE straight into out/ (parallel across files; .01..06 reuse verified source page hashes!).
        size_t origCount = source->files.size();
        std::vector<std::array<uint8_t, 16>> subUuids(candidate.files.size());

        emit::parallel(candidate.files.size() - 1, threads, [&](size_t job, const emit::Cancel &) {
          size_t i = job + 1;
          const auto &cf = *candidate.files[i];
          fs::path dst = out / cf.name();
          auto oit = fileOverlays.find(i);
          if (i < origCount) {
            // Original subcache (.01..06): combine emit's image-list prefix + emit's edits + assemble's overlays!
            const auto &subPlan = e.subcachePlans[i];
            cache::Content content(cf.signatureOffset);
            content.source(0, cf.bytes().sub(0, cf.signatureOffset));
            content.overlay(88, Span(kZero16, 16));
            content.overlay(subPlan.listsOffset, subPlan.lists.span().sub(0, subPlan.listEnd - subPlan.listsOffset));
            content.edits(e.edits, uint32_t(i));
            if (oit != fileOverlays.end())
              for (const auto &[off, bytes] : oit->second)
                content.overlay(off, Span(bytes));
            content.seal();
            auto w = cache::writeSigned(dst.string(), content, subPlan.identifier, subPlan.textSize,
                                        signOpts(1, &source->files[i]->file));
            subUuids[i] = w.uuid;
          } else if (oit != fileOverlays.end()) {
            // Changed provider subcache (.07..32): rewrite once directly into out/.
            cache::Content content(cf.signatureOffset);
            content.source(0, cf.bytes().sub(0, cf.signatureOffset));
            content.overlay(88, Span(kZero16, 16));
            for (const auto &[off, bytes] : oit->second)
              content.overlay(off, Span(bytes));
            content.seal();
            auto id = cache::inspectSignature(cf.bytes(), false).identifier;
            auto w = cache::writeSigned(dst.string(), content, id, cf.mappings[0].size, signOpts(1));
            subUuids[i] = w.uuid;
          } else {
            // Unchanged provider subcache: APFS-clone straight into out/.
            worker::cloneFile(cf.file.path, dst.string());
            std::memcpy(subUuids[i].data(), cf.bytes().at(88, 16), 16);
            hao_add(int64_t(cf.bytes().size));
          }
          // APFS-clone into scratch/assembled/ (0 bytes copied) for readback + conformance.
          worker::cloneFile(dst.string(), (asmDir / cf.name()).string());
        });

        // Write main into scratch/assembled/ combining emit's MainPlan + assemble's header/extension/data overlays.
        // e.mainPlan.extension already holds emit's exact bytes (including any TPRO rows and initial added paths),
        // so overlaying entry 33 and the shifted added paths reproduces emit + assemble byte-for-byte.
        Span srcMain = source->main().bytes();
        uint64_t cutoff = e.mainPlan.cutoff, growth = e.mainPlan.growth;
        uint64_t suboff = e.mainPlan.subcacheTable;
        uint32_t oldSubCount = uint32_t(candidate.files.size() - 1); // 32
        uint32_t newSubCount = finalSubcaches;                       // 33
        for (size_t i = 1; i < candidate.files.size(); ++i)
          e.mainPlan.setUuid(i - 1, subUuids[i]);
        // Append the 33rd subcache entry (.33) and shift the added paths forward by 56 bytes in extension.
        uint64_t newEntryRel = suboff + oldSubCount * 56ull - cutoff;
        e.mainPlan.extension.zero(newEntryRel, 56);
        e.mainPlan.extension.put(newEntryRel, Span(metaWritten.uuid.data(), 16));
        e.mainPlan.extension.u64(newEntryRel + 16, metaRes.layout.mappings[0].address - source->base);
        e.mainPlan.extension.put(newEntryRel + 24, Span(metaRes.layout.subcacheSuffix));

        size_t origImgs = candidate.images.size() - addCount;
        uint64_t cursor = suboff + newSubCount * 56ull;
        for (size_t k = 0; k < addCount; ++k) {
          const std::string &path = candidate.images[origImgs + k].path;
          require(cursor + path.size() + 1 <= extEnd, "expanded-subcache-path-overflow");
          e.mainPlan.extension.put(cursor - cutoff, Span(path));
          e.mainPlan.extension.u8(cursor - cutoff + path.size(), 0);
          e.mainPlan.extension.u32(newImages + (origImgs + k) * 32 - cutoff + 24, cursor);
          e.mainPlan.extension.u32(newText + (origImgs + k) * 32 - cutoff + 28, cursor);
          cursor += path.size() + 1;
        }

        // Copy emit's main edits except header 392/396 (overridden cleanly to suboff, 33).
        cache::EditSet mainEmitEdits;
        for (const auto *ed = e.edits.begin(0); ed != e.edits.end(0); ++ed)
          if (ed->offset != 392 && ed->offset != 396)
            mainEmitEdits.add(*ed);
        mainEmitEdits.seal();

        uint64_t patchBlobSize = allBlobs[allBlobs.size() - 2].data.size();
        uint64_t trieBlobSize = allBlobs[allBlobs.size() - 1].data.size();
        std::string hdrPatch(16, '\0'), hdrTrie(16, '\0'), hdrSub(8, '\0');
        writeU64(hdrPatch, 0, metaRes.layout.slots.at("patch_table").address);
        writeU64(hdrPatch, 8, patchBlobSize);
        writeU64(hdrTrie, 0, metaRes.layout.slots.at("path_trie").address);
        writeU64(hdrTrie, 8, trieBlobSize);
        writeU32(hdrSub, 0, uint32_t(suboff));
        writeU32(hdrSub, 4, newSubCount);

        cache::Content mainContent(e.mainPlan.limit);
        mainContent.source(0, srcMain.sub(0, cutoff));
        mainContent.source(cutoff, e.mainPlan.extension.span());
        mainContent.source(cutoff + growth, srcMain.sub(cutoff, source->main().signatureOffset - cutoff));
        mainContent.overlay(88, Span(kZero16, 16));
        mainContent.overlay(152, Span(hdrPatch));
        mainContent.overlay(264, Span(hdrTrie));
        mainContent.overlay(392, Span(hdrSub));
        mainContent.edits(mainEmitEdits, 0);
        if (auto oit = fileOverlays.find(0); oit != fileOverlays.end())
          for (const auto &[off, bytes] : oit->second)
            mainContent.overlay(off >= cutoff ? (off + growth) : off, Span(bytes));
        mainContent.seal();
        cache::writeSigned((asmDir / BASE).string(), mainContent, e.mainPlan.identifier, e.mainPlan.textSize,
                           signOpts(threads, &source->main().file));

        // Independent readback check on the assembled family (blobs + all 873 small method lists).
        Family assembled((asmDir / BASE).string(), cache::Contract{finalImages, finalSubcaches});
        require(assembled.images.size() == candidate.images.size(), "assembled-image-count");
        for (size_t i = 0; i < candidate.images.size(); ++i)
          require(assembled.images[i].path == candidate.images[i].path &&
                      assembled.images[i].address == candidate.images[i].address,
                  "assembled-image-graph-changed");
        std::vector<uint64_t> sortedPtrs;
        sortedPtrs.reserve(allNewPtrs.size());
        for (const auto &f : allNewPtrs)
          sortedPtrs.push_back(f.address);
        std::sort(sortedPtrs.begin(), sortedPtrs.end());
        for (const auto &b : allBlobs) {
          Span actual = assembled.read(b.address, b.data.size());
          if (b.reservation == "new_protocol" || b.reservation == "swift_metadata" ||
              b.reservation == "swift_runtime_data") {
            std::string copy(reinterpret_cast<const char *>(actual.data), actual.size);
            auto lo = std::lower_bound(sortedPtrs.begin(), sortedPtrs.end(), b.address);
            for (; lo != sortedPtrs.end() && *lo + 8 <= b.address + b.data.size(); ++lo) {
              size_t rel = size_t(*lo - b.address);
              uint64_t srcWord = 0;
              std::memcpy(&srcWord, b.data.data() + rel, 8);
              require(srcWord == 0, "new-protocol-pointer-source-not-zero");
              std::memset(copy.data() + rel, 0, 8);
            }
            require(copy == b.data, "assembled-metadata-blob-differs", b.reservation);
          } else {
            require(actual.equals(Span(b.data)), "assembled-metadata-blob-differs", b.reservation);
          }
        }
        for (const auto &[addr, before] : metaRes.smallMethodLists)
          assemble::checkSmallMethodTypes(assembled, metaRes.layout.selectorBase, addr, Span(before));
      }
      // Free providers/metadata/global/patch scratch dirs before conformance + loaders!
      fs::remove_all(provDir);
      fs::remove_all(scratch / "metadata");
      fs::remove_all(scratch / "global");
    } // <-- ALL front-half RAM (prep, emit, candidate, metadata, global, patch, assemble) is FREED here!

    // 8. Swift conformance regeneration (writes only the files that change — just main on 26B131!).
    {
      worker::Step step("swift-conformance");
      hao_phase("swift-conformance");
      hao_total(int64_t(finalImages));
      fs::path asmDir = scratch / "assembled", confTables = scratch / "conf-tables";
      fs::create_directory(confTables);
      fs::create_directory(confDir);
      {
        Family assembled((asmDir / BASE).string(), cache::Contract{finalImages, finalSubcaches});
        auto confRes =
            conformance::rebuild(assembled, req.confWriter, req.confWriterSha, confTables.string(), threads);
        std::map<size_t, std::vector<std::pair<uint64_t, Span>>> byFile;
        for (const auto &o : confRes.overlays)
          byFile[o.file].emplace_back(o.offset, Span(o.bytes));
        std::map<size_t, std::array<uint8_t, 16>> uuids;
        for (size_t i = 1; i < assembled.files.size(); ++i) {
          const auto &cf = *assembled.files[i];
          fs::path dst = confDir / cf.name();
          if (byFile.count(i)) {
            cache::Content c(cf.signatureOffset);
            c.source(0, cf.bytes().sub(0, cf.signatureOffset));
            c.overlay(88, Span(kZero16, 16));
            for (const auto &[off, bytes] : byFile[i])
              c.overlay(off, bytes);
            c.seal();
            auto id = cache::inspectSignature(cf.bytes(), false).identifier;
            auto w = cache::writeSigned(dst.string(), c, id, cf.mappings[0].size, signOpts(threads, nullptr, false));
            uuids[i] = w.uuid;
            if (i + 1 < assembled.files.size()) {
              // Rare: if a conformance table lived in .01..32, update out/ too.
              fs::remove(out / cf.name());
              worker::cloneFile(dst.string(), (out / cf.name()).string());
            }
          } else {
            worker::cloneFile(cf.file.path, dst.string());
          }
        }
        auto mainOvs = byFile[0];
        uint32_t suboff = assembled.main().bytes().u32(392);
        for (const auto &[idx, id] : uuids)
          mainOvs.emplace_back(suboff + 56ull * (idx - 1), Span(id.data(), 16));
        const auto &mSrc = assembled.main();
        cache::Content mc(mSrc.signatureOffset);
        mc.source(0, mSrc.bytes().sub(0, mSrc.signatureOffset));
        mc.overlay(88, Span(kZero16, 16));
        for (const auto &[off, bytes] : mainOvs)
          mc.overlay(off, bytes);
        mc.seal();
        auto mId = cache::inspectSignature(mSrc.bytes(), false).identifier;
        cache::writeSigned((confDir / BASE).string(), mc, mId, mSrc.mappings[0].size, signOpts(threads, nullptr, false));

        // Verify readback of all 3 conformance tables.
        Family checked((confDir / BASE).string(), cache::Contract{finalImages, finalSubcaches});
        for (const auto &t : confRes.tables)
          require(cache::Sha256::hexOf(checked.read(t.address, t.bytes)) == t.sha256,
                  "conformance-readback-differs", t.kind);
      }
      fs::remove_all(asmDir);
      fs::remove_all(confTables);
    }

    // 9. Loaders + sidecars + independent verification directly into out/ (.01..32 already in out/!).
    {
      loaders::DirectRequest dr;
      dr.family = (confDir / BASE).string();
      dr.generator = req.generator;
      dr.generatorSha = req.generatorSha;
      dr.selection = req.selection;
      dr.provenance = (intakeDir / "run-provenance.json").string();
      dr.build = req.build;
      dr.capture = (intakeDir / "capture-manifest.json").string();
      dr.images = finalImages;
      dr.subcaches = finalSubcaches;
      dr.threads = threads;
      dr.views["system"] = req.system;
      dr.views["os"] = req.os;
      if (!req.app.empty())
        dr.views["app"] = req.app;
      if (!req.data.empty())
        dr.views["data"] = req.data;
      dr.guestProviderOffset = guestProvOff;
      dr.guestRegionOffset = guestRegOff;
      dr.guestRegionSize = guestRegSz;
      dr.keepExistingSubcaches = true;
      dr.runVerify = false;
      dr.scratchDir = (scratch / "loaders").string();
      loaders::runDirect(dr, *source, layoutDoc);
    }

    source->unchanged();
    fs::remove_all(scratch);
    guard.scratch.clear();
    {
      worker::Step step("verify");
      hao_phase("verify");
      try {
        intake::inspectFamily(out, threads, true);
      } catch (const intake::Stop &e) {
        cache::refuse(e.reason, e.path.string());
      }
    }
    guard.kept = true;
    return hao_done();
  });
}

cache::Operation operation("rebuild", run);

} // namespace
} // namespace rebuild
