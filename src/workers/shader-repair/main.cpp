#include "hao_worker.h"
#include "repair.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/JSON.h"
#include "llvm/Support/MemoryBuffer.h"
#include "llvm/Support/SHA256.h"
#include <atomic>
#include <cerrno>
#include <cstdio>
#include <fcntl.h>
#include <filesystem>
#include <mutex>
#include <poll.h>
#include <set>
#include <stdexcept>
#include <sys/stat.h>
#include <thread>
#include <unistd.h>

namespace fs = std::filesystem;
using namespace shader;
static bool cancelled() {
  // The protocol watcher and the committing thread may be scheduled separately.
  pollfd input{STDIN_FILENO, POLLIN, 0};
  int ready;
  do {
    ready = poll(&input, 1, 0);
  } while (ready < 0 && errno == EINTR);
  return hao_stopping() || (ready > 0 && (input.revents & (POLLHUP | POLLERR)));
}

// Do not enter the protocol library's blocking terminal write while the app
// has a full status pipe. A closed request takes precedence while waiting.
static bool readyForResult() {
  pollfd channels[] = {{STDIN_FILENO, 0, 0}, {3, POLLOUT, 0}};
  while (!hao_stopping()) {
    int ready = poll(channels, 2, 100);
    if (ready < 0 && errno == EINTR)
      continue;
    if (ready < 0 || channels[0].revents & (POLLHUP | POLLERR | POLLNVAL) ||
        channels[1].revents & (POLLHUP | POLLERR | POLLNVAL))
      return false;
    if (channels[1].revents & POLLOUT)
      return true;
  }
  return false;
}

// One library of the request: read from its source, written to its path below
// the output folder.
struct Job {
  std::string source, path, profile, item;
  std::unique_ptr<llvm::MemoryBuffer> file;
  Library lib;
  View bytes() const {
    auto data = file->getBuffer();
    return View(reinterpret_cast<const uint8_t *>(data.data()), data.size());
  }
};

// What the worker wrote, removed again when it stops.
struct Written {
  std::vector<fs::path> files, dirs;
  void undo() {
    for (auto &f : files)
      unlink(f.c_str());
    for (auto d = dirs.rbegin(); d != dirs.rend(); ++d)
      rmdir(d->c_str());
  }
};

// The name the app shows while a library is repaired: its framework, or else
// the file's own name.
static std::string itemOf(const std::string &path) {
  fs::path p(path);
  for (auto dir = p.parent_path(); !dir.empty(); dir = dir.parent_path())
    if (dir.extension() == ".framework")
      return dir.stem().string();
  return p.filename().string();
}

// A relative path with no empty part, no "." and no "..".
static bool plain(llvm::StringRef path) {
  if (path.empty() || path.size() > 1024)
    return false;
  llvm::SmallVector<llvm::StringRef, 16> parts;
  path.split(parts, '/');
  return llvm::none_of(parts, [](llvm::StringRef part) {
    return part.empty() || part == "." || part == "..";
  });
}

// Reads the request's "libraries", a list of {"source", "path", "profile"},
// into JOBS. The problem with it, or nothing.
static std::string libraries(const char *text, std::vector<Job> &jobs) {
  if (!text)
    return "missing";
  auto value = llvm::json::parse(text);
  if (!value) {
    llvm::consumeError(value.takeError());
    return "not-a-list";
  }
  auto *list = value->getAsArray();
  if (!list || list->empty())
    return "not-a-list";
  std::set<std::string> paths;
  for (auto &entry : *list) {
    auto *o = entry.getAsObject();
    if (!o || o->size() != 3)
      return "not-a-library";
    auto source = o->getString("source"), path = o->getString("path"),
         profile = o->getString("profile");
    if (!source || !path || !profile || source->empty())
      return "not-a-library";
    if (*profile != "legacy-sync" && *profile != "golden-gate" &&
        *profile != "hello")
      return "unknown-profile";
    if (!plain(*path) || !paths.insert(path->str()).second)
      return "bad-path";
    jobs.push_back({source->str(), path->str(), profile->str(),
                    itemOf(path->str()), nullptr, {}});
  }
  return {};
}

// Writes OUT at PATH below the output folder, the folders on the way 0755
// whatever the umask. A file is never replaced. 0, or the exit status of the
// stop that was sent.
static int write(const std::string &path, const Bytes &out, Written &written) {
  fs::path dir = hao_out();
  for (const auto &part : fs::path(path).parent_path()) {
    dir /= part;
    if (mkdir(dir.c_str(), 0755) == 0) {
      written.dirs.push_back(dir);
      if (chmod(dir.c_str(), 0755) < 0)
        return hao_stop_io(path.c_str(), errno);
    } else if (errno != EEXIST) {
      return hao_stop_io(path.c_str(), errno);
    }
  }
  std::string tmp = (dir / ".shader-repair.XXXXXX").string();
  int fd = mkstemp(tmp.data());
  if (fd < 0)
    return hao_stop_io(path.c_str(), errno);
  int error = 0;
  for (size_t pos = 0; pos < out.size() && !hao_stopping();) {
    auto n = ::write(fd, out.data() + pos,
                     std::min<size_t>(out.size() - pos, 1 << 20));
    if (n < 0 && errno == EINTR)
      continue;
    if (n <= 0) {
      error = n < 0 ? errno : EIO;
      break;
    }
    pos += n;
  }
  if (!error && fchmod(fd, 0644) < 0)
    error = errno;
  if (close(fd) < 0 && !error)
    error = errno;
  const fs::path dst = dir / fs::path(path).filename();
  bool linked = false;
  if (!error && !cancelled()) {
    linked = link(tmp.c_str(), dst.c_str()) == 0;
    if (!linked)
      error = errno;
  }
  unlink(tmp.c_str());
  if (error)
    return hao_stop_io(path.c_str(), error);
  if (!linked)
    return hao_stop("stopped", nullptr);
  written.files.push_back(dst);
  const auto digest = llvm::toHex(llvm::SHA256::hash(out), true);
  hao_file_known(path.c_str(), out.size(), digest.c_str());
  return 0;
}

// The repaired JOB, its modules on THREADS threads; nothing when the worker is
// stopping. FAILURE names the function of a module that could not be repaired.
static Bytes repaired(const Job &job, int64_t threads, std::string &failure) {
  const View bytes = job.bytes();
  const Library &lib = job.lib;
  std::vector<Bytes> changes(lib.chunks.size());
  std::atomic<size_t> next{0};
  std::atomic<bool> failed{false};
  std::mutex lock;
  std::exception_ptr error;
  auto run = [&] {
    while (!failed && !hao_stopping()) {
      auto i = next++;
      if (i >= lib.chunks.size())
        break;
      const auto &chunk = lib.chunks[i];
      try {
        changes[i] = repair(bytes.slice(lib.body + chunk.offset, chunk.size),
                            chunk.entries, job.profile);
        hao_add(chunk.entries.size());
      } catch (...) {
        std::lock_guard<std::mutex> guard(lock);
        if (!failed.exchange(true)) {
          failure = chunk.entries.front().name;
          error = std::current_exception();
        }
      }
    }
  };
  std::vector<std::thread> pool;
  try {
    for (int64_t i = 1; i < threads; ++i)
      pool.emplace_back(run);
  } catch (...) {
    failed = true;
    for (auto &t : pool)
      t.join();
    throw;
  }
  run();
  for (auto &t : pool)
    t.join();
  if (hao_stopping())
    return {};
  if (error)
    std::rethrow_exception(error);
  return assemble(bytes, lib, changes);
}

int main() {
  if (!hao_begin("shader-repair", "2"))
    return HAO_EXIT_STOP;
  const char *list = hao_req_json("libraries");
  int64_t threads = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  std::vector<Job> jobs;
  auto problem = libraries(list, jobs);
  if (!problem.empty())
    return hao_stop("bad-request", "field", "libraries", "problem",
                    problem.c_str(), nullptr);
  if (threads < 1 || threads > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range",
                    nullptr);
  hao_phase_t plan[] = {{"repair", "functions", HAO_UNKNOWN, 1}};
  hao_plan(plan, 1);
  hao_phase("repair");
  Written written;
  std::string item, failure;
  try {
    // Every library is read and its table checked first: the total counts
    // all of them, and a library that is not right stops the worker before
    // anything is written.
    int64_t total = 0;
    for (auto &job : jobs) {
      item = job.item;
      auto file = llvm::MemoryBuffer::getFile(job.source, false, false, true);
      if (!file) {
        auto error = file.getError();
        std::fprintf(stderr, "read %s: %s\n", job.source.c_str(),
                     error.message().c_str());
        return hao_stop("input-differs", "library", item.c_str(), "reason",
                        "source-read", "errno",
                        std::to_string(error.value()).c_str(), nullptr);
      }
      job.file = std::move(*file);
      job.lib = parse(job.bytes());
      total += job.lib.functions;
    }
    hao_total(total);
    for (auto &job : jobs) {
      item = job.item;
      hao_item(item.c_str());
      auto out = repaired(job, threads, failure);
      if (hao_stopping()) {
        written.undo();
        return hao_stop("stopped", nullptr);
      }
      job.file.reset();
      if (int code = write(job.path, out, written)) {
        written.undo();
        return code;
      }
    }
    hao_count("functions", total);
    hao_count("libraries", jobs.size());
    if (!readyForResult()) {
      written.undo();
      return hao_stop("stopped", nullptr);
    }
    if (hao_done() != HAO_EXIT_OK || hao_stopping()) {
      written.undo();
      return HAO_EXIT_STOP;
    }
    return HAO_EXIT_OK;
  } catch (const InputError &e) {
    written.undo();
    if (!e.function.empty())
      failure = e.function;
    std::fprintf(stderr, "%s: %s: %s\n", item.c_str(), failure.c_str(),
                 e.what());
    if (failure.empty())
      return hao_stop("input-differs", "library", item.c_str(), "reason",
                      e.reason, nullptr);
    return hao_stop("input-differs", "library", item.c_str(), "function",
                    failure.c_str(), "reason", e.reason, nullptr);
  } catch (const std::exception &e) {
    written.undo();
    std::fprintf(stderr, "shader-repair: %s\n", e.what());
    return hao_stop("worker-failed", "worker", "shader-repair", nullptr);
  }
}
