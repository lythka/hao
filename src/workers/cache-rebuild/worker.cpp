#include "worker.h"
#include "core/files.h"
#include "hao_worker.h"
#include "intake.h"
#include <algorithm>
#include <cerrno>
#include <copyfile.h>
#include <ctime>
#include <cstdio>
#include <fcntl.h>
#include <filesystem>
#include <poll.h>
#include <signal.h>
#include <spawn.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <system_error>
#include <unistd.h>

namespace worker {

void running() {
  if (hao_stopping())
    cache::refuse("stopped");
}

void writeNew(const std::string &path, std::string_view bytes, mode_t mode) {
  int fd = open(path.c_str(), O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, mode);
  cache::require(fd >= 0, "cannot-write", [&] { return path; });
  size_t at = 0;
  int error = 0;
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
  if (close(fd) != 0 && !error)
    error = errno;
  if (error) {
    unlink(path.c_str());
    cache::refuse("cannot-write", path);
  }
}

void cloneFile(const std::string &from, const std::string &to) {
  if (copyfile(from.c_str(), to.c_str(), nullptr, COPYFILE_CLONE | COPYFILE_EXCL) == 0)
    return;
  cache::require(copyfile(from.c_str(), to.c_str(), nullptr, COPYFILE_DATA | COPYFILE_EXCL) == 0, "cannot-write",
                 [&] { return to; });
}

ProcessResult runProcess(const std::vector<std::string> &argv) {
  cache::require(!argv.empty(), "process-argv-empty");
  int outPipe[2] = {-1, -1}, errPipe[2] = {-1, -1};
  auto closeFd = [](int &fd) {
    if (fd >= 0) {
      close(fd);
      fd = -1;
    }
  };
  cache::require(pipe(outPipe) == 0 && pipe(errPipe) == 0, "process-pipe");
  for (int fd : {outPipe[0], outPipe[1], errPipe[0], errPipe[1]})
    fcntl(fd, F_SETFD, FD_CLOEXEC);
  fcntl(outPipe[0], F_SETFL, O_NONBLOCK);
  fcntl(errPipe[0], F_SETFL, O_NONBLOCK);

  posix_spawn_file_actions_t actions;
  posix_spawn_file_actions_init(&actions);
  posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0);
  posix_spawn_file_actions_adddup2(&actions, outPipe[1], 1);
  posix_spawn_file_actions_adddup2(&actions, errPipe[1], 2);
  posix_spawnattr_t attr;
  posix_spawnattr_init(&attr);
  posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT);
  posix_spawnattr_setpgroup(&attr, 0);

  std::vector<char *> args;
  args.reserve(argv.size() + 1);
  for (const auto &a : argv)
    args.push_back(const_cast<char *>(a.c_str()));
  args.push_back(nullptr);
  char pathEnv[] = "PATH=/usr/bin:/bin:/usr/sbin:/sbin";
  char *env[] = {pathEnv, nullptr};
  pid_t pid = 0;
  int err = posix_spawn(&pid, argv[0].c_str(), &actions, &attr, args.data(), env);
  posix_spawn_file_actions_destroy(&actions);
  posix_spawnattr_destroy(&attr);
  closeFd(outPipe[1]);
  closeFd(errPipe[1]);
  if (err != 0) {
    closeFd(outPipe[0]);
    closeFd(errPipe[0]);
    cache::refuse("helper-start", argv[0]);
  }

  struct Guard {
    pid_t pid;
    int &o, &e;
    ~Guard() {
      if (pid > 0) {
        killpg(pid, SIGKILL);
        waitpid(pid, nullptr, 0);
      }
      if (o >= 0)
        close(o);
      if (e >= 0)
        close(e);
    }
  } guard{pid, outPipe[0], errPipe[0]};

  ProcessResult res;
  auto drain = [](int &fd, std::string &dst) {
    char buf[16384];
    for (;;) {
      ssize_t n = read(fd, buf, sizeof buf);
      if (n > 0)
        dst.append(buf, static_cast<size_t>(n));
      else if (n == 0) {
        close(fd);
        fd = -1;
        return;
      } else if (errno == EAGAIN || errno == EWOULDBLOCK)
        return;
      else if (errno != EINTR) {
        close(fd);
        fd = -1;
        return;
      }
    }
  };
  int status = 0;
  bool reaped = false;
  while (outPipe[0] >= 0 || errPipe[0] >= 0 || !reaped) {
    running();
    pollfd fds[2];
    nfds_t nfds = 0;
    if (outPipe[0] >= 0)
      fds[nfds++] = {outPipe[0], POLLIN, 0};
    if (errPipe[0] >= 0)
      fds[nfds++] = {errPipe[0], POLLIN, 0};
    if (nfds > 0)
      poll(fds, nfds, 50);
    if (outPipe[0] >= 0)
      drain(outPipe[0], res.out);
    if (errPipe[0] >= 0)
      drain(errPipe[0], res.err);
    if (!reaped) {
      pid_t w = waitpid(pid, &status, WNOHANG);
      if (w == pid) {
        reaped = true;
        guard.pid = 0;
      } else if (nfds == 0)
        usleep(10000);
    }
  }
  res.code = WIFEXITED(status) ? WEXITSTATUS(status) : -1;
  return res;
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

std::string Outputs::baseDir() const { return customRoot.empty() ? std::string(hao_out()) : customRoot; }

void Outputs::add(const std::string &name, std::string_view bytes) {
  running();
  std::string scratch = baseDir() + "/.cache-rebuild.XXXXXX";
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
  std::string scratch = owner.baseDir() + "/.cache-rebuild.XXXXXX";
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
  published.push_back(baseDir() + "/" + name);
}

void Outputs::publish() {
  const std::string out = baseDir();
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
    if (customRoot.empty())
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
  } catch (const intake::Stop &e) {
    if (std::string(e.reason) == "stopped")
      return hao_stop("stopped", nullptr);
    return hao_stop("input-differs", "reason", e.reason, "path", e.path.c_str(), nullptr);
  } catch (const std::filesystem::filesystem_error &e) {
    return hao_stop("input-differs", "reason", "source-path", "path", e.path1().c_str(), nullptr);
  } catch (const std::system_error &e) {
    return hao_stop_io(hao_out(), e.code().value());
  } catch (const std::exception &e) {
    std::fprintf(stderr, "cache-rebuild: %s\n", e.what());
    return hao_stop("worker-failed", "worker", "cache-rebuild", nullptr);
  } catch (...) {
    std::fprintf(stderr, "cache-rebuild: unknown exception\n");
    return hao_stop("worker-failed", "worker", "cache-rebuild", nullptr);
  }
}

} // namespace worker
