#include "worker.h"
#include "core/files.h"
#include "hao_worker.h"
#include <algorithm>
#include <cerrno>
#include <ctime>
#include <cstdio>
#include <fcntl.h>
#include <poll.h>
#include <sys/stat.h>
#include <system_error>
#include <unistd.h>

namespace worker {

void running() {
  if (hao_stopping())
    cache::refuse("stopped");
}

Outputs::~Outputs() {
  for (auto &row : rows)
    if (!row.scratch.empty())
      unlink(row.scratch.c_str());
  if (!accepted) {
    for (auto &path : published)
      unlink(path.c_str());
    for (auto it = folders.rbegin(); it != folders.rend(); ++it)
      rmdir(it->c_str());
  }
}

void Outputs::add(const std::string &name, std::string_view bytes) {
  running();
  std::string scratch = std::string(hao_out()) + "/.cache-rebuild.XXXXXX";
  int fd = mkstemp(scratch.data());
  if (fd < 0)
    throw std::system_error(errno, std::generic_category());
  {
    std::lock_guard<std::mutex> guard(lock);
    rows.push_back({name, scratch, cache::Sha256::hexOf(cache::Span(bytes)), bytes.size()});
  }
  int error = 0;
  size_t at = 0;
  while (at < bytes.size()) {
    ssize_t n = ::write(fd, bytes.data() + at, bytes.size() - at);
    if (n < 0 && errno == EINTR)
      continue;
    if (n <= 0) {
      error = n < 0 ? errno : EIO;
      break;
    }
    at += static_cast<size_t>(n);
  }
  if (!error && fchmod(fd, 0644))
    error = errno;
  if (close(fd) && !error)
    error = errno;
  if (error)
    throw std::system_error(error, std::generic_category());
}

Outputs::Stream::Stream(Outputs &o, const std::string &n) : owner(o), name(n) {
  running();
  std::string scratch = std::string(hao_out()) + "/.cache-rebuild.XXXXXX";
  fd = mkstemp(scratch.data());
  if (fd < 0)
    throw std::system_error(errno, std::generic_category());
  std::lock_guard<std::mutex> guard(owner.lock);
  row = owner.rows.size();
  owner.rows.push_back({name, scratch, "", 0});
}

Outputs::Stream::~Stream() {
  if (fd >= 0)
    ::close(fd);
}

void Outputs::Stream::write(std::string_view bytes) {
  hash.update(bytes.data(), bytes.size());
  size += bytes.size();
  size_t at = 0;
  while (at < bytes.size()) {
    ssize_t n = ::write(fd, bytes.data() + at, bytes.size() - at);
    if (n < 0 && errno == EINTR)
      continue;
    if (n <= 0)
      throw std::system_error(n < 0 ? errno : EIO, std::generic_category());
    at += static_cast<size_t>(n);
  }
}

void Outputs::Stream::close() {
  int error = fchmod(fd, 0644) ? errno : 0;
  if (::close(fd) && !error)
    error = errno;
  fd = -1;
  if (error)
    throw std::system_error(error, std::generic_category());
  std::lock_guard<std::mutex> guard(owner.lock);
  owner.rows[row].sha256 = hash.hex();
  owner.rows[row].size = size;
}

void Outputs::adopt(const std::string &name, uint64_t size, const std::string &sha256) {
  rows.push_back({name, "", sha256, size});
  published.push_back(std::string(hao_out()) + "/" + name);
}

void Outputs::publish() {
  const std::string out = hao_out();
  // Threads add files in any order; the result lists them by name.
  std::sort(rows.begin(), rows.end(), [](const Row &a, const Row &b) { return a.name < b.name; });
  for (auto &row : rows) {
    running();
    if (!row.scratch.empty()) {
      for (size_t slash = row.name.find('/'); slash != std::string::npos; slash = row.name.find('/', slash + 1)) {
        std::string folder = out + "/" + row.name.substr(0, slash);
        if (mkdir(folder.c_str(), 0755) == 0)
          folders.push_back(folder);
        else if (errno != EEXIST)
          throw std::system_error(errno, std::generic_category());
      }
      std::string destination = out + "/" + row.name;
      if (link(row.scratch.c_str(), destination.c_str()) != 0)
        throw std::system_error(errno, std::generic_category());
      published.push_back(destination);
      if (unlink(row.scratch.c_str()) != 0)
        throw std::system_error(errno, std::generic_category());
      row.scratch.clear();
    }
    hao_file_known(row.name.c_str(), static_cast<int64_t>(row.size), row.sha256.c_str());
  }
}

int Outputs::accept() {
  // The result must be deliverable: wait until the status channel can take it, and stop if the app goes away.
  pollfd channels[] = {{STDIN_FILENO, POLLIN, 0}, {3, POLLOUT, 0}};
  while (true) {
    running();
    int n = poll(channels, 2, 100);
    if (n < 0 && errno == EINTR)
      continue;
    if (n < 0 || (channels[0].revents & (POLLHUP | POLLERR | POLLNVAL)) ||
        (channels[1].revents & (POLLHUP | POLLERR | POLLNVAL)))
      cache::refuse("stopped");
    if (channels[1].revents & POLLOUT)
      break;
  }
  accepted = hao_done() == HAO_EXIT_OK && !hao_stopping();
  return accepted ? HAO_EXIT_OK : HAO_EXIT_STOP;
}

static uint64_t nanoseconds() { return clock_gettime_nsec_np(CLOCK_MONOTONIC); }
Step::Step(const char *n) : name(n), started(nanoseconds()) {}
Step::~Step() { hao_log(HAO_INFO, "step %s %.2f s", name, static_cast<double>(nanoseconds() - started) / 1e9); }

int guarded(const std::function<int()> &body) {
  try {
    return body();
  } catch (const cache::Refusal &r) {
    if (r.reason == "stopped")
      return hao_stop("stopped", nullptr);
    if (r.reason == "cannot-write")
      return hao_stop("cannot-write", "path", r.detail.c_str(), "reason", "write", nullptr);
    return hao_stop("input-differs", "reason", r.reason.c_str(), "detail", r.detail.c_str(), nullptr);
  } catch (const std::system_error &e) {
    return hao_stop_io(hao_out(), e.code().value());
  } catch (const std::exception &e) {
    std::fprintf(stderr, "cache-rebuild: %s\n", e.what());
    return hao_stop("fault", "what", "exception", nullptr);
  }
}

} // namespace worker
