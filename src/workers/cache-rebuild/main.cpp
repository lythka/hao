#include "core/files.h"
#include "core/operation.h"
#define HAO_WORKER_SESSION_API
#include "hao_worker.h"
#include "intake.h"
#include "programs/phases.h"
#include "sidecars/write.h"
#include <cerrno>
#include <cinttypes>
#include <cstdio>
#include <fcntl.h>
#include <mach-o/dyld.h>
#include <poll.h>
#include <unistd.h>

using namespace intake;
namespace {
class Outputs {
  // All names below are private to this invocation. Existing files never enter
  // this list, including if another publisher wins the link race.
  std::vector<fs::path> scratch, published;
  bool accepted = false;

public:
  ~Outputs() {
    for (const auto &p : scratch)
      if (!p.empty())
        unlink(p.c_str());
    if (!accepted)
      for (const auto &p : published)
        unlink(p.c_str());
  }
  void write(const std::map<std::string, std::string> &docs) {
    const fs::path out = hao_out();
    for (const auto &[name, bytes] : docs) {
      running();
      auto temp = (out / ".cache-intake.XXXXXX").string();
      int fd = mkstemp(temp.data());
      if (fd < 0)
        throw std::system_error(errno, std::generic_category());
      scratch.emplace_back(temp);
      int error = 0;
      size_t at = 0;
      while (at < bytes.size()) {
        auto n = ::write(fd, bytes.data() + at, bytes.size() - at);
        if (n < 0 && errno == EINTR)
          continue;
        if (n <= 0) {
          error = n < 0 ? errno : EIO;
          break;
        }
        at += n;
      }
      if (!error && fchmod(fd, 0644))
        error = errno;
      if (close(fd) && !error)
        error = errno;
      if (error)
        throw std::system_error(error, std::generic_category());
      hao_file_known(name.c_str(), bytes.size(),
                     digest(llvm::arrayRefFromStringRef(bytes)).c_str());
    }
    size_t i = 0;
    for (const auto &[name, bytes] : docs) {
      running();
      auto dest = out / name;
      auto &temporary = scratch[i++];
      if (link(temporary.c_str(), dest.c_str()) != 0)
        throw std::system_error(errno, std::generic_category());
      published.push_back(dest);
      if (unlink(temporary.c_str()) != 0)
        throw std::system_error(errno, std::generic_category());
      temporary.clear();
    }
  }
  int finish() {
    pollfd channels[] = {{STDIN_FILENO, POLLIN, 0}, {3, POLLOUT, 0}};
    while (true) {
      running();
      auto n = poll(channels, 2, 100);
      if (n < 0 && errno == EINTR)
        continue;
      require(n >= 0 &&
                  !(channels[0].revents & (POLLHUP | POLLERR | POLLNVAL)) &&
                  !(channels[1].revents & (POLLHUP | POLLERR | POLLNVAL)),
              "stopped");
      if (channels[1].revents & POLLOUT)
        break;
    }
    accepted = hao_done() == HAO_EXIT_OK && !hao_stopping();
    return accepted ? HAO_EXIT_OK : HAO_EXIT_STOP;
  }
};
fs::path executable() {
  uint32_t n = 0;
  _NSGetExecutablePath(nullptr, &n);
  std::vector<char> result(n);
  require(_NSGetExecutablePath(result.data(), &n) == 0, "worker-path");
  return fs::canonical(result.data());
}
int runOperation(bool session) {
  std::string operation = hao_req_string_or("operation", "read-cache");
  if (const auto *op = cache::findOperation(operation))
    return op->run();
  bool audit = operation == "source-audit";
  Request r;
  std::string capture, captureSha;
  fs::path family;
  bool verify = operation == "verify";
  auto lookup = lookupPhase(operation);
  bool copy = operation == "write-family";
  bool map = operation == "render-map";
  bool atlas = operation == "render-atlas";
  bool recipes = operation == "preserve-recipes";
  fs::path model, recipe;
  hao_phase_t phase = {"read-cache", "bytes", HAO_UNKNOWN, 1};
  bool pools = operation == "objc-names";
  bool package = operation == "objc-package";
  fs::path tables, headers, names, provider, allocation, missing, methods;
  bool headerRows = operation == "objc-headers";
  bool tableCheck = operation == "objc-table-check";
  fs::path rows, fixture, table, poolRoot;
  if (headerRows) {
    phase.id = "objc-headers";
    rows = hao_req_string("input");
  } else if (tableCheck) {
    phase.id = "tables";
    fixture = hao_req_string("fixture");
    table = hao_req_string("table");
  } else if (pools || package) {
    phase.id = pools ? "metadata" : "package";
    allocation = hao_req_string("allocation");
    if (pools) {
      missing = hao_req_string("missing");
      methods = hao_req_string("methods");
      poolRoot = hao_req_string_or("pool-root", ".");
    } else {
      tables = hao_req_string("tables");
      headers = hao_req_string("headers");
      names = hao_req_string("names");
      provider = hao_req_string("provider");
    }
  } else if (recipes) {
    phase.id = "write-family";
    recipe = hao_req_string("recipe");
  } else if (map || atlas) {
    phase.id = "sidecars";
    phase.unit = map ? "images" : nullptr;
    model = hao_req_string("model");
  } else if (verify || copy) {
    phase.id = copy ? "write-family" : "verify";
    family = hao_req_string("family");
  } else if (audit || lookup) {
    phase.id = lookup ? lookup->id : "prepare";
    phase.unit = lookup ? lookup->unit : "files";
    capture = hao_req_string("capture");
    captureSha = hao_req_string("capture-sha256");
  } else if (operation == "read-cache") {
    r.os = hao_req_string("os");
    r.system = hao_req_string("system");
    r.selection = hao_req_string("selection");
    r.build = hao_req_string("build");
    r.identity = hao_req_string_or("pristine-identity", "");
    r.identitySha = hao_req_string_or("pristine-sha256", "");
  } else {
    return hao_stop("bad-request", "field", "operation", "problem", "unknown",
                    nullptr);
  }
  auto threads = hao_req_int_or("threads", 2);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  const int maxThreads = !session && operation == "read-cache" ? 8 : 16;
  if (threads < 1 || threads > maxThreads)
    return hao_stop("bad-request", "field", "threads", "problem", "range",
                    nullptr);
  if (r.identity.empty() != r.identitySha.empty())
    return hao_stop("bad-request", "field", "pristine-identity", "problem",
                    "missing-pair", nullptr);
  r.threads = threads;
  hao_plan(&phase, 1);
  hao_phase(phase.id);
  try {
    r.executable = executable();
    Outputs out;
    if (copy) {
      FamilyCopies copies;
      copies.copy(family);
      auto result = out.finish();
      if (result == HAO_EXIT_OK)
        copies.accept();
      return result;
    }
    std::map<std::string, std::string> documents;
    if (headerRows)
      documents = objcHeaders(rows);
    else if (tableCheck)
      documents = checkObjCTable(fixture, table);
    else if (pools)
      documents = canonicalNames(allocation, missing, methods, poolRoot);
    else if (package)
      documents = packageObjC(tables, headers, names, provider, allocation,
                              r.executable);
    else if (recipes)
      documents = preserveRecipes(recipe);
    else if (atlas)
      documents = renderAtlas(model);
    else if (map)
      documents = renderMap(model);
    else if (verify)
      documents = inspectFamily(family, r.threads);
    else if (lookup)
      documents = lookup->run(capture, captureSha);
    else if (audit)
      documents = auditSources(capture, captureSha);
    else
      documents = readInputs(r);
    out.write(documents);
    hao_count(lookup ? "files" : "manifests", documents.size());
    return out.finish();
  } catch (const Stop &e) {
    if (std::string(e.reason) == "stopped")
      return hao_stop("stopped", nullptr);
    return hao_stop("input-differs", "reason", e.reason, "path", e.path.c_str(),
                    nullptr);
  } catch (const fs::filesystem_error &e) {
    return hao_stop("input-differs", "reason", "source-path", "path",
                    e.path1().c_str(), nullptr);
  } catch (const std::system_error &e) {
    return hao_stop_io(hao_out(), e.code().value());
  } catch (const std::exception &e) {
    std::fprintf(stderr, "cache-rebuild: %s\n", e.what());
    return hao_stop("worker-failed", "worker", "cache-rebuild", nullptr);
  }
}

int runSession() {
  for (;;) {
    switch (hao_session_next("cache-rebuild", "1")) {
    case HAO_SESSION_END:
      return HAO_EXIT_OK;
    case HAO_SESSION_STOP:
      return HAO_EXIT_STOP;
    case HAO_SESSION_REQUEST:
      if (chdir(hao_out()) != 0)
        return hao_stop_io(hao_out(), errno);
      int result = runOperation(true);
      if (result != HAO_EXIT_OK)
        return result;
    }
  }
}

} // namespace

void printInputStats(const cache::RunInputs &inputs) {
  auto s = inputs.stats();
  std::fprintf(stderr, "cache-rebuild input stats {\"opens\":%" PRIu64 ",\"openHits\":%" PRIu64
               ",\"wholeHashes\":%" PRIu64 ",\"wholeBytes\":%" PRIu64 ",\"hashHits\":%" PRIu64
               ",\"freshHashes\":%" PRIu64 ",\"freshBytes\":%" PRIu64 ",\"sourceHashes\":%" PRIu64
               ",\"sourceBytes\":%" PRIu64 ",\"sourceHashHits\":%" PRIu64 ",\"programOpens\":%" PRIu64
               ",\"programFirstOpens\":%" PRIu64 ",\"programOpenHits\":%" PRIu64 "}\n",
               s.opens, s.openHits, s.wholeHashes, s.wholeBytes, s.hashHits, s.freshHashes, s.freshBytes,
               s.sourceHashes, s.sourceBytes, s.sourceHashHits, s.programOpens, s.programFirstOpens, s.programOpenHits);
}

int main(int argc, char **argv) {
  if (argc == 1) {
    cache::RunInputs inputs;
    int result = hao_begin("cache-rebuild", "1") ? runOperation(false) : HAO_EXIT_STOP;
    printInputStats(inputs);
    return result;
  }
  if (argc != 2 || std::string_view(argv[1]) != "--session") {
    std::fprintf(stderr, "usage: cache-rebuild [--session]\n");
    return 2;
  }
  cache::RunInputs inputs;
  int result = runSession();
  printInputStats(inputs);
  return result;
}
