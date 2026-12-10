// The emit phase: the structural family. Every original cache file gets the final image lists, every provider
// becomes a subcache of its own, and the main file grows by the extension that holds the lists and the subcache
// table. Each output file is described and written once; nothing of the source family is copied into memory.
//
// The rules are those of tools/build-cache.py (stage "family"), dyld_rebuild/emit_cache.py and relayout.py.
#pragma once
#include "../core/edits.h"
#include "../core/family.h"
#include "../core/json.h"
#include "../core/provider.h"
#include "../core/sign.h"
#include <array>
#include <atomic>
#include <functional>
#include "../core/writer.h"
#include <memory>
#include <mutex>
#include <string>
#include <vector>

namespace emit {

using cache::Span;
namespace json = cache::json;

// ---- Small tools ---------------------------------------------------------------------------------------------

// Bytes of our own that never grow: a write outside them is refused ("emit-write-outside-file"), and so is a
// value that does not fit its field ("plan-value-range").
class Bytes {
  std::vector<uint8_t> b;

public:
  explicit Bytes(uint64_t size = 0) : b(size) {}
  uint64_t size() const { return b.size(); }
  uint8_t *at(uint64_t offset, uint64_t length);
  void put(uint64_t offset, Span bytes);
  void zero(uint64_t offset, uint64_t length);
  void u8(uint64_t offset, uint64_t value);
  void u32(uint64_t offset, uint64_t value);
  void u64(uint64_t offset, uint64_t value) { std::memcpy(at(offset, 8), &value, 8); }
  Span span() const { return {b.data(), b.size()}; }
};

// A value of the plan as a field of WIDTH bytes.
uint64_t field(const json::Value &value, unsigned width);
// a + b where b may be negative; refuses "plan-value-range" outside 0..2^64-1.
uint64_t slid(uint64_t value, int64_t slide);

// Runs each(i) for i below COUNT on up to THREADS threads. When one fails, the ones before it still finish and
// the first failure in index order is thrown, so a refusal does not depend on the thread count. The Cancel a
// task gets is true for its index once it should give up: an earlier task failed, or the app stopped.
struct Cancel {
  std::atomic<size_t> failed{SIZE_MAX};
  bool operator()(size_t index) const;
};
void parallel(size_t count, unsigned threads, const std::function<void(size_t, const Cancel &)> &each);

// The SHA-256 of every 4 KiB page of BYTES (whole pages), each page alone. STEP is called with the bytes done.
std::vector<cache::PageHash> pageHashes(Span bytes, unsigned threads, const std::function<void(uint64_t)> &step);

// ---- Inputs --------------------------------------------------------------------------------------------------

struct ProviderInput {
  const json::Value *plan = nullptr; // its entry in plan["providers"]
  std::unique_ptr<cache::MappedFile> file;
  Span raw; // the pinned x86_64 slice
  std::unique_ptr<cache::Provider> image;
};

struct Inputs {
  std::string planPath, planSha256, manifestPath, manifestSha256; // paths as the system resolves them
  json::Value plan, manifest;
  std::unique_ptr<cache::Family> family;
  std::vector<ProviderInput> providers;
  // Checks that no source file changed since it was opened.
  void unchanged() const;
  // Drops what only the making of the provider files needs: most of the plan, and the parsed libraries.
  void forgetProviders();
};

struct Progress {
  std::function<void(int64_t)> total; // once
  std::function<void(uint64_t)> add;
};

// Reads and checks the plan, the source manifest and every pinned input (each file is hashed once), and opens
// the family and the provider files.
void readInputs(Inputs &in, const std::string &plan, const std::string &planSha256, const std::string &manifest,
                const std::string &manifestSha256, unsigned threads, const Progress &progress);

// ---- Image records -------------------------------------------------------------------------------------------

struct Record {
  std::string path;
  uint64_t address, mtime, inode;
  std::array<uint8_t, 16> uuid;
  uint64_t textSize;
  uint32_t word; // the last word of the image row: 0 in 552-byte headers, used by 568-byte ones
};

// The final image list: the family's rows, each provider replacing its row or added at the end.
std::vector<Record> imageRecords(const Inputs &in);
json::Value recordsDocument(const std::vector<Record> &records);

// Both image arrays and the paths, at offsets of OUT minus BASE. Returns the end of the paths. With COMPACT a
// path that ends another is stored once (the original subcaches have little room).
uint64_t writeImageLists(Bytes &out, uint64_t base, const std::vector<Record> &records, uint64_t images, uint64_t text,
                         uint64_t strings, uint64_t limit, uint64_t fileSize, bool compact);

// ---- Providers -----------------------------------------------------------------------------------------------

// What became of a provider's Mach-O when it was moved into its cache file.
struct MachoReport {
  struct Interposed {
    std::string section;
    uint64_t address, size;
  };
  struct Repaired {
    uint64_t symbol, before, after, value; // a symbol whose section ordinal was set by its address
  };
  std::vector<uint32_t> removed; // commands left out
  uint64_t relocatedSymbols = 0, commands = 0, commandBytes = 0;
  std::vector<Interposed> interposed; // interpose sections applied as cache patches
  std::vector<Repaired> repaired;
};
json::Object machoDocument(const MachoReport &report);

struct ProviderFile {
  std::string name;
  Bytes bytes;        // the file up to its signature
  uint64_t limit = 0; // the signature's offset
  uint64_t textSize = 0;
  std::string identifier;
  size_t mappings = 0;
  json::Object report; // key, image_header, pointer_count, image_list_end, macho
};
ProviderFile emitProvider(const ProviderInput &input, Span templateHeader, const std::vector<Record> &records,
                          const std::string &mainName);

// ---- The family's own files ----------------------------------------------------------------------------------

// An original subcache with the final image lists in the padding before its first image.
struct SubcachePlan {
  uint64_t listsOffset = 0;
  Bytes lists; // the two arrays and the paths, at listsOffset
  uint64_t listEnd = 0, preservedFrom = 0, textSize = 0;
  std::string identifier;
};
SubcachePlan planSubcache(const cache::CacheFile &source, uint32_t file, const std::vector<Record> &records,
                          size_t originalCount, cache::EditSet &edits);

struct SubcacheRow {
  std::string suffix;
  uint64_t address;
};

// The main file with its TEXT grown by the extension.
struct MainPlan {
  uint64_t cutoff = 0, growth = 0, limit = 0, signatureSize = 0, textSize = 0, extensionUsedEnd = 0;
  uint64_t subcacheTable = 0;
  Bytes extension;
  std::string identifier;
  void setUuid(size_t subcache, const std::array<uint8_t, 16> &uuid) {
    extension.put(subcacheTable - cutoff + subcache * 56, Span(uuid.data(), 16));
  }
};
// Checks the source main file (its signature must be the one our signer makes), moves every file offset behind
// the cut, and lays out the extension. SUBCACHES are all of them in final order; their UUIDs are set later.
MainPlan planMain(const Inputs &in, const std::vector<Record> &records, const std::vector<SubcacheRow> &subcaches,
                  cache::EditSet &edits, unsigned threads, const std::function<void(uint64_t)> &step);

// ---- Checks on the written family ----------------------------------------------------------------------------

// The whole-family checks on the written files (main first): both image arrays of every file, the subcache
// table, and that no mapping overlaps another or a reservation. Returns the counts for the report.
json::Value verifyFamily(const std::vector<std::unique_ptr<cache::CacheFile>> &files,
                         const std::vector<Record> &records, const json::Value &plan);

// ---- The phase as one call -------------------------------------------------------------------------------------

// Cache files written below the output folder; removed again unless the result takes them.
struct Made {
  std::vector<std::string> paths;
  std::mutex lock;
  bool taken = false;
  void add(const std::string &path) {
    std::lock_guard<std::mutex> hold(lock);
    paths.push_back(path);
  }
  ~Made();
};

struct FileOut {
  std::string name;
  cache::Written written; // size, UUID and cdhash from writing, whole SHA-256 from readback
  std::unique_ptr<cache::CacheFile> readBack;
  cache::SignatureInfo signature; // as read back
};

// What emit read, decided and wrote. The phase after it takes the image records and each file's identity from
// here; build-report.json and image-records.json are the same facts for comparing.
struct Emission {
  Inputs in;
  std::vector<Record> records; // the final image list
  cache::EditSet edits;        // header and table edits of the family's own files
  std::vector<SubcachePlan> subcachePlans; // by file index; [0] unused
  MainPlan mainPlan;
  std::vector<ProviderFile> providerFiles;
  std::vector<FileOut> files; // main, the original subcaches, the providers' subcaches
  uint64_t bytes = 0;         // of all files
  json::Value checks;         // the whole-family checks' counts
  Made made;
};

// Runs the phase's four parts (read, libraries, write, check), each announced as a worker phase. The cache files
// are in the worker's output folder afterwards; E.made removes them unless its `taken` is set.
void emitFamily(Emission &e, const std::string &plan, const std::string &planSha256, const std::string &manifest,
                const std::string &manifestSha256, unsigned threads);

} // namespace emit
