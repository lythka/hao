#include "writer.h"
#include <algorithm>
#include <atomic>
#include <fcntl.h>
#include <thread>
#include <unistd.h>

namespace cache {

namespace {
const uint64_t PAGE = 4096, WINDOW = 4 << 20;
}

void Content::source(uint64_t offset, Span bytes) {
  require(within(0, limit, offset, bytes.size), "content-outside-limit");
  if (bytes.size)
    pieces.push_back({offset, bytes});
  sealed = false;
}

void Content::overlay(uint64_t offset, Span bytes) {
  require(within(0, limit, offset, bytes.size), "content-outside-limit");
  if (bytes.size)
    overlays.push_back({offset, bytes});
  sealed = false;
}

void Content::edits(const EditSet &s, uint32_t f) {
  set = &s;
  file = f;
}

void Content::seal() {
  auto order = [](std::vector<Piece> &layer, const char *reason) {
    std::sort(layer.begin(), layer.end(), [](const Piece &a, const Piece &b) { return a.offset < b.offset; });
    for (size_t i = 0; i + 1 < layer.size(); i++)
      require(layer[i].offset + layer[i].bytes.size <= layer[i + 1].offset, reason);
  };
  order(pieces, "content-pieces-overlap");
  order(overlays, "content-overlays-overlap");
  if (set)
    for (const Edit *e = set->begin(file); e != set->end(file); ++e)
      require(within(0, limit, e->offset, e->width), "content-outside-limit");
  sealed = true;
}

void Content::lay(const std::vector<Piece> &layer, bool zeroGaps, uint64_t offset, uint8_t *out, uint64_t size) {
  if (zeroGaps)
    std::memset(out, 0, size);
  auto it = std::partition_point(layer.begin(), layer.end(),
                                 [&](const Piece &p) { return p.offset + p.bytes.size <= offset; });
  for (; it != layer.end() && it->offset < offset + size; ++it) {
    uint64_t begin = std::max(it->offset, offset), end = std::min(it->offset + it->bytes.size, offset + size);
    std::memcpy(out + (begin - offset), it->bytes.data + (begin - it->offset), end - begin);
  }
}

void Content::read(uint64_t offset, uint8_t *out, uint64_t size) const {
  require(sealed, "content-not-sealed");
  require(within(0, limit, offset, size), "content-outside-limit");
  lay(pieces, true, offset, out, size);
  lay(overlays, false, offset, out, size);
  if (set)
    set->apply(file, offset, out, size);
}

namespace {

class Output {
  int fd = -1;
  std::string path;
  bool kept = false;

public:
  Sha256 hash;
  uint64_t size = 0;
  const WriteOptions &options;
  Output(const std::string &p, const WriteOptions &o) : path(p), options(o) {
    fd = open(p.c_str(), O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0644);
    require(fd >= 0, "cannot-write", [&] { return path; });
  }
  ~Output() {
    if (fd >= 0)
      close(fd);
    if (!kept)
      unlink(path.c_str());
  }
  void write(const uint8_t *data, uint64_t n) {
    if (options.stopping && options.stopping())
      refuse("stopped");
    if (options.hashOnWrite)
      hash.update(data, n);
    uint64_t done = 0;
    while (done < n) {
      ssize_t w = ::write(fd, data + done, n - done);
      if (w < 0 && errno == EINTR)
        continue;
      require(w > 0, "cannot-write", [&] { return path; });
      done += static_cast<uint64_t>(w);
    }
    size += n;
    if (options.wrote)
      options.wrote(n);
  }
  std::string digest() { return options.hashOnWrite ? hash.hex() : std::string(); }
  void keep() {
    int result = close(fd);
    fd = -1;
    require(result == 0, "cannot-write", [&] { return path; });
    kept = true;
  }
};

// The hash of every page, the same whatever the thread count: each page is hashed alone.
std::vector<PageHash> pageHashes(const Content &content, const WriteOptions &options, uint64_t &reused) {
  uint64_t pages = content.size() / PAGE;
  std::vector<PageHash> hashes(pages);
  uint64_t windows = (content.size() + WINDOW - 1) / WINDOW;
  Span original, digests;
  if (options.original && options.original->pagesVerified()) {
    original = options.original->bytes();
    digests = inspectSignature(original, false).pageDigests;
  }
  std::atomic<uint64_t> reusedTotal{0};
  std::atomic<uint64_t> next{0};
  std::atomic<bool> failed{false};
  std::exception_ptr error;
  std::atomic_flag reported = ATOMIC_FLAG_INIT;
  auto work = [&] {
    std::vector<uint8_t> buffer(WINDOW);
    uint64_t reusedHere = 0;
    try {
      while (!failed) {
        uint64_t w = next++;
        if (w >= windows)
          break;
        if (options.stopping && options.stopping())
          refuse("stopped");
        uint64_t offset = w * WINDOW, size = std::min(WINDOW, content.size() - offset);
        content.read(offset, buffer.data(), size);
        for (uint64_t p = 0; p < size; p += PAGE) {
          uint64_t index = (offset + p) / PAGE;
          Span bytes(buffer.data() + p, PAGE);
          if (index < digests.size / 32 && bytes.equals(original.sub(offset + p, PAGE))) {
            std::memcpy(hashes[index].data(), digests.at(index * 32, 32), 32);
            ++reusedHere;
          } else {
            hashes[index] = Sha256::of(bytes);
          }
        }
      }
      reusedTotal += reusedHere;
    } catch (...) {
      if (!reported.test_and_set())
        error = std::current_exception();
      failed = true;
    }
  };
  unsigned threads = std::max(1u, std::min(options.threads, 64u));
  std::vector<std::thread> pool;
  for (unsigned i = 1; i < threads; i++)
    pool.emplace_back(work);
  work();
  for (auto &t : pool)
    t.join();
  if (error)
    std::rethrow_exception(error);
  if (options.original)
    options.original->unchanged();
  reused = reusedTotal.load();
  return hashes;
}

} // namespace

Written writeSigned(const std::string &path, const Content &content, std::string_view identifier, uint64_t textSize,
                    const WriteOptions &options) {
  uint64_t limit = content.size();
  SignatureGeometry geometry = signatureGeometry(limit, identifier);
  require(limit >= PAGE, "signature-code-limit");
  std::vector<uint8_t> first(PAGE);
  content.read(0, first.data(), PAGE);
  Span head(first.data(), PAGE);
  require(head.u64(40) == limit && head.u64(48) == geometry.size && head.sub(88, 16).zero(),
          "signing-needs-unset-uuid-and-exact-extent");
  uint64_t reused = 0;
  std::vector<PageHash> hashes = pageHashes(content, options, reused);
  std::array<uint8_t, 16> uuid = uuidFromDirectory(signatureBlob(hashes, limit, identifier, textSize));
  std::memcpy(first.data() + 88, uuid.data(), 16);
  hashes[0] = Sha256::of(Span(first.data(), PAGE));
  std::string signature = signatureBlob(hashes, limit, identifier, textSize);
  std::string cdhash;
  {
    Span blob(signature);
    PageHash digest = Sha256::of(blob.sub(36, blob.be32(40)));
    cdhash = hexBytes(digest.data(), 20);
  }
  Output out(path, options);
  std::vector<uint8_t> buffer(WINDOW);
  for (uint64_t offset = 0; offset < limit; offset += WINDOW) {
    uint64_t size = std::min(WINDOW, limit - offset);
    content.read(offset, buffer.data(), size);
    if (offset == 0)
      std::memcpy(buffer.data() + 88, uuid.data(), 16);
    out.write(buffer.data(), size);
  }
  out.write(reinterpret_cast<const uint8_t *>(signature.data()), signature.size());
  Written result{out.size, out.digest(), uuid, cdhash, reused};
  out.keep();
  return result;
}

Written writePlain(const std::string &path, const Content &content, const WriteOptions &options) {
  Output out(path, options);
  std::vector<uint8_t> buffer(WINDOW);
  for (uint64_t offset = 0; offset < content.size(); offset += WINDOW) {
    uint64_t size = std::min(WINDOW, content.size() - offset);
    content.read(offset, buffer.data(), size);
    out.write(buffer.data(), size);
  }
  Written result{out.size, out.digest(), {}, {}};
  out.keep();
  return result;
}

} // namespace cache
