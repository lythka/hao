#include "files.h"
#include <algorithm>
#include <dirent.h>
#include <fcntl.h>
#include <list>
#include <map>
#include <mutex>
#include <sys/mman.h>
#include <sys/resource.h>
#include <tuple>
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

namespace {
auto identity(const struct stat &s) {
  return std::make_tuple(s.st_dev, s.st_ino, s.st_gen, s.st_size, s.st_mtimespec.tv_sec, s.st_mtimespec.tv_nsec,
                         s.st_ctimespec.tv_sec, s.st_ctimespec.tv_nsec, s.st_birthtimespec.tv_sec,
                         s.st_birthtimespec.tv_nsec);
}
using Identity = decltype(identity(std::declval<const struct stat &>()));
struct FileDigest {
  std::mutex lock;
  std::string sha256;
  bool original = false; // protected by scopeLock, as are the per-identity counters
  uint64_t hashes = 0, hits = 0;
  bool seenProgram = false;
};
// Budget descriptor-only program reads separately from cache mappings. Keep room for existing descriptors,
// the bounded original/transient sets, and a phase's active inputs, outputs and pipes.
size_t programCapacity(size_t requested, size_t transientFiles) {
  struct rlimit limit {};
  if (!requested || getrlimit(RLIMIT_NOFILE, &limit) != 0)
    return 0;
  DIR *fds = opendir("/dev/fd");
  if (!fds)
    return 0;
  uint64_t reserve = 130 + 128;
  while (auto *entry = readdir(fds))
    if (entry->d_name[0] != '.')
      ++reserve;
  closedir(fds);
  if (reserve >= limit.rlim_cur || transientFiles >= limit.rlim_cur - reserve)
    return 0;
  return std::min<uint64_t>(requested, limit.rlim_cur - reserve - transientFiles);
}

// A run owns the entire process. The lock also covers lookup/eviction by parallel phase readers.
std::mutex scopeLock;
RunInputs *active = nullptr;
}

struct InputFile::State {
  int fd;
  struct stat initial {};
  uint64_t length;
  void *mapping = MAP_FAILED;
  std::mutex mapLock;
  std::shared_ptr<FileDigest> digest = std::make_shared<FileDigest>();
  std::string sliceDigest;
  bool verifiedPages = false; // local to this open descriptor; protected by digest->lock
  uint64_t sliceOffset = 0, sliceLength = 0;

  State(const std::string &path, bool noFollow, const std::function<void()> &releasePrograms = {}) {
    const int flags = O_RDONLY | O_CLOEXEC | O_NONBLOCK | (noFollow ? O_NOFOLLOW : 0);
    fd = open(path.c_str(), flags);
    if (fd < 0 && (errno == EMFILE || errno == ENFILE) && releasePrograms) {
      releasePrograms();
      fd = open(path.c_str(), flags);
    }
    require(fd >= 0, "source-open", [&] { return path; });
    if (fstat(fd, &initial) || !S_ISREG(initial.st_mode) || initial.st_size < 0) {
      close(fd);
      refuse("source-not-a-file", path);
    }
    length = static_cast<uint64_t>(initial.st_size);
  }
  ~State() {
    if (mapping != MAP_FAILED)
      munmap(mapping, length);
    close(fd);
  }
  bool matches(const std::string &path, bool noFollow) const {
    struct stat opened {}, named {};
    return fstat(fd, &opened) == 0 && identity(initial) == identity(opened) &&
           (noFollow ? lstat(path.c_str(), &named) : stat(path.c_str(), &named)) == 0 && identity(initial) == identity(named);
  }
};

struct RunInputs::Store {
  using Entry = std::pair<std::string, std::shared_ptr<InputFile::State>>;
  std::list<Entry> lru;
  std::map<std::string, std::list<Entry>::iterator> paths;
  const size_t countLimit;
  const uint64_t byteLimit;
  uint64_t bytes = 0, originalBytes = 0;
  std::map<std::string, std::shared_ptr<InputFile::State>> originals;

  // Digest records own no descriptor or mapping. Keep enough to cover all programs even when their handles turn over.
  std::list<Identity> digestOrder;
  struct DigestEntry {
    std::shared_ptr<FileDigest> value;
    std::list<Identity>::iterator position;
  };
  std::map<Identity, DigestEntry> digests;

  void shareDigest(InputFile::State &file) {
    auto key = identity(file.initial);
    if (auto it = digests.find(key); it != digests.end()) {
      file.digest = it->second.value;
      digestOrder.splice(digestOrder.begin(), digestOrder, it->second.position);
      return;
    }
    constexpr size_t digestLimit = 16384;
    if (digestOrder.size() == digestLimit) {
      digests.erase(digestOrder.back());
      digestOrder.pop_back();
    }
    digestOrder.push_front(key);
    digests.emplace(key, DigestEntry{file.digest, digestOrder.begin()});
  }

  using ProgramList = std::list<std::shared_ptr<InputFile::State>>;
  ProgramList programOrder;
  std::map<Identity, ProgramList::iterator> programs;
  const size_t programLimit;

  Store(size_t count, uint64_t size, size_t requestedPrograms)
      : countLimit(count), byteLimit(size), programLimit(programCapacity(requestedPrograms, count)) {}

  std::shared_ptr<InputFile::State> newFile(const std::string &name, bool noFollow, Stats &stats) {
    auto file = std::make_shared<InputFile::State>(name, noFollow, [&] {
      programs.clear();
      programOrder.clear();
    });
    ++stats.opens;
    return file;
  }

  // Only the two pread-based program readers enter this pool. MappedFile always uses the ordinary pool.
  std::shared_ptr<InputFile::State> program(const std::string &name, bool noFollow, Stats &stats) {
    if (auto original = originals.find(name); original != originals.end())
      require(original->second->matches(name, noFollow), "source-changed", [&] { return name; });
    struct stat named {};
    if (programLimit && (noFollow ? lstat(name.c_str(), &named) : stat(name.c_str(), &named)) == 0) {
      auto it = programs.find(identity(named));
      if (it != programs.end() && (*it->second)->matches(name, noFollow)) {
        ++stats.programOpenHits;
        ++stats.openHits;
        programOrder.splice(programOrder.begin(), programOrder, it->second);
        return *it->second;
      }
    }
    if (programLimit && programs.size() >= programLimit) {
      programs.erase(identity(programOrder.back()->initial));
      programOrder.pop_back();
    }
    auto file = newFile(name, noFollow, stats);
    shareDigest(*file);
    ++stats.programOpens;
    if (!file->digest->seenProgram) {
      file->digest->seenProgram = true;
      ++stats.programFirstOpens;
    }
    if (programLimit) {
      // The path may have been replaced between the lookup and open.
      auto key = identity(file->initial);
      if (!programs.count(key)) {
        programOrder.push_front(file);
        programs.emplace(key, programOrder.begin());
      }
    }
    return file;
  }
  void drop(std::list<Entry>::iterator it) {
    bytes -= it->second->length;
    paths.erase(it->first);
    lru.erase(it);
  }
  std::shared_ptr<InputFile::State> open(const std::string &name, bool noFollow, Stats &stats) {
    if (auto pinned = originals.find(name); pinned != originals.end()) {
      require(pinned->second->matches(name, noFollow), "source-changed", [&] { return name; });
      ++stats.openHits;
      return pinned->second;
    }
    auto found = paths.find(name);
    if (found != paths.end()) {
      auto it = found->second;
      if (it->second->matches(name, noFollow)) {
        ++stats.openHits;
        lru.splice(lru.begin(), lru, it);
        return it->second;
      }
      // A modified or replaced intermediate gets a new descriptor. Existing readers keep their old identity.
      drop(it);
    }
    if (countLimit && lru.size() >= countLimit)
      drop(std::prev(lru.end()));
    auto file = newFile(name, noFollow, stats);
    shareDigest(*file);
    if (countLimit && file->length <= byteLimit) {
      while (bytes > byteLimit - file->length)
        drop(std::prev(lru.end()));
      lru.emplace_front(name, file);
      paths.emplace(name, lru.begin());
      bytes += file->length;
    }
    return file;
  }
};

RunInputs::RunInputs(size_t retainedFiles, uint64_t retainedBytes, size_t retainedPrograms)
    : counts(std::make_shared<Stats>()), store(std::make_unique<Store>(retainedFiles, retainedBytes, retainedPrograms)) {
  std::lock_guard guard(scopeLock);
  require(!active, "input-run-already-active");
  active = this;
}
RunInputs::~RunInputs() {
  std::lock_guard guard(scopeLock);
  active = nullptr;
}

RunInputs::Stats RunInputs::stats() const {
  std::lock_guard guard(scopeLock);
  return *counts;
}

InputFile::InputFile(const std::string &name, bool noFollow, InputUse use)
    : noSymlinks(noFollow), independent(use == InputUse::fresh), path(name) {
  {
    std::lock_guard guard(scopeLock);
    if (active) {
      counts = active->counts;
      reusable = !independent && !name.empty() && name.front() == '/';
      if (!reusable)
        state = active->store->newFile(name, noFollow, *counts);
      else if (use == InputUse::programView)
        state = active->store->program(name, noFollow, *counts);
      else
        state = active->store->open(name, noFollow, *counts);
      return;
    }
  }
  state = std::make_shared<State>(name, noFollow);
}
void InputFile::retainSource() const {
  if (!reusable)
    return;
  std::lock_guard guard(scopeLock);
  if (!active || active->counts != counts)
    return;
  unchanged();
  auto &store = *active->store;
  if (store.originals.count(path))
    return;
  // Intake admits at most 128 cache members plus two sidecars. Bigger families still use the ordinary LRU.
  constexpr uint64_t byteLimit = 16ull << 30;
  if (store.originals.size() >= 130 || size() > byteLimit - store.originalBytes)
    return;
  store.originals.emplace(path, state);
  store.originalBytes += size();
  if (auto it = store.paths.find(path); it != store.paths.end())
    store.drop(it->second);
  if (!state->digest->original) {
    state->digest->original = true;
    counts->sourceHashes += state->digest->hashes;
    counts->sourceBytes += state->digest->hashes * size();
    counts->sourceHashHits += state->digest->hits;
  }
}

int InputFile::descriptor() const { return state->fd; }
uint64_t InputFile::size() const { return state->length; }
void InputFile::unchanged() const {
  require(state->matches(path, noSymlinks), "source-changed", [&] { return path; });
}

Span InputFile::map() const {
  std::lock_guard guard(state->mapLock);
  require(size() != 0, "source-empty", [&] { return path; });
  if (state->mapping == MAP_FAILED) {
    state->mapping = mmap(nullptr, size(), PROT_READ, MAP_PRIVATE, descriptor(), 0);
    require(state->mapping != MAP_FAILED, "source-map", [&] { return path; });
  }
  return {static_cast<const uint8_t *>(state->mapping), size()};
}

void InputFile::recordPageAudit(const std::string &expected) const {
  if (!reusable)
    return;
  std::lock_guard guard(state->digest->lock);
  unchanged();
  require(!state->digest->sha256.empty() && state->digest->sha256 == expected, "audit-source-hash", [&] { return path; });
  state->verifiedPages = true;
}

bool InputFile::pagesVerified() const {
  if (!reusable)
    return false;
  std::lock_guard guard(state->digest->lock);
  unchanged();
  return state->verifiedPages;
}

void InputFile::countHash(bool known) const {
  if (!counts)
    return;
  std::lock_guard guard(scopeLock);
  if (known) {
    ++counts->hashHits;
    ++state->digest->hits;
    if (state->digest->original)
      ++counts->sourceHashHits;
  } else {
    ++state->digest->hashes;
    if (state->digest->original) {
      ++counts->sourceHashes;
      counts->sourceBytes += size();
    }
    ++counts->wholeHashes;
    counts->wholeBytes += size();
    if (independent) {
      ++counts->freshHashes;
      counts->freshBytes += size();
    }
  }
}

std::string InputFile::audit(const std::function<void(Sha256 *)> &check) const {
  std::lock_guard guard(state->digest->lock);
  unchanged();
  const bool known = reusable && !state->digest->sha256.empty();
  Sha256 whole;
  check(known ? nullptr : &whole);
  unchanged();
  auto result = known ? state->digest->sha256 : whole.hex();
  if (reusable)
    state->digest->sha256 = result;
  countHash(known);
  return result;
}

std::pair<std::string, std::string> InputFile::hashes(uint64_t offset, uint64_t length,
                                                      const Progress &progress) const {
  require(within(0, size(), offset, length), "file-range", [&] { return path; });
  const bool partial = length != 0 && length != size();
  std::lock_guard guard(state->digest->lock);
  unchanged();
  const bool wholeKnown = reusable && !state->digest->sha256.empty();
  const bool sliceKnown = wholeKnown && state->sliceOffset == offset && state->sliceLength == length;
  const bool needSlice = partial && !sliceKnown;
  const uint64_t first = wholeKnown ? offset : 0;
  const uint64_t end = wholeKnown ? (needSlice ? offset + length : first) : size();
  Sha256 whole, slice;
  std::vector<uint8_t> block(std::min<uint64_t>(end - first, 1 << 20));
  for (uint64_t at = first; at < end;) {
    const size_t count = std::min<uint64_t>(block.size(), end - at);
    const ssize_t n = pread(descriptor(), block.data(), count, static_cast<off_t>(at));
    if (n < 0 && errno == EINTR)
      continue;
    if (n == 0)
      unchanged(); // a concurrent truncation
    require(n > 0, "source-read", [&] { return path; });
    const auto read = static_cast<size_t>(n);
    if (!wholeKnown)
      whole.update(block.data(), read);
    if (needSlice) {
      const auto left = std::max(at, offset), right = std::min(at + read, offset + length);
      if (left < right)
        slice.update(block.data() + (left - at), right - left);
    }
    at += read;
    if (progress)
      progress(read);
  }
  if (progress && size() > end - first)
    progress(size() - (end - first)); // these bytes already have a verified digest
  unchanged();
  auto digest = wholeKnown ? state->digest->sha256 : whole.hex();
  auto part = length == size() ? digest : (partial && sliceKnown ? state->sliceDigest : slice.hex());
  if (reusable) {
    state->digest->sha256 = digest;
    if (needSlice) {
      state->sliceOffset = offset;
      state->sliceLength = length;
      state->sliceDigest = part;
    }
  }
  countHash(wholeKnown);
  return {std::move(digest), std::move(part)};
}

MappedFile::MappedFile(const std::string &name) : input(name), contents(input.map()), path(input.path) {}

void MappedFile::release(uint64_t offset, uint64_t size) const {
  const uint64_t page = static_cast<uint64_t>(getpagesize());
  uint64_t begin = (offset + page - 1) / page * page;
  uint64_t end = offset + size > contents.size ? contents.size : offset + size;
  end = end / page * page;
  if (begin < end)
    madvise(const_cast<uint8_t *>(contents.data) + begin, end - begin, MADV_DONTNEED);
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
