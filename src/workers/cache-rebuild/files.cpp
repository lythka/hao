#include "hao_worker.h"
#include "intake.h"
#include "llvm/ADT/StringExtras.h"
#include <CommonCrypto/CommonDigest.h>
#include <algorithm>
#include <array>
#include <cerrno>
#include <fcntl.h>
#include <unistd.h>

namespace intake {
void require(bool ok, const char *reason, const fs::path &path) {
  if (!ok)
    throw Stop(reason, path);
}
void running() { require(!hao_stopping(), "stopped"); }
bool within(const fs::path &path, const fs::path &root) {
  auto relative = path.lexically_relative(root);
  return !relative.empty() && *relative.begin() != "..";
}
fs::path rooted(const fs::path &root, const std::string &name) {
  fs::path relative(name);
  require(relative.is_absolute() && std::find(relative.begin(), relative.end(),
                                              "..") == relative.end(),
          "virtual-path", relative);
  auto input = root / relative.relative_path();
  require(within(fs::canonical(input), root), "source-outside-view", input);
  return input;
}
std::string digest(llvm::ArrayRef<uint8_t> bytes) {
  CC_SHA256_CTX ctx;
  CC_SHA256_Init(&ctx);
  while (!bytes.empty()) {
    auto chunk = bytes.take_front(1 << 20);
    CC_SHA256_Update(&ctx, chunk.data(), chunk.size());
    bytes = bytes.drop_front(chunk.size());
  }
  uint8_t result[CC_SHA256_DIGEST_LENGTH];
  CC_SHA256_Final(result, &ctx);
  return llvm::toHex(result, true);
}
json::Value parseJson(llvm::StringRef bytes, const fs::path &path) {
  auto value = json::parse(bytes);
  if (!value) {
    llvm::consumeError(value.takeError());
    throw Stop("invalid-json", path);
  }
  return std::move(*value);
}
const json::Object &object(const json::Value &value, const fs::path &path) {
  auto *o = value.getAsObject();
  require(o, "expected-object", path);
  return *o;
}
std::string field(const json::Object &value, llvm::StringRef key,
                  const fs::path &path) {
  auto s = value.getString(key);
  require(s && !s->contains('\0'), "expected-string", path);
  return s->str();
}
static bool same(const struct stat &a, const struct stat &b) {
  return a.st_dev == b.st_dev && a.st_ino == b.st_ino &&
         a.st_size == b.st_size &&
         a.st_mtimespec.tv_sec == b.st_mtimespec.tv_sec &&
         a.st_mtimespec.tv_nsec == b.st_mtimespec.tv_nsec &&
         a.st_ctimespec.tv_sec == b.st_ctimespec.tv_sec &&
         a.st_ctimespec.tv_nsec == b.st_ctimespec.tv_nsec;
}
File::File(const fs::path &input)
    : logical(fs::absolute(input)), path(fs::canonical(input)) {
  fd = open(path.c_str(), O_RDONLY | O_CLOEXEC | O_NOFOLLOW | O_NONBLOCK);
  require(fd >= 0, "source-open", path);
  if (fstat(fd, &initial) != 0 || !S_ISREG(initial.st_mode) ||
      initial.st_size < 0) {
    close(fd);
    throw Stop("source-type", path);
  }
  size = initial.st_size;
}
File::~File() {
  if (fd >= 0)
    close(fd);
}
Bytes File::read(uint64_t offset, size_t length) const {
  require(offset <= size && length <= size - offset, "file-range", path);
  Bytes data(length);
  for (size_t pos = 0; pos < length;) {
    running();
    auto n = pread(fd, data.data() + pos,
                   std::min<size_t>(length - pos, 1 << 20), offset + pos);
    if (n < 0 && errno == EINTR)
      continue;
    require(n > 0, "source-read", path);
    pos += n;
  }
  return data;
}
void File::verify() const {
  struct stat a{}, b{};
  require(!fstat(fd, &a) && !stat(logical.c_str(), &b) && same(initial, a) &&
              same(initial, b) && fs::canonical(logical) == path,
          "source-changed", logical);
}
void File::hash() {
  CC_SHA256_CTX whole, slice;
  CC_SHA256_Init(&whole);
  CC_SHA256_Init(&slice);
  for (uint64_t at = 0; at < size;) {
    auto block = read(at, std::min<uint64_t>(size - at, 1 << 20));
    CC_SHA256_Update(&whole, block.data(), block.size());
    if (sliceSize && (sliceOffset || sliceSize != size)) {
      auto start = std::max(at, sliceOffset),
           end = std::min<uint64_t>(at + block.size(), sliceOffset + sliceSize);
      if (end > start)
        CC_SHA256_Update(&slice, block.data() + (start - at), end - start);
    }
    hao_add(block.size());
    at += block.size();
  }
  uint8_t result[CC_SHA256_DIGEST_LENGTH];
  CC_SHA256_Final(result, &whole);
  sha = llvm::toHex(result, true);
  CC_SHA256_Final(result, &slice);
  sliceSha =
      (!sliceOffset && sliceSize == size) ? sha : llvm::toHex(result, true);
  verify();
}
json::Object File::record() const {
  return json::Object{{"path", path.string()}, {"size", size}, {"sha256", sha}};
}
} // namespace intake
