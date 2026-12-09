#include "files.h"
#include <algorithm>
#include <fcntl.h>
#include <sys/mman.h>
#include <unistd.h>

namespace cache {

void Sha256::update(const void *data, size_t size) {
  auto *p = static_cast<const uint8_t *>(data);
  while (size) {
    size_t n = std::min<size_t>(size, 1 << 20);
    CC_SHA256_Update(&state, p, static_cast<CC_LONG>(n));
    p += n;
    size -= n;
  }
}

std::array<uint8_t, 32> Sha256::digest() {
  std::array<uint8_t, 32> out;
  CC_SHA256_Final(out.data(), &state);
  return out;
}

MappedFile::MappedFile(const std::string &name) : path(name) {
  fd = open(name.c_str(), O_RDONLY | O_CLOEXEC);
  require(fd >= 0, "source-open", [&] { return name; });
  if (fstat(fd, &initial) != 0 || !S_ISREG(initial.st_mode)) {
    close(fd);
    refuse("source-not-a-file", name);
  }
  length = static_cast<uint64_t>(initial.st_size);
  if (length == 0) {
    close(fd);
    refuse("source-empty", name);
  }
  void *p = mmap(nullptr, length, PROT_READ, MAP_PRIVATE, fd, 0);
  if (p == MAP_FAILED) {
    close(fd);
    refuse("source-map", name);
  }
  base = static_cast<const uint8_t *>(p);
}

MappedFile::~MappedFile() {
  if (base)
    munmap(const_cast<uint8_t *>(base), length);
  if (fd >= 0)
    close(fd);
}

void MappedFile::unchanged() const {
  auto same = [&](const struct stat &now) {
    return now.st_dev == initial.st_dev && now.st_ino == initial.st_ino && now.st_size == initial.st_size &&
           now.st_mtimespec.tv_sec == initial.st_mtimespec.tv_sec &&
           now.st_mtimespec.tv_nsec == initial.st_mtimespec.tv_nsec &&
           now.st_ctimespec.tv_sec == initial.st_ctimespec.tv_sec &&
           now.st_ctimespec.tv_nsec == initial.st_ctimespec.tv_nsec;
  };
  struct stat open {}, named {};
  require(fstat(fd, &open) == 0 && same(open) && stat(path.c_str(), &named) == 0 && same(named), "source-changed",
          [&] { return path; });
}

void MappedFile::release(uint64_t offset, uint64_t size) const {
  const uint64_t page = static_cast<uint64_t>(getpagesize());
  uint64_t begin = (offset + page - 1) / page * page;
  uint64_t end = offset + size > length ? length : offset + size;
  end = end / page * page;
  if (begin < end)
    madvise(const_cast<uint8_t *>(base) + begin, end - begin, MADV_DONTNEED);
}

std::string readFile(const std::string &path, uint64_t limit) {
  int fd = open(path.c_str(), O_RDONLY | O_CLOEXEC);
  require(fd >= 0, "source-open", [&] { return path; });
  std::string out;
  char buffer[1 << 16];
  while (true) {
    ssize_t n = read(fd, buffer, sizeof buffer);
    if (n < 0 && errno == EINTR)
      continue;
    if (n < 0 || out.size() + static_cast<size_t>(n) > limit) {
      close(fd);
      refuse(n < 0 ? "source-open" : "source-too-large", path);
    }
    if (n == 0)
      break;
    out.append(buffer, static_cast<size_t>(n));
  }
  close(fd);
  return out;
}

} // namespace cache
