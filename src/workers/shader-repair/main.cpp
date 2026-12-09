#include "hao_worker.h"
#include "repair.h"
#include "llvm/ADT/StringExtras.h"
#include "llvm/Support/MemoryBuffer.h"
#include "llvm/Support/SHA256.h"
#include <atomic>
#include <cerrno>
#include <cstdio>
#include <fcntl.h>
#include <filesystem>
#include <mutex>
#include <poll.h>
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

static int publish(const Bytes &out) {
  const auto digest = llvm::toHex(llvm::SHA256::hash(out), true);
  hao_file_known("default.metallib", out.size(), digest.c_str());
  // The app gives the worker a private directory. Never replace another result.
  fs::path tmp = fs::path(hao_out()) / ".shader-repair.XXXXXX";
  std::string path = tmp.string();
  int fd = mkstemp(path.data());
  if (fd < 0)
    return hao_stop_io("default.metallib", errno);
  int error = 0;
  for (size_t pos = 0; pos < out.size() && !hao_stopping();) {
    auto n = write(fd, out.data() + pos,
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
  const fs::path dst = tmp.parent_path() / "default.metallib";
  bool linked = false;
  if (!error && !cancelled()) {
    linked = link(path.c_str(), dst.c_str()) == 0;
    if (!linked)
      error = errno;
  }
  unlink(path.c_str());
  if (error)
    return hao_stop_io("default.metallib", error);
  if (!linked || !readyForResult()) {
    if (linked)
      unlink(dst.c_str());
    return hao_stop("stopped", nullptr);
  }
  if (hao_done() != HAO_EXIT_OK || hao_stopping()) {
    unlink(dst.c_str());
    return HAO_EXIT_STOP;
  }
  return HAO_EXIT_OK;
}
int main() {
  if (!hao_begin("shader-repair", "1"))
    return HAO_EXIT_STOP;
  const std::string source = hao_req_string("source"),
                    profile = hao_req_string("profile");
  std::string item =
      hao_req_string_or("library", fs::path(source).filename().c_str());
  int64_t jobs = hao_req_int_or("threads", 4);
  if (!hao_req_check())
    return HAO_EXIT_STOP;
  if (jobs < 1 || jobs > 16)
    return hao_stop("bad-request", "field", "threads", "problem", "range",
                    nullptr);
  if (profile != "legacy-sync" && profile != "golden-gate" &&
      profile != "hello")
    return hao_stop("bad-request", "field", "profile", "problem", "unknown",
                    nullptr);
  hao_phase_t plan[] = {{"repair", "functions", HAO_UNKNOWN, 1}};
  hao_plan(plan, 1);
  hao_phase("repair");
  hao_item(item.c_str());
  std::string failureName;
  try {
    auto file = llvm::MemoryBuffer::getFile(source, false, false, true);
    if (!file) {
      auto error = file.getError();
      std::fprintf(stderr, "read %s: %s\n", source.c_str(),
                   error.message().c_str());
      return hao_stop("input-differs", "library", item.c_str(), "reason",
                      "source-read", "errno",
                      std::to_string(error.value()).c_str(), nullptr);
    }
    auto data = (*file)->getBuffer();
    View bytes(reinterpret_cast<const uint8_t *>(data.data()), data.size());
    auto lib = parse(bytes);
    hao_total(lib.functions);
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
                              chunk.entries, profile);
          hao_add(chunk.entries.size());
        } catch (...) {
          std::lock_guard<std::mutex> guard(lock);
          if (!failed.exchange(true)) {
            failureName = chunk.entries.front().name;
            error = std::current_exception();
          }
        }
      }
    };
    std::vector<std::thread> pool;
    try {
      for (int64_t i = 1; i < jobs; ++i)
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
      return hao_stop("stopped", nullptr);
    if (error)
      std::rethrow_exception(error);
    auto out = assemble(bytes, lib, changes);
    hao_count("functions", lib.functions);
    hao_count("libraries", 1);
    return publish(out);
  } catch (const InputError &e) {
    if (!e.function.empty())
      failureName = e.function;
    std::fprintf(stderr, "%s: %s: %s\n", item.c_str(), failureName.c_str(),
                 e.what());
    if (failureName.empty())
      return hao_stop("input-differs", "library", item.c_str(), "reason",
                      e.reason, nullptr);
    return hao_stop("input-differs", "library", item.c_str(), "function",
                    failureName.c_str(), "reason", e.reason, nullptr);
  } catch (const std::exception &e) {
    std::fprintf(stderr, "shader-repair: %s\n", e.what());
    return hao_stop("worker-failed", "worker", "shader-repair", nullptr);
  }
}
