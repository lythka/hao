// The whole of `prepare` as one call, and what it leaves in memory for the phase after it.
#pragma once
#include "../core/files.h"
#include "../worker.h"
#include "baselines.h"
#include "plan.h"
#include <climits>
#include <cstdlib>

namespace prepare {

inline std::string realPath(const std::string &path) {
  char buffer[PATH_MAX];
  require(realpath(path.c_str(), buffer) != nullptr, "source-path", [&] { return path; });
  return buffer;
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
      fresh[i]->sha256 = fresh[i]->file->sha256([](uint64_t) { worker::running(); });
      fresh[i]->file->unchanged();
    });
    for (auto *record : records) {
      const Source &source = files.at(record->at("path").str());
      require(source.file->size() == record->at("size").u64() && source.sha256 == record->at("sha256").str(),
              "input-pin-drift", [&] { return source.path; });
    }
  }
  const MappedFile &file(const std::string &path) const { return *files.at(path).file; }
  // Every pin and file identity must still agree after planning.
  void again(unsigned threads) {
    std::vector<Source *> all;
    for (auto &entry : files)
      all.push_back(&entry.second);
    parallel(all.size(), threads, [&](size_t i) {
      all[i]->file->unchanged();
      require(all[i]->file->sha256([](uint64_t) { worker::running(); }) == all[i]->sha256, "input-pin-drift", [&] { return all[i]->path; });
      all[i]->file->unchanged();
    });
  }
};

struct Request {
  std::string intake, build, pins, publishedAt; // pins: the intake pins as JSON text
  bool baselines = true;
  bool writeBaselines = true; // false: skip 313 MB JSON baseline dumps while keeping transfer + source audit
  unsigned threads = 4;
};

// What prepare read and decided. The phase after it takes the family, the providers and the plan from here; the
// documents written beside them are the same facts for comparing.
struct Preparation {
  std::string intake, out, named, pristine, patched;
  json::Value intakePins, capture, pins, provenance;
  Sources sources;                     // every source file, mapped and hashed once
  json::Object verified;               // {path: pin}
  std::vector<std::string> normalized; // bytes of the providers that were rewritten; the providers point into them
  json::Object normalizations;
  std::vector<ProviderInput> providers;
  std::unique_ptr<Family> family;
  Plan plan;
  json::Value planDoc;  // provider-plan.json document
  json::Value transfer; // the ObjC transfer plan, still as a document
  const json::Object &selected() const { return pins.at("providers").dict(); }
};

// Runs the phase in its steps: the intake, the sources against their pins, where they come from, the providers,
// then side by side the plan (with import closure and ObjC transfer plan), the source baselines and the source
// audit; at the end every source is checked again. Documents go to OUTPUTS.
void prepareProducer(Preparation &prepared, const Request &request, worker::Outputs &outputs);

} // namespace prepare
